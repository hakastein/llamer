package stages_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/hakastein/llamer/internal/config"
	"github.com/hakastein/llamer/internal/domain"
	"github.com/hakastein/llamer/internal/harness"
	"github.com/hakastein/llamer/internal/materials"
	artifacts "github.com/hakastein/llamer/internal/reviewartifacts"
	"github.com/hakastein/llamer/internal/stages"
	"github.com/hakastein/llamer/internal/workflow"
	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/router"
	"github.com/hakastein/smith/skills"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testSecret = "tok-failover-secret-987654"

func TestMain(m *testing.M) {
	_ = os.Setenv("TEST_STAGE_TOKEN", testSecret)
	os.Exit(m.Run())
}

type agentRun struct {
	args    drivers.Args
	brief   harness.Brief
	journal *domain.Journal
	tel     *agent.Telemetry
}

// fakeAgent — профиль маршрута с подставным драйвером; act nil — успешный запуск без записей.
type fakeAgent struct {
	act          func(agentRun) *agent.Outcome
	silent       bool
	levels       int // 0 — две ступени
	usedPercent  float64
	minRemaining float64
	gaps         []drivers.Gap

	runs   []agentRun
	probed []string
}

func (a *fakeAgent) Run(_ context.Context, args drivers.Args, tel *agent.Telemetry) (*agent.Outcome, error) {
	run := agentRun{args: args, tel: tel}
	for _, kv := range args.Env {
		if path, ok := strings.CutPrefix(kv, harness.BriefEnv+"="); ok {
			data, err := os.ReadFile(path)
			if err != nil {
				return nil, err
			}
			if err := json.Unmarshal(data, &run.brief); err != nil {
				return nil, err
			}
		}
	}
	run.journal = domain.OpenJournal(run.brief.JournalDir, run.brief.Stage)
	a.runs = append(a.runs, run)
	if !a.silent {
		tel.Accept(&agent.Event{Start: true})
	}
	if a.act == nil {
		return &agent.Outcome{OK: true}, nil
	}
	return a.act(run), nil
}

func (a *fakeAgent) Limits(_ context.Context, model string) (*agent.Limits, error) {
	a.probed = append(a.probed, model)
	status := "allowed"
	return &agent.Limits{Status: &status, Windows: map[string]agent.Window{"five_hour": {UsedPercent: a.usedPercent}}}, nil
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=test", "-c", "user.email=test@localhost"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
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

func library(t *testing.T) *skills.Library {
	t.Helper()
	lib, err := skills.LoadLibrary(fstest.MapFS{}, []string{"testdata/skills"})
	require.NoError(t, err)
	return lib
}

// newRunner — исполнитель на маршруте pool из профилей a и b; тип маршрута — routeType.
func newRunner(t *testing.T, routeType string, a, b *fakeAgent) *stages.Runner {
	t.Helper()
	ctx := t.Context()
	repo := t.TempDir()
	runGit(t, repo, "init", "-q", "-b", "main")
	runGit(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	base := runGit(t, repo, "rev-parse", "HEAD")
	writeFile(t, repo, "src/Fresh.php", "<?php\nreturn DIFF_LINE;\n")
	writeFile(t, repo, "src/Noted.php", "<?php\n// COMMENT_LINE\nreturn 1;\n")
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-q", "-m", "head")

	art, err := artifacts.Open(t.TempDir(), time.Unix(1700000000, 0))
	require.NoError(t, err)
	diff, err := materials.OverRange(ctx, base, []string{base, "HEAD"}, repo)
	require.NoError(t, err)
	text, err := diff.Text(ctx, 0)
	require.NoError(t, err)
	diffPath, err := art.SaveDiff("task", text)
	require.NoError(t, err)
	m := &materials.Materials{
		Diff: diff, RequestDiff: diff, TaskAnchors: diff, DiffPath: diffPath, Cwd: repo,
		Task: &materials.TaskChanges{Kind: "explicit", BaseSha: base, Diff: diff},
		Threads: []materials.Thread{
			{ID: "open-thread", Ours: true, File: "src/Fresh.php", Line: 2, Text: "OPEN_THREAD_TEXT"},
			{ID: "human-thread", File: "src/Fresh.php", Line: 1, Text: "HUMAN_THREAD_TEXT"},
		},
	}

	agents := map[string]*fakeAgent{"a": a, "b": b}
	cfg := &config.Config{Driver: "pool", Levels: map[string][]config.Level{}}
	nodes := []router.Node{{Name: "pool", Type: routeType, Candidates: []string{"a", "b"}}}
	for _, name := range []string{"a", "b"} {
		nodes = append(nodes, router.Node{Name: name, Type: "fake", Settings: drivers.Settings{Bin: name},
			MinRemaining: agents[name].minRemaining, Gaps: agents[name].gaps})
		cfg.Levels[name] = []config.Level{{Model: name + "-1", Effort: "low"}, {Model: name + "-2", Effort: "high"}}
		if n := agents[name].levels; n > 0 {
			cfg.Levels[name] = cfg.Levels[name][:n]
		}
	}
	cfg.Graph, err = router.Compile(nodes, router.Factories{"fake": {
		Gaps: func(context.Context, drivers.Settings, map[string]string) []drivers.Gap { return nil },
		New:  func(s drivers.Settings, _ drivers.Setup) (drivers.Driver, error) { return agents[s.Bin], nil },
	}})
	require.NoError(t, err)
	ready := cfg.Graph.Check(ctx, []string{"pool"}, nil)
	rt, err := router.New(cfg.Graph, ready, drivers.Setup{}, time.Now)
	require.NoError(t, err)

	return &stages.Runner{Artifacts: art, Router: rt, Readiness: ready, Materials: m, Library: library(t), Config: cfg, SharedDir: t.TempDir()}
}

func execute(t *testing.T, r *stages.Runner, l workflow.Launch) workflow.Execution {
	t.Helper()
	l.Name = l.Stage.Name
	if l.Level == 0 {
		l.Level = 1
	}
	ex, err := r.Execute(t.Context(), l, func() {})
	require.NoError(t, err)
	return ex
}

func finish(ok bool, reason string) func(agentRun) *agent.Outcome {
	return func(agentRun) *agent.Outcome { return &agent.Outcome{OK: ok, Reason: reason} }
}

func TestRateLimitMovesStageToNextProfile(t *testing.T) {
	t.Parallel()
	record := func(text string, out *agent.Outcome) func(agentRun) *agent.Outcome {
		return func(run agentRun) *agent.Outcome {
			_ = run.journal.Append(&domain.FindingEvent{Meta: domain.Meta{Stage: run.brief.Stage, Driver: run.brief.Driver},
				File: "src/Fresh.php", Line: 1, LineEnd: 1, Severity: "minor", Text: text})
			return out
		}
	}
	a := &fakeAgent{act: record("partial "+testSecret, &agent.Outcome{Reason: "rate_limit"})}
	b := &fakeAgent{act: record("final", &agent.Outcome{OK: true})}
	r := newRunner(t, router.Fallback, a, b)

	ex := execute(t, r, workflow.Launch{Stage: &workflow.Stage{Name: "logic"}})

	assert.Nil(t, ex.Failure)
	require.Len(t, ex.Attempts, 2)
	assert.Equal(t, []any{"logic", "a", false, "rate_limit"}, []any{ex.Attempts[0].Name, ex.Attempts[0].Driver, ex.Attempts[0].OK, ex.Attempts[0].Reason})
	assert.Equal(t, []any{"logic_attempt2", "b", true}, []any{ex.Attempts[1].Name, ex.Attempts[1].Driver, ex.Attempts[1].OK})
	assert.NotEqual(t, a.runs[0].args.Name, b.runs[0].args.Name)

	findings := domain.ReadRunState(b.runs[0].brief.JournalDir).Findings
	require.Len(t, findings, 1)
	assert.Equal(t, "final", findings[0].Text)
	assert.Equal(t, 2, findings[0].ID)

	require.NoError(t, r.Artifacts.RedactJournals())
	journal, err := os.ReadFile(filepath.Join(b.runs[0].brief.JournalDir, "logic.jsonl"))
	require.NoError(t, err)
	assert.Contains(t, string(journal), "partial")
	assert.NotContains(t, string(journal), testSecret)
}

func TestFailedAttempts(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		a, b         *fakeAgent
		wantReason   string
		wantAttempts int
	}{
		"every profile is limited":        {&fakeAgent{act: finish(false, "rate_limit")}, &fakeAgent{act: finish(false, "rate_limit")}, "rate_limit", 2},
		"timeout stays with profile":      {&fakeAgent{act: finish(false, "timeout")}, &fakeAgent{}, "timeout", 1},
		"every profile below its minimum": {&fakeAgent{usedPercent: 80, minRemaining: 50}, &fakeAgent{usedPercent: 90, minRemaining: 50}, "rate_limit", 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := execute(t, newRunner(t, router.Fallback, c.a, c.b), workflow.Launch{Stage: &workflow.Stage{Name: "logic"}})
			require.NotNil(t, ex.Failure)
			assert.Equal(t, c.wantReason, ex.Failure.Reason)
			assert.Len(t, ex.Attempts, c.wantAttempts)
		})
	}
}

func TestLimitsProbedForModelOfLevel(t *testing.T) {
	t.Parallel()
	a, b := &fakeAgent{usedPercent: 50}, &fakeAgent{usedPercent: 10}
	execute(t, newRunner(t, router.Balance, a, b), workflow.Launch{Stage: &workflow.Stage{Name: "logic"}, Level: 2})
	assert.Equal(t, []string{"a-2"}, a.probed)
	assert.Equal(t, []string{"b-2"}, b.probed)
	assert.Empty(t, a.runs)
	require.Len(t, b.runs, 1)
	assert.Equal(t, "b-2", b.runs[0].args.Model)
}

func TestStageNotStarted(t *testing.T) {
	t.Parallel()
	gap := []drivers.Gap{{ID: "config-env"}}
	for name, c := range map[string]struct{ a, b *fakeAgent }{
		"level is outside the ladder of one profile": {&fakeAgent{}, &fakeAgent{levels: 1}},
		"no profile is ready":                        {&fakeAgent{gaps: gap}, &fakeAgent{gaps: gap}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := execute(t, newRunner(t, router.Fallback, c.a, c.b),
				workflow.Launch{Stage: &workflow.Stage{Name: "logic", Optional: true}, Level: 2})
			require.NotNil(t, ex.Failure)
			assert.NotEmpty(t, ex.Failure.Reason)
			assert.Empty(t, c.a.runs)
			assert.Empty(t, c.b.runs)
		})
	}
}

func TestDriverArgsAndBrief(t *testing.T) {
	t.Parallel()
	a := &fakeAgent{}
	r := newRunner(t, router.Fallback, a, &fakeAgent{})
	assess := &harness.DeclaredCommand{Name: "assess", Options: []harness.DeclaredOption{{Name: "level", Type: "integer", Min: 1, Max: 5}}}
	finding := &domain.Finding{ID: 7, FindingEvent: domain.FindingEvent{Meta: domain.Meta{Stage: "quality"},
		File: "src/Fresh.php", Line: 2, LineEnd: 2, Severity: "major", Text: "FINDING_TEXT"}}

	execute(t, r, workflow.Launch{
		Stage: &workflow.Stage{
			Name: "logic", Timeout: 40 * time.Minute, ProjectInstructions: true,
			Instructions: []workflow.Instruction{{Text: "STAGE_TEXT"}, {Skill: "method"}},
			Skills:       []string{"backend"}, Allow: []string{"rg", "git log"},
			Commands: []string{"finding", "assess"}, Declared: []*harness.DeclaredCommand{assess},
		},
		Level: 2, Visible: []string{"quality"}, Instructions: []string{"LAUNCH_TEXT"}, Findings: []*domain.Finding{finding},
		Data:    []*workflow.Datum{{Name: "issue", Description: "DATA_DESCRIPTION", Text: "DATA_TEXT"}},
		Threads: r.Materials.Threads[:1],
	})

	require.Len(t, a.runs, 1)
	args, brief := a.runs[0].args, a.runs[0].brief
	assert.Equal(t, []string{harness.Name, "rg", "git log"}, args.Allow)
	assert.Equal(t, []string{"backend"}, args.Skills)
	assert.Equal(t, []string{"a-2", "high"}, []string{args.Model, args.Effort})
	assert.Equal(t, 40*time.Minute, args.Timeout)
	assert.True(t, args.ProjectInstructions)
	assert.Equal(t, r.Materials.Cwd, args.Cwd)
	assert.True(t, args.Sandbox.ReadOnlyCLI)
	for _, part := range []string{"STAGE_TEXT", "SKILL_BODY", "LAUNCH_TEXT", "FINDING_TEXT", "quality", "return DIFF_LINE;",
		"DATA_DESCRIPTION", "DATA_TEXT", "open-thread", "OPEN_THREAD_TEXT"} {
		assert.Contains(t, args.Prompt, part)
	}
	assert.NotContains(t, args.Prompt, "SKILL_HEADER")
	skillDir := regexp.MustCompile(`SKILL_BODY\s+[^\n/]*(/[^\s` + "`" + `"»]+)`).FindStringSubmatch(args.Prompt)
	require.NotNil(t, skillDir, "за текстом скилла нет пути к его каталогу")
	assert.FileExists(t, filepath.Join(strings.TrimRight(skillDir[1], "/."), "reference.md"))

	assert.Equal(t, "logic", brief.Stage)
	assert.Equal(t, "a", brief.Driver)
	assert.Equal(t, []string{"quality"}, brief.Visible)
	assert.Equal(t, []*harness.DeclaredCommand{assess}, brief.Declared)
	assert.Subset(t, brief.Commands, []string{"finding", "assess"})
	require.Len(t, brief.Threads, 1)
	assert.Equal(t, "open-thread", brief.Threads[0].ID)
}

func TestSharedSystemPrompt(t *testing.T) {
	t.Parallel()
	a := &fakeAgent{}
	r := newRunner(t, router.Fallback, a, &fakeAgent{})
	whole := []*materials.Diff{r.Materials.Diff}
	for _, l := range []workflow.Launch{
		{Stage: &workflow.Stage{Name: "logic"}, Diffs: whole},
		{Stage: &workflow.Stage{Name: "quality"}, Diffs: whole},
		{Stage: &workflow.Stage{Name: "skeptic"}, Diffs: whole, Threads: r.Materials.Threads},
		{Stage: &workflow.Stage{Name: "comments"}, Diffs: []*materials.Diff{r.Materials.Diff.Comments()}},
		{Stage: &workflow.Stage{Name: "dedupe"}},
	} {
		execute(t, r, l)
	}
	require.Len(t, a.runs, 5)
	logic, quality, skeptic, comments, dedupe := a.runs[0].args, a.runs[1].args, a.runs[2].args, a.runs[3].args, a.runs[4].args

	assert.Equal(t, logic.SystemPromptFile, quality.SystemPromptFile)
	assert.NotEqual(t, logic.SystemPromptFile, skeptic.SystemPromptFile)
	diffOnly, err := os.ReadFile(logic.SystemPromptFile)
	require.NoError(t, err)
	assert.Contains(t, string(diffOnly), "DIFF_LINE")
	assert.NotContains(t, string(diffOnly), "HUMAN_THREAD_TEXT")
	both, err := os.ReadFile(skeptic.SystemPromptFile)
	require.NoError(t, err)
	for _, part := range []string{"DIFF_LINE", "HUMAN_THREAD_TEXT", "human-thread"} {
		assert.Contains(t, string(both), part)
	}

	assert.Empty(t, comments.SystemPromptFile)
	assert.Contains(t, comments.Prompt, "COMMENT_LINE")
	assert.Empty(t, dedupe.SystemPromptFile)
	for _, args := range []drivers.Args{logic, comments, dedupe} {
		assert.NotContains(t, args.Prompt, "DIFF_LINE")
	}
}

func TestStageLosingWork(t *testing.T) {
	t.Parallel()
	const denied = "Permission to use Bash has been denied"
	call := func(command, reply string) func(agentRun) *agent.Outcome {
		return func(agentRun) *agent.Outcome {
			return &agent.Outcome{OK: true, Events: []*agent.Event{
				{Turn: &agent.Turn{Blocks: []agent.Block{{Call: &agent.Call{ID: "c1", Name: "Bash", Command: command}}}}},
				{Replies: []agent.Reply{{CallID: "c1", IsError: true, Text: reply}}},
			}}
		}
	}
	write := func(e domain.Event) func(agentRun) *agent.Outcome {
		return func(run agentRun) *agent.Outcome {
			e.Header().Stage = run.brief.Stage
			_ = run.journal.Append(e)
			return &agent.Outcome{OK: true}
		}
	}
	for name, c := range map[string]struct {
		act      func(agentRun) *agent.Outcome
		required []string
		lost     bool
	}{
		"batch is denied":              {act: call("review batch --json '[\n{}\n]'", denied), lost: true},
		"declared command is denied":   {act: call("review assess --level 3", denied), lost: true},
		"write after read is denied":   {act: call("review list && review finding --file a --line 1 --text 'x'", denied), lost: true},
		"write in shell wrapper fails": {act: call("/bin/bash -lc 'review batch --json []'", "сбой харнесса: EROFS"), lost: true},
		"command refuses the write":    {act: call("review finding --file a --line 1 --text 'x'", "Exit code 1\nотказ: строка 1 в a не изменена")},
		"another command fails":        {act: call("rg missing", "Exit code 1")},
		"help fails":                   {act: call("review --help; lsd def X", "Exit code 5")},
		"reading command fails":        {act: call("review diff a.php", "Exit code 1")},
		"required command is missing":  {required: []string{"assess"}, lost: true},
		"stop without required":        {act: write(&domain.Stop{Reason: "no access"}), required: []string{"assess"}, lost: true},
		"declared command is recorded": {act: write(&domain.Command{Command: "assess", Values: map[string]any{"level": 3}}), required: []string{"assess"}},
		"summary is recorded":          {act: write(&domain.Summary{Text: "done"}), required: []string{"summary"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := execute(t, newRunner(t, router.Fallback, &fakeAgent{act: c.act}, &fakeAgent{}), workflow.Launch{Stage: &workflow.Stage{
				Name: "logic", Commands: []string{"finding", "batch", "summary", "assess"}, Required: c.required,
				Declared: []*harness.DeclaredCommand{{Name: "assess"}},
			}})
			require.Len(t, ex.Attempts, 1)
			assert.Equal(t, !c.lost, ex.Attempts[0].OK)
			assert.Equal(t, c.lost, ex.Failure != nil)
		})
	}
}

func TestRespondingReportedWhileAgentWorks(t *testing.T) {
	t.Parallel()
	for name, limited := range map[string]bool{"model responds": false, "first attempt ends without response": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			responded := make(chan struct{})
			var once sync.Once
			a := &fakeAgent{act: finish(false, "rate_limit"), silent: true}
			waiting := &fakeAgent{silent: limited, act: func(agentRun) *agent.Outcome {
				select {
				case <-responded:
					return &agent.Outcome{OK: true}
				case <-time.After(5 * time.Second):
					return &agent.Outcome{Reason: "responding not reported"}
				}
			}}
			b := waiting
			if !limited {
				a, b = waiting, &fakeAgent{}
			}
			ex, err := newRunner(t, router.Fallback, a, b).Execute(t.Context(),
				workflow.Launch{Stage: &workflow.Stage{Name: "logic"}, Name: "logic", Level: 1}, func() { once.Do(func() { close(responded) }) })
			require.NoError(t, err)
			require.NotEmpty(t, ex.Attempts)
			last := ex.Attempts[len(ex.Attempts)-1]
			assert.True(t, last.OK, last.Reason)
		})
	}
}

func TestUnreadablePathInStageCommand(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "closed")
	require.NoError(t, os.Mkdir(dir, 0))
	a := &fakeAgent{act: func(run agentRun) *agent.Outcome {
		run.tel.Accept(&agent.Event{Turn: &agent.Turn{Blocks: []agent.Block{{
			Call: &agent.Call{Name: "Bash", Command: "ls -ld " + dir + "/pkg " + strings.Repeat("x", 5000)},
		}}}})
		return &agent.Outcome{OK: true}
	}}
	ex := execute(t, newRunner(t, router.Fallback, a, &fakeAgent{}), workflow.Launch{Stage: &workflow.Stage{Name: "logic"}})
	require.Len(t, ex.Attempts, 1)
	assert.True(t, ex.Attempts[0].OK)
}
