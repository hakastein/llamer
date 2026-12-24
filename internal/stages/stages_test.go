package stages_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hakastein/llamer/internal/config"
	"github.com/hakastein/llamer/internal/domain"
	"github.com/hakastein/llamer/internal/harness"
	"github.com/hakastein/llamer/internal/materials"
	artifacts "github.com/hakastein/llamer/internal/reviewartifacts"
	"github.com/hakastein/llamer/internal/stages"
	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/cost"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/router"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	gl "gitlab.com/gitlab-org/api/client-go"
)

const testSecret = "tok-failover-secret-987654"

func TestMain(m *testing.M) {
	_ = os.Setenv("TEST_STAGE_TOKEN", testSecret)
	os.Exit(m.Run())
}

func isolateGit(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@localhost")
	t.Setenv("GIT_COMMITTER_NAME", "test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@localhost")
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v:\n%s", args, out)
	return strings.TrimSpace(string(out))
}

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, rel)
	require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
	require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
}

func ptr[T any](v T) *T { return &v }

type fakeRequest struct {
	kind        string
	base, head  string
	discussions []*gl.Discussion
}

func (r *fakeRequest) Kind() string                           { return r.kind }
func (r *fakeRequest) HeadSha() string                        { return r.head }
func (r *fakeRequest) BaseSha() string                        { return r.base }
func (r *fakeRequest) Excludes() []string                     { return nil }
func (r *fakeRequest) ExplicitBase() string                   { return r.base }
func (r *fakeRequest) Discussions() ([]*gl.Discussion, error) { return r.discussions, nil }
func (r *fakeRequest) RequestDiff(ctx context.Context, cwd string) (*materials.Diff, error) {
	return materials.OverRange(ctx, r.base, []string{r.base, r.head}, cwd)
}

type callRecord struct {
	Driver    string
	Args      drivers.Args
	Brief     *harness.Brief
	StartedAt time.Time
}

type stageHandler func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error)

type fakeDriver struct {
	name        string
	mu          sync.Mutex
	calls       []callRecord
	limitModels []string
	handlers    map[string]stageHandler
	limits      func(ctx context.Context, model string) (*agent.Limits, error)
}

func newFakeDriver(name string, handlers map[string]stageHandler) *fakeDriver {
	return &fakeDriver{name: name, handlers: handlers}
}

func (d *fakeDriver) Run(ctx context.Context, args drivers.Args, tel *agent.Telemetry) (*agent.Outcome, error) {
	brief := readBriefFromEnv(args.Env)
	d.mu.Lock()
	d.calls = append(d.calls, callRecord{Driver: d.name, Args: args, Brief: brief, StartedAt: time.Now()})
	d.mu.Unlock()

	j := domain.OpenJournal(brief.JournalDir, brief.Stage)
	if h := d.handlers[brief.Stage]; h != nil {
		return h(ctx, args, brief, j, tel)
	}
	if h := d.handlers["*"]; h != nil {
		return h(ctx, args, brief, j, tel)
	}
	return defaultStageRun(args, brief, j, tel)
}

func (d *fakeDriver) Limits(ctx context.Context, model string) (*agent.Limits, error) {
	d.mu.Lock()
	d.limitModels = append(d.limitModels, model)
	fn := d.limits
	d.mu.Unlock()
	if fn != nil {
		return fn(ctx, model)
	}
	return nil, nil
}

func (d *fakeDriver) recordedLimits() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]string, len(d.limitModels))
	copy(out, d.limitModels)
	return out
}

func (d *fakeDriver) recorded() []callRecord {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]callRecord, len(d.calls))
	copy(out, d.calls)
	return out
}

func (d *fakeDriver) callOf(stage string) *callRecord {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := range d.calls {
		if d.calls[i].Brief.Stage == stage {
			c := d.calls[i]
			return &c
		}
	}
	return nil
}

func readBriefFromEnv(env []string) *harness.Brief {
	prefix := harness.BriefEnv + "="
	for _, kv := range env {
		if p, ok := strings.CutPrefix(kv, prefix); ok {
			data, err := os.ReadFile(p)
			if err != nil {
				panic(err)
			}
			var b harness.Brief
			if err := json.Unmarshal(data, &b); err != nil {
				panic(err)
			}
			return &b
		}
	}
	panic("brief env missing")
}

func defaultStageRun(args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
	tel.Accept(&agent.Event{Start: true})
	switch brief.Stage {
	case "assess":
		_ = j.Append(&domain.Assessment{
			Meta:   domain.Meta{Stage: brief.Stage, Driver: brief.Driver},
			Nature: "behavioral", Risk: "low", Level: 1, Reason: "default",
		})
	case "skeptic":
		for _, f := range domain.ReadRunState(brief.JournalDir).Kept() {
			_ = j.Append(&domain.Verdict{
				Meta:    domain.Meta{Stage: brief.Stage, Driver: brief.Driver},
				ID:      f.ID,
				Refuted: false,
				Reason:  "confirmed",
			})
		}
	default:
		for _, cmd := range brief.Commands {
			if cmd == "summary" {
				_ = j.Append(&domain.Summary{
					Meta: domain.Meta{Stage: brief.Stage, Driver: brief.Driver},
					Text: "summary of " + brief.Stage,
				})
				break
			}
		}
	}
	return &agent.Outcome{OK: true, Model: args.Model, Effort: args.Effort}, nil
}

type kitOpts struct {
	cfgJSON     string
	files       map[string]string
	issue       string
	discussions []*gl.Discussion
	// drivers ключуются по bin листа или по типу драйвера.
	drivers map[string]*fakeDriver
	ctx     context.Context
}

func buildToolkit(t *testing.T, opts kitOpts) *stages.Toolkit {
	t.Helper()
	repo := t.TempDir()
	runGit(t, repo, "init", "-q", "-b", "main")
	writeFile(t, repo, "src/Base.php", "<?php\nreturn 0;\n")
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-q", "-m", "base")
	base := runGit(t, repo, "rev-parse", "HEAD")

	files := opts.files
	if len(files) == 0 {
		files = map[string]string{"src/Fresh.php": "<?php\n// comment\nreturn 1;\n"}
	}
	for p, content := range files {
		writeFile(t, repo, p, content)
	}
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-q", "-m", "head")
	head := runGit(t, repo, "rev-parse", "HEAD")

	cfgText := opts.cfgJSON
	if cfgText == "" {
		cfgText = `{"version": 3, "driver": "claude", "drivers": {"claude": {"type": "claude"}}}`
	}
	factories := router.Factories{}
	for _, typ := range []string{"claude", "codex", "antigravity"} {
		dt := typ
		factories[dt] = drivers.Factory{
			Defaults: drivers.Settings{Bin: dt},
			Gaps:     func(context.Context, drivers.Settings, map[string]string) []drivers.Gap { return nil },
			New: func(s drivers.Settings, _ drivers.Setup) (drivers.Driver, error) {
				if d, ok := opts.drivers[s.Bin]; ok {
					return d, nil
				}
				if d, ok := opts.drivers[dt]; ok {
					return d, nil
				}
				return nil, fmt.Errorf("no fake driver for bin=%q type=%q", s.Bin, dt)
			},
		}
	}

	cfgFile := filepath.Join(repo, ".llamer.json")
	cfg, err := config.Parse([]byte(cfgText), nil, cfgFile, factories, nil, cfgFile)
	require.NoError(t, err)

	ctx := opts.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	ready := cfg.Graph.Check(ctx, cfg.Routes(), nil)
	rt, err := router.New(cfg.Graph, ready, drivers.Setup{}, time.Now)
	require.NoError(t, err)

	lib, err := stages.LoadLibrary(cfg.SkillPaths)
	require.NoError(t, err)

	runArt, err := artifacts.Open(repo, time.Unix(1700000000, 0))
	require.NoError(t, err)

	reqKind := "revisions"
	if len(opts.discussions) > 0 {
		reqKind = "gitlab"
	}
	req := &fakeRequest{kind: reqKind, base: base, head: head, discussions: opts.discussions}
	scope, err := materials.PlanReviewScope(ctx, req, repo, false)
	require.NoError(t, err)
	m, err := materials.Gather(ctx, req, repo, scope, opts.issue, runArt.SaveDiff)
	require.NoError(t, err)

	shared := filepath.Join(t.TempDir(), "request-materials.md")
	require.NoError(t, os.WriteFile(shared, []byte(m.SharedPack()), 0o600))

	return &stages.Toolkit{
		Context:   ctx,
		Artifacts: runArt,
		Router:    rt,
		Readiness: ready,
		Materials: m,
		Library:   lib,
		Config:    cfg,
		Shared:    shared,
	}
}

func TestWaveLeaderOrderAndFailure(t *testing.T) {
	isolateGit(t)

	// Ведущий в разбирающей волне стартует первым; остальные — только после его Start.
	leaderStarted := make(chan struct{})
	releaseLeader := make(chan struct{})
	var leaderResponded time.Time
	var mu sync.Mutex

	drv := newFakeDriver("claude", map[string]stageHandler{
		"logic": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
			close(leaderStarted)
			<-releaseLeader
			mu.Lock()
			leaderResponded = time.Now()
			mu.Unlock()
			return defaultStageRun(args, brief, j, tel)
		},
	})

	tk := buildToolkit(t, kitOpts{drivers: map[string]*fakeDriver{"claude": drv}})
	done := make(chan error, 1)
	go func() {
		_, err := stages.Run(tk)
		done <- err
	}()

	<-leaderStarted
	// Пока ведущий не начал отвечать, другие разбирающие этапы не запущены.
	assert.Nil(t, drv.callOf("quality"))
	assert.Nil(t, drv.callOf("comments"))

	close(releaseLeader)
	require.NoError(t, <-done)

	mu.Lock()
	responded := leaderResponded
	mu.Unlock()
	require.NotNil(t, drv.callOf("quality"))
	assert.False(t, drv.callOf("quality").StartedAt.Before(responded), "quality started before leader responded")

	// Срыв ведущего до начала ответа не вешает волну.
	drvFail := newFakeDriver("claude", map[string]stageHandler{
		"logic": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
			return &agent.Outcome{OK: false, Reason: "died", Model: args.Model}, nil
		},
	})
	out, err := stages.Run(buildToolkit(t, kitOpts{drivers: map[string]*fakeDriver{"claude": drvFail}}))
	require.NoError(t, err)
	assert.True(t, out.OK())
	assert.NotNil(t, drvFail.callOf("quality"))
	assert.False(t, out.Done["logic"])
	assert.True(t, out.Done["quality"])

	// Если ведущий ушёл в failover до начала ответа, волна стартует по концу его первой попытки,
	// не дожидаясь окончания второй попытки.
	cfgJSON := `{
		"version": 3,
		"driver": "b",
		"drivers": {
			"a": {"type": "claude", "bin": "a"},
			"b": {"type": "codex", "bin": "b"},
			"pool": {"type": "fallback", "candidates": ["a", "b"]}
		},
		"stages": {
			"logic": {"driver": "pool"}
		}
	}`
	secondAttemptStarted := make(chan struct{})
	qualityStarted := make(chan struct{})
	var qualityOnce sync.Once
	drvA := newFakeDriver("a", map[string]stageHandler{
		"logic": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
			return &agent.Outcome{OK: false, Reason: "rate_limit", Model: args.Model}, nil
		},
	})
	drvB := newFakeDriver("b", map[string]stageHandler{
		"logic": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
			close(secondAttemptStarted)
			<-qualityStarted
			return defaultStageRun(args, brief, j, tel)
		},
		"quality": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
			qualityOnce.Do(func() { close(qualityStarted) })
			return defaultStageRun(args, brief, j, tel)
		},
	})
	out, err = stages.Run(buildToolkit(t, kitOpts{
		cfgJSON: cfgJSON,
		drivers: map[string]*fakeDriver{"a": drvA, "b": drvB},
	}))
	require.NoError(t, err)
	assert.True(t, out.OK())
	assert.True(t, out.Done["logic"])
	assert.True(t, out.Done["quality"])
	<-secondAttemptStarted
}

func TestPathMasksAndLeaderFallback(t *testing.T) {
	isolateGit(t)
	// logic не подходит по маске docs/**, tests — по **/tests/**; ведущим становится quality.
	cfgJSON := `{
		"version": 3,
		"driver": "claude",
		"drivers": {"claude": {"type": "claude"}},
		"stages": {
			"logic": {"paths": ["docs/**"]},
			"docs": {"task": "Check docs.", "paths": ["docs/**"]}
		}
	}`
	qualityStarted := make(chan struct{})
	releaseQuality := make(chan struct{})
	drv := newFakeDriver("claude", map[string]stageHandler{
		"quality": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
			close(qualityStarted)
			<-releaseQuality
			return defaultStageRun(args, brief, j, tel)
		},
	})

	tk := buildToolkit(t, kitOpts{cfgJSON: cfgJSON, drivers: map[string]*fakeDriver{"claude": drv}})
	type runRes struct {
		out *stages.Outcome
		err error
	}
	done := make(chan runRes, 1)
	go func() {
		out, err := stages.Run(tk)
		done <- runRes{out, err}
	}()

	<-qualityStarted
	assert.Nil(t, drv.callOf("comments"))
	close(releaseQuality)
	res := <-done
	require.NoError(t, res.err)
	out := res.out

	assert.Nil(t, drv.callOf("logic"))
	assert.Nil(t, drv.callOf("docs"))
	assert.Nil(t, drv.callOf("tests"))
	assert.NotNil(t, drv.callOf("quality"))
	assert.NotNil(t, drv.callOf("comments"))
	for _, r := range out.Records {
		assert.NotEqual(t, "logic", r.Name)
		assert.NotEqual(t, "docs", r.Name)
		assert.NotEqual(t, "tests", r.Name)
	}
}

func TestProfileNameDistinctFromType(t *testing.T) {
	isolateGit(t)
	cfgJSON := `{
		"version": 3,
		"driver": "main",
		"drivers": {
			"main": {
				"type": "codex",
				"bin": "main",
				"levels": [
					{"model": "m-1", "effort": "e1"},
					{"model": "m-2", "effort": "e2"}
				]
			}
		}
	}`
	drv := newFakeDriver("main", nil)
	out, err := stages.Run(buildToolkit(t, kitOpts{
		cfgJSON: cfgJSON,
		drivers: map[string]*fakeDriver{"main": drv},
	}))
	require.NoError(t, err)
	assert.True(t, out.OK())

	logicCall := drv.callOf("logic")
	require.NotNil(t, logicCall)
	assert.Equal(t, "m-1", logicCall.Args.Model)
	assert.Equal(t, "e1", logicCall.Args.Effort)
	assert.Contains(t, logicCall.Args.Prompt, "$reviewing-business-logic")
	assert.Equal(t, "main", logicCall.Brief.Driver)

	for _, r := range out.Records {
		assert.Equal(t, "main", r.Driver)
	}
}

func TestFallbackRateLimitFailover(t *testing.T) {
	isolateGit(t)
	cfgJSON := `{
		"version": 3,
		"driver": "b",
		"drivers": {
			"a": {
				"type": "claude",
				"bin": "a",
				"levels": [
					{"model": "c-1", "effort": "ce1"},
					{"model": "c-2", "effort": "ce2"}
				]
			},
			"b": {
				"type": "codex",
				"bin": "b",
				"levels": [
					{"model": "g-1", "effort": "ge1"},
					{"model": "g-2", "effort": "ge2"}
				]
			},
			"pool": {"type": "fallback", "candidates": ["a", "b"]}
		},
		"stages": {
			"logic": {"driver": "pool"}
		}
	}`

	drvA := newFakeDriver("a", map[string]stageHandler{
		"logic": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
			tel.Accept(&agent.Event{Start: true})
			_ = j.Append(&domain.FindingEvent{
				Meta: domain.Meta{Stage: brief.Stage, Driver: brief.Driver},
				File: "src/Fresh.php", Line: 1, LineEnd: 1, Severity: "major", Text: "partial from a " + testSecret,
			})
			return &agent.Outcome{OK: false, Reason: "rate_limit", Model: args.Model, Effort: args.Effort}, nil
		},
	})
	drvB := newFakeDriver("b", map[string]stageHandler{
		"logic": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
			tel.Accept(&agent.Event{Start: true})
			_ = j.Append(&domain.FindingEvent{
				Meta: domain.Meta{Stage: brief.Stage, Driver: brief.Driver},
				File: "src/Fresh.php", Line: 2, LineEnd: 2, Severity: "minor", Text: "final from b",
			})
			_ = j.Append(&domain.Summary{Meta: domain.Meta{Stage: brief.Stage, Driver: brief.Driver}, Text: "ok"})
			return &agent.Outcome{OK: true, Model: args.Model, Effort: args.Effort}, nil
		},
	})

	tk := buildToolkit(t, kitOpts{
		cfgJSON: cfgJSON,
		drivers: map[string]*fakeDriver{"a": drvA, "b": drvB},
	})
	out, err := stages.Run(tk)
	require.NoError(t, err)
	assert.True(t, out.OK())
	assert.True(t, out.Done["logic"])
	assert.Empty(t, out.Journal.Failures)

	// В финальном журнале только находка b; журнал a перенесён в journal-attempts и вымарывается RedactJournals.
	require.Len(t, out.Journal.Surviving(), 1)
	assert.Equal(t, "final from b", out.Journal.Surviving()[0].Text)
	assert.Equal(t, "b", out.Journal.Surviving()[0].Driver)

	require.NoError(t, tk.Artifacts.RedactJournals())
	archived := filepath.Join(tk.Artifacts.Path, "journal-attempts", "logic-1.jsonl")
	archivedData, err := os.ReadFile(archived)
	require.NoError(t, err)
	assert.Contains(t, string(archivedData), "partial from a")
	assert.NotContains(t, string(archivedData), testSecret)
	assert.Contains(t, string(archivedData), "***REDACTED***")

	// Записей для logic две: сорванная на a и успешная на b.
	var logicRecs []*cost.Stage
	for _, r := range out.Records {
		if r.Name == "logic" || r.Name == "logic-2" {
			logicRecs = append(logicRecs, r)
		}
	}
	require.Len(t, logicRecs, 2)
	assert.Equal(t, "logic", logicRecs[0].Name)
	assert.Equal(t, "a", logicRecs[0].Driver)
	assert.False(t, logicRecs[0].OK)
	assert.Equal(t, "rate_limit", logicRecs[0].Reason)
	assert.Equal(t, "logic-2", logicRecs[1].Name)
	assert.Equal(t, "b", logicRecs[1].Driver)
	assert.True(t, logicRecs[1].OK)

	callA := drvA.callOf("logic")
	callB := drvB.callOf("logic")
	require.NotNil(t, callA)
	require.NotNil(t, callB)
	assert.NotEqual(t, callA.Args.Name, callB.Args.Name)
	assert.Equal(t, "c-1", callA.Args.Model)
	assert.Contains(t, callA.Args.Prompt, "stage:reviewing-business-logic")
	assert.Equal(t, "g-1", callB.Args.Model)
	assert.Equal(t, "ge1", callB.Args.Effort)
	assert.Contains(t, callB.Args.Prompt, "$reviewing-business-logic")
}

func TestFallbackAllRateLimitAndTimeout(t *testing.T) {
	isolateGit(t)
	logicPoolCfg := `{
		"version": 3,
		"driver": "ok",
		"drivers": {
			"ok": {"type": "claude", "bin": "ok"},
			"a": {"type": "claude", "bin": "a"},
			"b": {"type": "codex", "bin": "b"},
			"pool": {"type": "fallback", "candidates": ["a", "b"]}
		},
		"stages": {
			"logic": {"driver": "pool"}
		}
	}`
	assessPoolCfg := `{
		"version": 3,
		"driver": "pool",
		"drivers": {
			"a": {"type": "claude", "bin": "a"},
			"b": {"type": "codex", "bin": "b"},
			"pool": {"type": "fallback", "candidates": ["a", "b"]}
		}
	}`

	t.Run("both rate_limit on logic", func(t *testing.T) {
		drvOK := newFakeDriver("ok", nil)
		drvA := newFakeDriver("a", map[string]stageHandler{
			"logic": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
				return &agent.Outcome{OK: false, Reason: "rate_limit", Model: args.Model}, nil
			},
		})
		drvB := newFakeDriver("b", map[string]stageHandler{
			"logic": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
				return &agent.Outcome{OK: false, Reason: "rate_limit", Model: args.Model}, nil
			},
		})
		out, err := stages.Run(buildToolkit(t, kitOpts{
			cfgJSON: logicPoolCfg,
			drivers: map[string]*fakeDriver{"ok": drvOK, "a": drvA, "b": drvB},
		}))
		require.NoError(t, err)
		assert.False(t, out.Done["logic"])
		require.Len(t, out.Journal.Failures, 1)
		assert.Equal(t, "logic", out.Journal.Failures[0].Stage)
		assert.Equal(t, "rate_limit", out.Journal.Failures[0].Reason)
		var logicRecs int
		for _, r := range out.Records {
			if r.Name == "logic" || r.Name == "logic-2" {
				assert.False(t, r.OK)
				logicRecs++
			}
		}
		assert.Equal(t, 2, logicRecs)
	})

	t.Run("both rate_limit on assess", func(t *testing.T) {
		drvA := newFakeDriver("a", map[string]stageHandler{
			"assess": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
				return &agent.Outcome{OK: false, Reason: "rate_limit", Model: args.Model}, nil
			},
		})
		drvB := newFakeDriver("b", map[string]stageHandler{
			"assess": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
				return &agent.Outcome{OK: false, Reason: "rate_limit", Model: args.Model}, nil
			},
		})
		out, err := stages.Run(buildToolkit(t, kitOpts{
			cfgJSON: assessPoolCfg,
			drivers: map[string]*fakeDriver{"a": drvA, "b": drvB},
		}))
		require.NoError(t, err)
		assert.False(t, out.OK())
		require.NotNil(t, out.Failure)
		assert.Equal(t, "rate_limit", out.Failure.Reason)
	})

	t.Run("timeout does not failover", func(t *testing.T) {
		drvOK := newFakeDriver("ok", nil)
		drvA := newFakeDriver("a", map[string]stageHandler{
			"logic": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
				return &agent.Outcome{OK: false, Reason: "timeout", Model: args.Model}, nil
			},
		})
		drvB := newFakeDriver("b", nil)
		out, err := stages.Run(buildToolkit(t, kitOpts{
			cfgJSON: logicPoolCfg,
			drivers: map[string]*fakeDriver{"ok": drvOK, "a": drvA, "b": drvB},
		}))
		require.NoError(t, err)
		assert.False(t, out.Done["logic"])
		assert.Nil(t, drvB.callOf("logic"))
		require.Len(t, out.Journal.Failures, 1)
		assert.Equal(t, "timeout", out.Journal.Failures[0].Reason)
	})
}

func TestAllLeavesBelowMinRemainingAndLimitsModel(t *testing.T) {
	isolateGit(t)
	cfgJSON := `{
		"version": 3,
		"driver": "ok",
		"drivers": {
			"ok": {"type": "claude", "bin": "ok"},
			"low": {
				"type": "antigravity",
				"bin": "low",
				"minRemaining": 50,
				"levels": [
					{"model": "gemini-4-neon", "effort": "medium"},
					{"model": "gemini-4-carbon", "effort": "high"}
				]
			}
		},
		"stages": {
			"quality": {"driver": "low", "level": 2}
		}
	}`
	drvOK := newFakeDriver("ok", nil)
	drvLow := newFakeDriver("low", nil)
	drvLow.limits = func(context.Context, string) (*agent.Limits, error) {
		return &agent.Limits{
			Status:  ptr("allowed"),
			Windows: map[string]agent.Window{"five_hour": {UsedPercent: 80}}, // remaining 20 < 50
		}, nil
	}

	out, err := stages.Run(buildToolkit(t, kitOpts{
		cfgJSON: cfgJSON,
		drivers: map[string]*fakeDriver{"ok": drvOK, "low": drvLow},
	}))
	require.NoError(t, err)
	assert.True(t, out.OK())
	assert.Empty(t, drvLow.recorded())
	assert.Equal(t, []string{"gemini-4-carbon"}, drvLow.recordedLimits())
	assert.False(t, out.Done["quality"])
	require.Len(t, out.Journal.Failures, 1)
	assert.Equal(t, "quality", out.Journal.Failures[0].Stage)
	assert.Equal(t, "rate_limit", out.Journal.Failures[0].Reason)

	var qualityRec *cost.Stage
	for _, r := range out.Records {
		if r.Name == "quality" {
			qualityRec = r
		}
	}
	require.NotNil(t, qualityRec)
	assert.Equal(t, "low", qualityRec.Driver)
	assert.False(t, qualityRec.OK)
	assert.Equal(t, "rate_limit", qualityRec.Reason)
}

func TestLimitsProbedWithStageRungModel(t *testing.T) {
	isolateGit(t)
	cfgJSON := `{
		"version": 3,
		"driver": "a",
		"drivers": {
			"a": {
				"type": "antigravity",
				"bin": "a",
				"levels": [
					{"model": "ag-1", "effort": "medium"},
					{"model": "ag-2", "effort": "high"}
				]
			},
			"b": {
				"type": "claude",
				"bin": "b",
				"levels": [
					{"model": "cl-1", "effort": "medium"},
					{"model": "cl-2", "effort": "high"}
				]
			},
			"pool": {"type": "balance", "candidates": ["a", "b"], "scope": "stage"}
		},
		"stages": {
			"quality": {"driver": "pool", "level": 2}
		}
	}`
	drvA := newFakeDriver("a", nil)
	drvA.limits = func(context.Context, string) (*agent.Limits, error) {
		return &agent.Limits{Status: ptr("allowed"), Windows: map[string]agent.Window{"five_hour": {UsedPercent: 10}}}, nil
	}
	drvB := newFakeDriver("b", nil)
	drvB.limits = func(context.Context, string) (*agent.Limits, error) {
		return &agent.Limits{Status: ptr("allowed"), Windows: map[string]agent.Window{"five_hour": {UsedPercent: 50}}}, nil
	}

	out, err := stages.Run(buildToolkit(t, kitOpts{
		cfgJSON: cfgJSON,
		drivers: map[string]*fakeDriver{"a": drvA, "b": drvB},
	}))
	require.NoError(t, err)
	assert.True(t, out.OK())

	q := drvA.callOf("quality")
	require.NotNil(t, q)
	assert.Equal(t, "ag-2", q.Args.Model)
	assert.Contains(t, drvA.recordedLimits(), "ag-2")
	assert.Contains(t, drvB.recordedLimits(), "cl-2")
}

func TestDriverArgsAndBrief(t *testing.T) {
	isolateGit(t)
	skillsDir := t.TempDir()
	writeFile(t, skillsDir, "backend/SKILL.md", "---\nname: backend\ndescription: \"Backend rules\"\n---\nBody.\n")
	cfgObj := map[string]any{
		"version":    3,
		"driver":     "claude-1",
		"skillPaths": []string{skillsDir},
		"allow":      []string{"rg", "git log"},
		"drivers": map[string]any{
			"claude-1": map[string]any{
				"type": "claude",
				"bin":  "claude-1",
				"levels": []map[string]string{
					{"model": "c-1", "effort": "e1"},
					{"model": "c-2", "effort": "e2"},
					{"model": "c-3", "effort": "e3"},
					{"model": "c-4", "effort": "e4"},
					{"model": "c-5", "effort": "e5"},
				},
			},
			"codex-1": map[string]any{
				"type": "codex",
				"bin":  "codex-1",
				"levels": []map[string]string{
					{"model": "g-1", "effort": "e1"},
					{"model": "g-2", "effort": "e2"},
					{"model": "g-3", "effort": "e3"},
					{"model": "g-4", "effort": "e4"},
					{"model": "g-5", "effort": "e5"},
					{"model": "g-6", "effort": "e6"},
				},
			},
		},
		"stages": map[string]any{
			"logic":   map[string]any{"timeout": "40m", "allow": []string{"rg", "php -l"}, "skills": map[string]any{"onDemand": []string{"backend"}}},
			"quality": map[string]any{"driver": "codex-1"},
			"skeptic": map[string]any{"driver": "codex-1", "level": 6},
			"docs":    map[string]any{"task": "Check docs.", "paths": []string{"src/**"}},
		},
	}
	cfgBytes, err := json.Marshal(cfgObj)
	require.NoError(t, err)
	cfgJSON := string(cfgBytes)
	claudeDrv := newFakeDriver("claude-1", map[string]stageHandler{
		"assess": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
			tel.Accept(&agent.Event{Start: true})
			_ = j.Append(&domain.Assessment{
				Meta:   domain.Meta{Stage: brief.Stage, Driver: brief.Driver},
				Nature: "behavioral", Risk: "medium", Level: 3, Reason: "medium",
			})
			return &agent.Outcome{OK: true, Model: args.Model, Effort: args.Effort}, nil
		},
		"logic": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
			tel.Accept(&agent.Event{Start: true})
			_ = j.Append(&domain.FindingEvent{
				Meta: domain.Meta{Stage: brief.Stage, Driver: brief.Driver},
				File: "src/Fresh.php", Line: 1, LineEnd: 1, Severity: "major", Text: "bug1",
			})
			_ = j.Append(&domain.Summary{Meta: domain.Meta{Stage: brief.Stage, Driver: brief.Driver}, Text: "done"})
			return &agent.Outcome{OK: true, Model: args.Model, Effort: args.Effort}, nil
		},
	})
	codexDrv := newFakeDriver("codex-1", map[string]stageHandler{
		"quality": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
			tel.Accept(&agent.Event{Start: true})
			_ = j.Append(&domain.FindingEvent{
				Meta: domain.Meta{Stage: brief.Stage, Driver: brief.Driver},
				File: "src/Fresh.php", Line: 1, LineEnd: 1, Severity: "major", Text: "bug2",
			})
			return &agent.Outcome{OK: true, Model: args.Model, Effort: args.Effort}, nil
		},
	})

	tk := buildToolkit(t, kitOpts{
		cfgJSON: cfgJSON,
		issue:   "UNIQUE-TASK-MARKER-9876",
		drivers: map[string]*fakeDriver{"claude-1": claudeDrv, "codex-1": codexDrv},
	})
	out, err := stages.Run(tk)
	require.NoError(t, err)
	assert.True(t, out.OK())

	logicCall := claudeDrv.callOf("logic")
	require.NotNil(t, logicCall)
	assert.True(t, logicCall.Args.Sandbox.ReadOnlyCLI)
	assert.Equal(t, []string{harness.Name, "rg", "git log", "php -l"}, logicCall.Args.Allow)
	assert.Equal(t, []string{"reviewing-business-logic", "backend"}, logicCall.Args.Skills)
	assert.Equal(t, "c-3", logicCall.Args.Model)
	assert.Equal(t, "e3", logicCall.Args.Effort)
	assert.Equal(t, 40*time.Minute, logicCall.Args.Timeout)
	assert.Equal(t, tk.Shared, logicCall.Args.SystemPromptFile)
	assert.True(t, logicCall.Args.ProjectInstructions)
	assert.Equal(t, tk.Materials.Cwd, logicCall.Args.Cwd)
	assert.Contains(t, logicCall.Args.Prompt, "UNIQUE-TASK-MARKER-9876")
	assert.Contains(t, logicCall.Args.Prompt, "stage:reviewing-business-logic")
	assert.Contains(t, logicCall.Brief.Commands, "summary")

	qualityCall := codexDrv.callOf("quality")
	require.NotNil(t, qualityCall)
	assert.Equal(t, "g-2", qualityCall.Args.Model)
	assert.Equal(t, 20*time.Minute, qualityCall.Args.Timeout)
	assert.True(t, qualityCall.Args.ProjectInstructions)
	assert.NotContains(t, qualityCall.Args.Prompt, "UNIQUE-TASK-MARKER-9876")
	assert.Contains(t, qualityCall.Args.Prompt, "$reviewing-code-quality")
	assert.NotContains(t, qualityCall.Brief.Commands, "summary")

	docsCall := claudeDrv.callOf("docs")
	require.NotNil(t, docsCall)
	assert.Contains(t, docsCall.Brief.Commands, "summary")

	dedupeCall := claudeDrv.callOf("dedupe")
	require.NotNil(t, dedupeCall)
	assert.Empty(t, dedupeCall.Args.SystemPromptFile)
	assert.False(t, dedupeCall.Args.ProjectInstructions)

	skepticCall := codexDrv.callOf("skeptic")
	require.NotNil(t, skepticCall)
	assert.Equal(t, "g-6", skepticCall.Args.Model)
	assert.Equal(t, "e6", skepticCall.Args.Effort)
	assert.True(t, skepticCall.Args.ProjectInstructions)
}

func TestAssessorFailureStopsPipeline(t *testing.T) {
	isolateGit(t)
	drv := newFakeDriver("claude", map[string]stageHandler{
		"assess": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
			tel.Accept(&agent.Event{Start: true})
			return &agent.Outcome{OK: false, Reason: "rate_limit", Model: args.Model}, nil
		},
	})

	out, err := stages.Run(buildToolkit(t, kitOpts{drivers: map[string]*fakeDriver{"claude": drv}}))
	require.NoError(t, err)
	assert.False(t, out.OK())
	require.NotNil(t, out.Failure)
	assert.Equal(t, "rate_limit", out.Failure.Reason)
	assert.Nil(t, drv.callOf("logic"))
	assert.Nil(t, drv.callOf("dedupe"))
	assert.Nil(t, drv.callOf("skeptic"))
}

func TestStageLosingWorkAndLostHarnessWrites(t *testing.T) {
	isolateGit(t)

	// Этап logic без сводки (и без stop) считается сорванным.
	t.Run("missing summary", func(t *testing.T) {
		drv := newFakeDriver("claude", map[string]stageHandler{
			"logic": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
				tel.Accept(&agent.Event{Start: true})
				_ = j.Append(&domain.FindingEvent{
					Meta: domain.Meta{Stage: brief.Stage, Driver: brief.Driver},
					File: "src/Fresh.php", Line: 1, LineEnd: 1, Severity: "major", Text: "bug",
				})
				return &agent.Outcome{OK: true, Model: args.Model}, nil
			},
		})
		out, err := stages.Run(buildToolkit(t, kitOpts{drivers: map[string]*fakeDriver{"claude": drv}}))
		require.NoError(t, err)
		assert.False(t, out.Done["logic"])
		require.Len(t, out.Journal.Failures, 1)
		assert.Equal(t, "logic", out.Journal.Failures[0].Stage)
	})

	// Таблица потерянных записей харнесса через Outcome.Events.
	cases := []struct {
		name     string
		command  string
		reply    string
		wantFail bool
	}{
		{"denied batch", "review batch --json '[\n{}\n]'", "Permission to use Bash has been denied", true},
		{"denied summary", "review summary --text 'done'", "Permission to use Bash has been denied", true},
		{"chained read and write", "review list && review finding --file a --line 1 --text 'x'", "Permission denied", true},
		{"codex shell wrapper", "/bin/bash -lc 'review batch --json []'", "сбой харнесса: EROFS", true},
		{"harness refusal", "review finding --file a --line 1 --text 'x'", "Exit code 1\nотказ: строка 1 в a не изменена", false},
		{"unrelated command", "rg missing", "Exit code 1", false},
		{"help command", "review --help; lsd def X", "Exit code 5", false},
		{"read-only harness command", "review diff a.php", "Exit code 1", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			drv := newFakeDriver("claude", map[string]stageHandler{
				"quality": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
					tel.Accept(&agent.Event{Start: true})
					return &agent.Outcome{
						OK:    true,
						Model: args.Model,
						Events: []*agent.Event{
							{Turn: &agent.Turn{Blocks: []agent.Block{{Call: &agent.Call{ID: "c1", Name: "Bash", Command: c.command}}}}},
							{Replies: []agent.Reply{{CallID: "c1", IsError: true, Text: c.reply}}},
						},
					}, nil
				},
			})
			out, err := stages.Run(buildToolkit(t, kitOpts{drivers: map[string]*fakeDriver{"claude": drv}}))
			require.NoError(t, err)
			assert.Equal(t, !c.wantFail, out.Done["quality"])
			if c.wantFail {
				require.Len(t, out.Journal.Failures, 1)
				assert.Equal(t, "quality", out.Journal.Failures[0].Stage)
			} else {
				assert.Empty(t, out.Journal.Failures)
			}
		})
	}
}

func TestJournalFoldingAndThreads(t *testing.T) {
	isolateGit(t)
	discussions := []*gl.Discussion{{
		ID: "old-thread",
		Notes: []*gl.Note{{
			Body: "Верни 3.\n\n<!-- llamer-rev:1111111111111111111111111111111111111111 -->",
			Position: &gl.NotePosition{
				PositionType: "text",
				NewPath:      "src/Fresh.php",
				NewLine:      1,
			},
		}},
	}}

	var dedupeSaw, skepticSaw int
	drv := newFakeDriver("claude", map[string]stageHandler{
		"threads": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
			tel.Accept(&agent.Event{Start: true})
			if !assert.Len(t, brief.Threads, 1) {
				return nil, fmt.Errorf("expected 1 thread, got %d", len(brief.Threads))
			}
			_ = j.Append(&domain.Resolve{
				Meta:   domain.Meta{Stage: brief.Stage, Driver: brief.Driver},
				ID:     brief.Threads[0].ID,
				Place:  brief.Threads[0].At,
				Reason: "исправлено",
			})
			return &agent.Outcome{OK: true, Model: args.Model}, nil
		},
		"logic": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
			tel.Accept(&agent.Event{Start: true})
			_ = j.Append(&domain.FindingEvent{
				Meta: domain.Meta{Stage: brief.Stage, Driver: brief.Driver},
				File: "src/Fresh.php", Line: 1, LineEnd: 1, Severity: "major", Text: "issue A",
			})
			_ = j.Append(&domain.FindingEvent{
				Meta: domain.Meta{Stage: brief.Stage, Driver: brief.Driver},
				File: "src/Fresh.php", Line: 2, LineEnd: 2, Severity: "minor", Text: "issue B",
			})
			_ = j.Append(&domain.Summary{Meta: domain.Meta{Stage: brief.Stage, Driver: brief.Driver}, Text: "logic ok"})
			return &agent.Outcome{OK: true, Model: args.Model}, nil
		},
		"quality": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
			tel.Accept(&agent.Event{Start: true})
			_ = j.Append(&domain.FindingEvent{
				Meta: domain.Meta{Stage: brief.Stage, Driver: brief.Driver},
				File: "src/Fresh.php", Line: 1, LineEnd: 1, Severity: "major", Text: "dup of A",
			})
			return &agent.Outcome{OK: true, Model: args.Model}, nil
		},
		"dedupe": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
			tel.Accept(&agent.Event{Start: true})
			st := domain.ReadRunState(brief.JournalDir)
			dedupeSaw = len(st.Findings)
			// Снимаем находку от quality как дубликат первой от logic.
			var firstLogic, dupQuality int
			for _, f := range st.Findings {
				if f.Stage == "logic" && f.Line == 1 {
					firstLogic = f.ID
				}
				if f.Stage == "quality" {
					dupQuality = f.ID
				}
			}
			_ = j.Append(&domain.Dupe{Meta: domain.Meta{Stage: brief.Stage}, ID: dupQuality, Of: firstLogic, Reason: "same"})
			return &agent.Outcome{OK: true, Model: args.Model}, nil
		},
		"skeptic": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
			tel.Accept(&agent.Event{Start: true})
			kept := domain.ReadRunState(brief.JournalDir).Kept()
			skepticSaw = len(kept)
			for _, f := range kept {
				_ = j.Append(&domain.Verdict{
					Meta:    domain.Meta{Stage: brief.Stage},
					ID:      f.ID,
					Refuted: f.Line == 2,
					Reason:  "checked",
				})
			}
			return &agent.Outcome{OK: true, Model: args.Model}, nil
		},
	})

	out, err := stages.Run(buildToolkit(t, kitOpts{
		discussions: discussions,
		drivers:     map[string]*fakeDriver{"claude": drv},
	}))
	require.NoError(t, err)
	assert.True(t, out.OK())
	assert.Equal(t, 3, dedupeSaw)
	assert.Equal(t, 2, skepticSaw)
	require.Len(t, out.Journal.Surviving(), 1)
	assert.Equal(t, "issue A", out.Journal.Surviving()[0].Text)
	require.Len(t, out.Journal.Resolved, 1)
	assert.Equal(t, "old-thread", out.Journal.Resolved[0].ID)
	assert.True(t, out.Done["assess"])
	assert.True(t, out.Done["threads"])
	assert.True(t, out.Done["logic"])
	assert.True(t, out.Done["quality"])
	assert.True(t, out.Done["dedupe"])
	assert.True(t, out.Done["skeptic"])
}

func TestContextCancellationMidStage(t *testing.T) {
	isolateGit(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	drv := newFakeDriver("claude", map[string]stageHandler{
		"logic": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
			tel.Accept(&agent.Event{Start: true})
			cancel()
			<-ctx.Done()
			return &agent.Outcome{OK: false, Reason: "killed", Model: args.Model}, nil
		},
	})

	_, err := stages.Run(buildToolkit(t, kitOpts{
		ctx:     ctx,
		drivers: map[string]*fakeDriver{"claude": drv},
	}))
	require.ErrorIs(t, err, context.Canceled)
	assert.Nil(t, drv.callOf("dedupe"))
	assert.Nil(t, drv.callOf("skeptic"))
}

func TestParallelBranchesSiblingsAndFolding(t *testing.T) {
	isolateGit(t)
	cfgJSON := `{
		"version": 3,
		"driver": "a",
		"drivers": {
			"a": {"type": "claude", "bin": "a"},
			"b": {"type": "codex", "bin": "b"},
			"dual": {"type": "parallel", "candidates": ["a", "b"]}
		},
		"stages": {
			"logic": {"driver": "dual"}
		}
	}`
	drvA := newFakeDriver("a", map[string]stageHandler{
		"logic·a": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
			tel.Accept(&agent.Event{Start: true})
			_ = j.Append(&domain.FindingEvent{
				Meta: domain.Meta{Stage: brief.Stage, Driver: brief.Driver},
				File: "src/Fresh.php", Line: 1, LineEnd: 1, Severity: "major", Text: "from a",
			})
			_ = j.Append(&domain.Summary{Meta: domain.Meta{Stage: brief.Stage, Driver: brief.Driver}, Text: "sum a"})
			return &agent.Outcome{OK: true, Model: args.Model, Effort: args.Effort}, nil
		},
	})
	drvB := newFakeDriver("b", map[string]stageHandler{
		"logic·b": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
			tel.Accept(&agent.Event{Start: true})
			_ = j.Append(&domain.FindingEvent{
				Meta: domain.Meta{Stage: brief.Stage, Driver: brief.Driver},
				File: "src/Fresh.php", Line: 2, LineEnd: 2, Severity: "minor", Text: "from b",
			})
			_ = j.Append(&domain.Summary{Meta: domain.Meta{Stage: brief.Stage, Driver: brief.Driver}, Text: "sum b"})
			return &agent.Outcome{OK: true, Model: args.Model, Effort: args.Effort}, nil
		},
	})

	out, err := stages.Run(buildToolkit(t, kitOpts{
		cfgJSON: cfgJSON,
		drivers: map[string]*fakeDriver{"a": drvA, "b": drvB},
	}))
	require.NoError(t, err)
	assert.True(t, out.OK())
	assert.True(t, out.Done["logic"])

	callA := drvA.callOf("logic·a")
	callB := drvB.callOf("logic·b")
	require.NotNil(t, callA)
	require.NotNil(t, callB)
	assert.Equal(t, "logic·a", callA.Args.Name)
	assert.Equal(t, "logic·b", callB.Args.Name)
	assert.Equal(t, []string{"logic·b"}, callA.Brief.Siblings)
	assert.Equal(t, []string{"logic·a"}, callB.Brief.Siblings)

	require.Len(t, out.Journal.Surviving(), 2)
	var stagesFound []string
	for _, f := range out.Journal.Surviving() {
		stagesFound = append(stagesFound, f.Stage)
	}
	assert.ElementsMatch(t, []string{"logic·a", "logic·b"}, stagesFound)

	// Дедупликация и скептик получают имена экземпляров.
	dedupeCall := drvA.callOf("dedupe")
	require.NotNil(t, dedupeCall)
	assert.Contains(t, dedupeCall.Args.Prompt, "logic·a")
	assert.Contains(t, dedupeCall.Args.Prompt, "logic·b")
	skepticCall := drvA.callOf("skeptic")
	require.NotNil(t, skepticCall)
	assert.Contains(t, skepticCall.Args.Prompt, "logic·a")
	assert.Contains(t, skepticCall.Args.Prompt, "logic·b")
}

func TestParallelOverPoolsAndBranchFailover(t *testing.T) {
	isolateGit(t)
	cfgJSON := `{
		"version": 3,
		"driver": "b1",
		"drivers": {
			"a1": {"type": "claude", "bin": "a1"},
			"a2": {"type": "claude", "bin": "a2"},
			"b1": {"type": "codex", "bin": "b1"},
			"pool-a": {"type": "fallback", "candidates": ["a1", "a2"]},
			"pool-b": {"type": "balance", "candidates": ["b1"]},
			"dual": {"type": "parallel", "candidates": ["pool-a", "pool-b"]}
		},
		"stages": {
			"logic": {"driver": "dual"}
		}
	}`
	drvA1 := newFakeDriver("a1", map[string]stageHandler{
		"logic·pool-a": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
			return &agent.Outcome{OK: false, Reason: "rate_limit", Model: args.Model, Effort: args.Effort}, nil
		},
	})
	drvA2 := newFakeDriver("a2", nil)
	drvB1 := newFakeDriver("b1", nil)

	out, err := stages.Run(buildToolkit(t, kitOpts{
		cfgJSON: cfgJSON,
		drivers: map[string]*fakeDriver{"a1": drvA1, "a2": drvA2, "b1": drvB1},
	}))
	require.NoError(t, err)
	assert.True(t, out.OK())
	assert.True(t, out.Done["logic"])
	assert.Empty(t, out.Journal.Failures)

	callA1 := drvA1.callOf("logic·pool-a")
	callA2 := drvA2.callOf("logic·pool-a")
	callB1 := drvB1.callOf("logic·pool-b")
	require.NotNil(t, callA1)
	require.NotNil(t, callA2)
	require.NotNil(t, callB1)
	assert.Equal(t, "logic·pool-a", callA1.Args.Name)
	assert.Equal(t, "a1", callA1.Brief.Driver)
	assert.Equal(t, "logic·pool-a-2", callA2.Args.Name)
	assert.Equal(t, "a2", callA2.Brief.Driver)
	assert.Equal(t, "logic·pool-b", callB1.Args.Name)
	assert.Equal(t, "b1", callB1.Brief.Driver)
	assert.Equal(t, []string{"logic·pool-b"}, callA2.Brief.Siblings)
	assert.Equal(t, []string{"logic·pool-a"}, callB1.Brief.Siblings)

	var poolARecs []*cost.Stage
	for _, r := range out.Records {
		if r.Name == "logic·pool-a" || r.Name == "logic·pool-a-2" {
			poolARecs = append(poolARecs, r)
		}
	}
	require.Len(t, poolARecs, 2)
	assert.Equal(t, "logic·pool-a", poolARecs[0].Name)
	assert.Equal(t, "a1", poolARecs[0].Driver)
	assert.False(t, poolARecs[0].OK)
	assert.Equal(t, "logic·pool-a-2", poolARecs[1].Name)
	assert.Equal(t, "a2", poolARecs[1].Driver)
	assert.True(t, poolARecs[1].OK)
}

func TestParallelRequireAnyAndAll(t *testing.T) {
	isolateGit(t)

	// any: ветка b не готова (config-env gap) → драйвер b не вызван, StageFailed в журнале, Done[logic]=true.
	t.Run("any with unready branch", func(t *testing.T) {
		cfgJSON := `{
			"version": 3,
			"driver": "a",
			"drivers": {
				"a": {"type": "claude", "bin": "a"},
				"b": {"type": "claude", "bin": "b", "env": {"CLAUDE_CONFIG_DIR": "${MISSING_BRANCH_DIR}"}},
				"dual": {"type": "parallel", "candidates": ["a", "b"], "require": "any"}
			},
			"stages": {
				"logic": {"driver": "dual"}
			}
		}`
		drvA := newFakeDriver("a", nil)
		drvB := newFakeDriver("b", nil)
		out, err := stages.Run(buildToolkit(t, kitOpts{
			cfgJSON: cfgJSON,
			drivers: map[string]*fakeDriver{"a": drvA, "b": drvB},
		}))
		require.NoError(t, err)
		assert.True(t, out.OK())
		assert.True(t, out.Done["logic"])
		assert.Empty(t, drvB.recorded())
		for _, r := range out.Records {
			assert.NotEqual(t, "logic·b", r.Name)
		}
		require.Len(t, out.Journal.Failures, 1)
		assert.Equal(t, "logic·b", out.Journal.Failures[0].Stage)
		assert.Equal(t, "logic", out.Journal.Failures[0].Key)
		assert.NotEqual(t, "rate_limit", out.Journal.Failures[0].Reason)
	})

	// any: срыв одной ветки (other) → Done[logic]=true; срыв обеих → Done[logic]=false.
	t.Run("any one fails and both fail", func(t *testing.T) {
		cfgJSON := `{
			"version": 3,
			"driver": "ok",
			"drivers": {
				"ok": {"type": "claude", "bin": "ok"},
				"a": {"type": "claude", "bin": "a"},
				"b": {"type": "codex", "bin": "b"},
				"dual": {"type": "parallel", "candidates": ["a", "b"], "require": "any"}
			},
			"stages": {
				"logic": {"driver": "dual"}
			}
		}`
		failOther := func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
			return &agent.Outcome{OK: false, Reason: "other", Model: args.Model}, nil
		}
		outOne, err := stages.Run(buildToolkit(t, kitOpts{
			cfgJSON: cfgJSON,
			drivers: map[string]*fakeDriver{
				"ok": newFakeDriver("ok", nil),
				"a":  newFakeDriver("a", nil),
				"b":  newFakeDriver("b", map[string]stageHandler{"logic·b": failOther}),
			},
		}))
		require.NoError(t, err)
		assert.True(t, outOne.Done["logic"])
		require.Len(t, outOne.Journal.Failures, 1)
		assert.Equal(t, "logic·b", outOne.Journal.Failures[0].Stage)

		outBoth, err := stages.Run(buildToolkit(t, kitOpts{
			cfgJSON: cfgJSON,
			drivers: map[string]*fakeDriver{
				"ok": newFakeDriver("ok", nil),
				"a":  newFakeDriver("a", map[string]stageHandler{"logic·a": failOther}),
				"b":  newFakeDriver("b", map[string]stageHandler{"logic·b": failOther}),
			},
		}))
		require.NoError(t, err)
		assert.False(t, outBoth.Done["logic"])
		assert.Len(t, outBoth.Journal.Failures, 2)
	})

	// all: срыв b → нет Done[logic]; обе OK → Done[logic]=true.
	t.Run("all one fails vs both ok", func(t *testing.T) {
		cfgJSON := `{
			"version": 3,
			"driver": "ok",
			"drivers": {
				"ok": {"type": "claude", "bin": "ok"},
				"a": {"type": "claude", "bin": "a"},
				"b": {"type": "codex", "bin": "b"},
				"dual": {"type": "parallel", "candidates": ["a", "b"], "require": "all"}
			},
			"stages": {
				"logic": {"driver": "dual"}
			}
		}`
		failOther := func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
			return &agent.Outcome{OK: false, Reason: "other", Model: args.Model}, nil
		}
		outFail, err := stages.Run(buildToolkit(t, kitOpts{
			cfgJSON: cfgJSON,
			drivers: map[string]*fakeDriver{
				"ok": newFakeDriver("ok", nil),
				"a":  newFakeDriver("a", nil),
				"b":  newFakeDriver("b", map[string]stageHandler{"logic·b": failOther}),
			},
		}))
		require.NoError(t, err)
		assert.False(t, outFail.Done["logic"])
		require.Len(t, outFail.Journal.Failures, 1)

		outOK, err := stages.Run(buildToolkit(t, kitOpts{
			cfgJSON: cfgJSON,
			drivers: map[string]*fakeDriver{
				"ok": newFakeDriver("ok", nil),
				"a":  newFakeDriver("a", nil),
				"b":  newFakeDriver("b", nil),
			},
		}))
		require.NoError(t, err)
		assert.True(t, outOK.Done["logic"])
		assert.Empty(t, outOK.Journal.Failures)
	})

	// Этап на parallel не поднялся по маскам → ни одного вызова, нет Done, нет StageFailed.
	t.Run("skipped by path masks", func(t *testing.T) {
		cfgJSON := `{
			"version": 3,
			"driver": "ok",
			"drivers": {
				"ok": {"type": "claude", "bin": "ok"},
				"a": {"type": "claude", "bin": "a"},
				"b": {"type": "claude", "bin": "b", "env": {"CLAUDE_CONFIG_DIR": "${MISSING_BRANCH_DIR}"}},
				"dual": {"type": "parallel", "candidates": ["a", "b"], "require": "any"}
			},
			"stages": {
				"docs": {"task": "Check docs.", "driver": "dual", "paths": ["docs/**"]}
			}
		}`
		drvA := newFakeDriver("a", nil)
		drvB := newFakeDriver("b", nil)
		out, err := stages.Run(buildToolkit(t, kitOpts{
			cfgJSON: cfgJSON,
			drivers: map[string]*fakeDriver{
				"ok": newFakeDriver("ok", nil),
				"a":  drvA,
				"b":  drvB,
			},
		}))
		require.NoError(t, err)
		assert.Empty(t, drvA.recorded())
		assert.Empty(t, drvB.recorded())
		assert.False(t, out.Done["docs"])
		assert.Empty(t, out.Journal.Failures)
	})
}

func TestUnreadablePathInStageCommand(t *testing.T) {
	isolateGit(t)
	dir := filepath.Join(t.TempDir(), "closed")
	require.NoError(t, os.Mkdir(dir, 0))
	drv := newFakeDriver("claude", map[string]stageHandler{
		"logic": func(ctx context.Context, args drivers.Args, brief *harness.Brief, j *domain.Journal, tel *agent.Telemetry) (*agent.Outcome, error) {
			tel.Accept(&agent.Event{Turn: &agent.Turn{Blocks: []agent.Block{{
				Call: &agent.Call{Name: "Bash", Command: "ls -ld " + dir + "/pkg " + strings.Repeat("x", 5000)},
			}}}})
			return defaultStageRun(args, brief, j, tel)
		},
	})
	_, err := stages.Run(buildToolkit(t, kitOpts{drivers: map[string]*fakeDriver{"claude": drv}}))
	require.NoError(t, err)
}
