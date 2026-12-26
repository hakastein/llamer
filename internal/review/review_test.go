package review_test

import (
	"bytes"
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

	"github.com/hakastein/llamer/internal/review"
	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/drivers"
	_ "github.com/hakastein/smith/drivers/antigravity"
	_ "github.com/hakastein/smith/drivers/claude"
	_ "github.com/hakastein/smith/drivers/codex"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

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

type recordedDriver struct {
	mu       sync.Mutex
	settings drivers.Settings
	cwds     []string
	reason   string
}

func (d *recordedDriver) Run(_ context.Context, args drivers.Args, tel *agent.Telemetry) (*agent.Outcome, error) {
	d.mu.Lock()
	d.cwds = append(d.cwds, args.Cwd)
	d.mu.Unlock()

	tel.Accept(&agent.Event{Start: true})
	if d.reason != "" {
		return &agent.Outcome{Reason: d.reason, Model: args.Model}, nil
	}
	return &agent.Outcome{OK: true, Model: args.Model, Effort: args.Effort}, nil
}

func (d *recordedDriver) Limits(context.Context, string) (*agent.Limits, error) {
	return nil, nil
}

func fakeFactories() (map[string]drivers.Factory, map[string]*recordedDriver) {
	rec := map[string]*recordedDriver{}
	factories := map[string]drivers.Factory{}
	for _, name := range []string{"claude", "codex", "antigravity"} {
		d := &recordedDriver{}
		rec[name] = d
		factories[name] = drivers.Factory{
			Gaps: func(context.Context, drivers.Settings, map[string]string) []drivers.Gap { return nil },
			New: func(s drivers.Settings, _ drivers.Setup) (drivers.Driver, error) {
				d.mu.Lock()
				d.settings = s
				d.mu.Unlock()
				return d, nil
			},
		}
	}
	return factories, rec
}

const logicScript = `const { Stage } = require("llamer");
const logic = new Stage("logic").addInstruction("Review the change.");
exports.review = async (review) => {
  await review.run(logic, (launch) => launch.addDiff(review.diff));
  review.publish(review.findings());
};
`

// makeFeatureRepo — ветка feature от main с чужой правкой на main, незакоммиченной правкой и неотслеживаемым файлом.
func makeFeatureRepo(t *testing.T, cfgJSON string) string {
	t.Helper()
	root := t.TempDir()
	runGit(t, root, "init", "-q", "-b", "main")
	writeFile(t, root, "src/Order.php", "<?php\n\nfunction total() {\n    return 1;\n}\n")
	writeFile(t, root, ".llamer.json", cfgJSON)
	writeFile(t, root, ".llamer/workflows/review.js", logicScript)
	runGit(t, root, "add", "-A")
	runGit(t, root, "commit", "-q", "-m", "base")

	runGit(t, root, "checkout", "-q", "-b", "feature")
	writeFile(t, root, "src/Order.php", "<?php\n\nfunction total() {\n    return 2;\n}\n")
	runGit(t, root, "add", "src/Order.php")
	runGit(t, root, "commit", "-q", "-m", "feature commit")

	runGit(t, root, "checkout", "-q", "main")
	writeFile(t, root, "src/Foreign.php", "<?php\nreturn 99;\n")
	runGit(t, root, "add", "src/Foreign.php")
	runGit(t, root, "commit", "-q", "-m", "foreign on main")

	runGit(t, root, "checkout", "-q", "feature")
	writeFile(t, root, "src/Order.php", "<?php\n\nfunction total() {\n    return 3;\n}\n")
	writeFile(t, root, "src/Fresh.php", "<?php\nreturn 1;\n")
	return root
}

func artifactsPathOf(t *testing.T, yamlOut string) string {
	t.Helper()
	var doc struct {
		Artifacts string `yaml:"artifacts"`
	}
	require.NoError(t, yaml.Unmarshal([]byte(yamlOut), &doc))
	require.NotEmpty(t, doc.Artifacts)
	return doc.Artifacts
}

const minimalClaude = `{"version": 4, "level": 1, "driver": "claude-1", "drivers": {"claude-1": {"type": "claude"}}}`

func TestWorktreeSnapshotAndExcludesForeign(t *testing.T) {
	isolateGit(t)
	root := makeFeatureRepo(t, minimalClaude)
	writeFile(t, root, ".llamer/workflows/fresh.js", "")
	writeFile(t, root, ".llamer/skills/fresh/SKILL.md", "---\nname: fresh\n---\n")
	before := runGit(t, root, "status", "--porcelain")
	t.Chdir(root)

	factories, _ := fakeFactories()
	var stdout bytes.Buffer
	ok, err := review.Main(context.Background(), &review.Options{
		Input: "revisions", Head: "worktree", Exclude: []string{"main"},
	}, factories, &stdout)
	require.NoError(t, err)
	assert.True(t, ok)

	diffBytes, err := os.ReadFile(filepath.Join(artifactsPathOf(t, stdout.String()), "task.diff"))
	require.NoError(t, err)
	diff := string(diffBytes)
	assert.Contains(t, diff, "return 3;")
	assert.Contains(t, diff, "b/src/Fresh.php")
	assert.NotContains(t, diff, "Foreign.php")
	assert.Contains(t, diff, "b/.llamer/workflows/fresh.js")
	assert.Contains(t, diff, "b/.llamer/skills/fresh/SKILL.md")
	assert.NotContains(t, diff, ".llamer/.gitignore")
	assert.Equal(t, before, runGit(t, root, "status", "--porcelain"))
}

func TestWorktreeSnapshotSeesRacyEdit(t *testing.T) {
	isolateGit(t)
	root := makeFeatureRepo(t, minimalClaude)
	file := filepath.Join(root, "src/Order.php")
	past := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	runGit(t, root, "config", "core.trustctime", "false")
	require.NoError(t, os.Chtimes(file, past, past))
	runGit(t, root, "add", "src/Order.php")
	writeFile(t, root, "src/Order.php", "<?php\n\nfunction total() {\n    return 5;\n}\n")
	for _, p := range []string{file, filepath.Join(root, ".git/index")} {
		require.NoError(t, os.Chtimes(p, past, past))
	}
	t.Chdir(root)

	factories, _ := fakeFactories()
	var stdout bytes.Buffer
	ok, err := review.Main(context.Background(), &review.Options{
		Input: "revisions", Head: "worktree", Exclude: []string{"main"},
	}, factories, &stdout)
	require.NoError(t, err)
	assert.True(t, ok)

	diffBytes, err := os.ReadFile(filepath.Join(artifactsPathOf(t, stdout.String()), "task.diff"))
	require.NoError(t, err)
	assert.Contains(t, string(diffBytes), "return 5;")
}

func TestIndexHeadSnapshot(t *testing.T) {
	isolateGit(t)
	root := makeFeatureRepo(t, minimalClaude)
	runGit(t, root, "add", "src/Fresh.php")
	indexBefore, err := os.ReadFile(filepath.Join(root, ".git/index"))
	require.NoError(t, err)
	statusBefore := runGit(t, root, "status", "--porcelain")
	t.Chdir(root)

	factories, _ := fakeFactories()
	var stdout bytes.Buffer
	ok, err := review.Main(context.Background(), &review.Options{
		Input: "revisions", Base: "HEAD", Head: "index",
	}, factories, &stdout)
	require.NoError(t, err)
	assert.True(t, ok)

	diffBytes, err := os.ReadFile(filepath.Join(artifactsPathOf(t, stdout.String()), "task.diff"))
	require.NoError(t, err)
	diff := string(diffBytes)
	assert.Contains(t, diff, "b/src/Fresh.php")
	assert.NotContains(t, diff, "return 3;")

	indexAfter, err := os.ReadFile(filepath.Join(root, ".git/index"))
	require.NoError(t, err)
	assert.Equal(t, indexBefore, indexAfter)
	assert.Equal(t, statusBefore, runGit(t, root, "status", "--porcelain"))
}

func TestRevisionsHeadInSeparateTree(t *testing.T) {
	isolateGit(t)
	root := makeFeatureRepo(t, minimalClaude)
	runGit(t, root, "add", "-A")
	runGit(t, root, "commit", "-q", "-m", "finish")
	head := runGit(t, root, "rev-parse", "HEAD")
	base := runGit(t, root, "merge-base", "main", "HEAD")
	runGit(t, root, "checkout", "-q", "main")
	t.Chdir(root)

	realRoot, err := filepath.EvalSymlinks(root)
	require.NoError(t, err)

	factories, rec := fakeFactories()
	var stdout bytes.Buffer
	ok, err := review.Main(context.Background(), &review.Options{
		Input: "revisions", Base: base, Head: head,
	}, factories, &stdout)
	require.NoError(t, err)
	assert.True(t, ok)

	require.NotEmpty(t, rec["claude"].cwds)
	for _, cwd := range rec["claude"].cwds {
		assert.NotEqual(t, realRoot, cwd, "этап должен ходить во временном worktree")
	}
	assert.Len(t, strings.Split(runGit(t, root, "worktree", "list"), "\n"), 1, "временный worktree убран")
	assert.Equal(t, "main", runGit(t, root, "rev-parse", "--abbrev-ref", "HEAD"))
}

func TestPricesLoadedOnlyForNonClaudeDrivers(t *testing.T) {
	isolateGit(t)
	litellm, err := filepath.Abs("testdata/litellm.json")
	require.NoError(t, err)

	// Codex под произвольным именем профиля с локальным файлом цен → справочник доходит в Settings.Prices.
	t.Run("codex loads local prices", func(t *testing.T) {
		cfg, err := json.Marshal(map[string]any{
			"version": 4,
			"level":   1,
			"driver":  "codex-1",
			"drivers": map[string]any{"codex-1": map[string]any{"type": "codex"}},
			"prices":  litellm,
		})
		require.NoError(t, err)
		root := makeFeatureRepo(t, string(cfg))
		t.Chdir(root)

		factories, rec := fakeFactories()
		var stdout bytes.Buffer
		ok, err := review.Main(context.Background(), &review.Options{
			Input: "revisions", Head: "worktree", Exclude: []string{"main"},
		}, factories, &stdout)
		require.NoError(t, err)
		assert.True(t, ok)
		assert.NotEmpty(t, rec["codex"].settings.Prices)
	})

	// Маршрут только из профилей типа claude с любыми именами → справочник цен не грузится.
	t.Run("claude profiles skip prices", func(t *testing.T) {
		cfg, err := json.Marshal(map[string]any{
			"version": 4,
			"level":   1,
			"driver":  "pool",
			"drivers": map[string]any{
				"claude-1": map[string]any{"type": "claude"},
				"claude-2": map[string]any{"type": "claude"},
				"pool":     map[string]any{"type": "fallback", "candidates": []string{"claude-1", "claude-2"}},
			},
			"prices": litellm,
		})
		require.NoError(t, err)
		root := makeFeatureRepo(t, string(cfg))
		t.Chdir(root)

		factories, rec := fakeFactories()
		var stdout bytes.Buffer
		ok, err := review.Main(context.Background(), &review.Options{
			Input: "revisions", Head: "worktree", Exclude: []string{"main"},
		}, factories, &stdout)
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Nil(t, rec["claude"].settings.Prices)
	})

	// Сбой загрузки цен не роняет запуск: каталог nil, Main завершается успешно.
	t.Run("missing prices file keeps run going", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "no-such-prices.json")
		cfg, err := json.Marshal(map[string]any{
			"version": 4,
			"level":   1,
			"driver":  "codex-1",
			"drivers": map[string]any{"codex-1": map[string]any{"type": "codex"}},
			"prices":  missing,
		})
		require.NoError(t, err)
		root := makeFeatureRepo(t, string(cfg))
		t.Chdir(root)

		factories, rec := fakeFactories()
		var stdout bytes.Buffer
		ok, err := review.Main(context.Background(), &review.Options{
			Input: "revisions", Head: "worktree", Exclude: []string{"main"},
		}, factories, &stdout)
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Nil(t, rec["codex"].settings.Prices)
	})
}

func runScript(t *testing.T, root, script, failure string, preflight bool) (bool, string) {
	t.Helper()
	writeFile(t, root, ".llamer/workflows/review.js", script)
	t.Chdir(root)
	factories, rec := fakeFactories()
	rec["claude"].reason = failure
	var stdout bytes.Buffer
	ok, err := review.Main(t.Context(), &review.Options{
		Input: "revisions", Head: "worktree", Exclude: []string{"main"}, Preflight: preflight,
	}, factories, &stdout)
	require.NoError(t, err)
	return ok, stdout.String()
}

func TestPreflightChecksStagesNotLaunched(t *testing.T) {
	isolateGit(t)
	const (
		profiles = `"drivers": {"main": {"type": "claude"}, "ci": {"type": "claude", "env": {"CLAUDE_CONFIG_DIR": "${NO_SUCH_DIR}"}}, "pool": {"type": "balance", "candidates": ["ci", "main"]}}}`
		ready    = `{"version": 4, "level": 1, "driver": "main", ` + profiles
		noLevel  = `{"version": 4, "driver": "main", ` + profiles
		notReady = `{"version": 4, "level": 1, "driver": "ci", ` + profiles
	)
	for name, c := range map[string]struct {
		cfg, extra string // extra — вызовы на этапе extra, который скрипт не запускает
		gap        string
		notice     string
	}{
		"ready":                          {cfg: ready},
		"missing skill for agent":        {cfg: ready, extra: `.addSkill("absent")`, gap: "absent"},
		"missing skill in prompt":        {cfg: ready, extra: `.addInstruction(skill("absent"))`, gap: "absent"},
		"skill of the project":           {cfg: ready, extra: `.addSkill("own")`},
		"missing prompt file":            {cfg: ready, extra: `.addInstruction(file("absent.md"))`, gap: "absent.md"},
		"unknown route":                  {cfg: ready, extra: `.setDriver("absent")`, gap: "absent"},
		"profile is not ready":           {cfg: ready, extra: `.setDriver("ci")`, gap: "NO_SUCH_DIR"},
		"one profile of route is ready":  {cfg: ready, extra: `.setDriver("pool")`},
		"unused default is not ready":    {cfg: notReady, extra: `.setDriver("main")`},
		"level is outside the ladder":    {cfg: ready, extra: `.setLevel(99)`, gap: "extra"},
		"no level":                       {cfg: noLevel, gap: "extra"},
		"optional, profile is not ready": {cfg: ready, extra: `.setOptional().setDriver("ci")`, notice: "NO_SUCH_DIR"},
		"optional, missing skill":        {cfg: ready, extra: `.setOptional().addSkill("absent")`, gap: "absent"},
	} {
		t.Run(name, func(t *testing.T) {
			root := makeFeatureRepo(t, c.cfg)
			writeFile(t, root, ".llamer/skills/own/SKILL.md", "---\nname: own\n---\n")
			ok, out := runScript(t, root, `const { Stage, file, skill } = require("llamer");
const logic = new Stage("logic").addInstruction("Review.").setDriver("main").setLevel(1);
const extra = new Stage("extra").addInstruction("Review.")`+c.extra+`;
exports.review = async (review) => { await review.run(logic); review.publish([]); };
`, "", true)
			var doc struct {
				OK      bool          `yaml:"ok"`
				Gaps    []drivers.Gap `yaml:"gaps"`
				Notices []any         `yaml:"notices"`
			}
			require.NoError(t, yaml.Unmarshal([]byte(out), &doc))
			assert.Equal(t, c.gap == "", ok)
			assert.Equal(t, c.gap == "", doc.OK)
			if c.gap == "" {
				assert.Empty(t, doc.Gaps)
			} else if assert.Len(t, doc.Gaps, 1) {
				assert.Contains(t, doc.Gaps[0].Message, c.gap)
			}
			if c.notice == "" {
				assert.Empty(t, doc.Notices)
			} else if assert.Len(t, doc.Notices, 1) {
				assert.Contains(t, fmt.Sprint(doc.Notices[0]), c.notice)
			}
		})
	}
}

func TestIncompleteReview(t *testing.T) {
	isolateGit(t)
	for name, c := range map[string]struct {
		stage, script string
		reason        string
		ok            bool
		gaps, notices int
	}{
		"required stage fails": {reason: "died", gaps: 1},
		"optional stage fails": {stage: `.setOptional()`, reason: "died", ok: true, notices: 1},
		"script adds a gap":    {script: `review.addGap("не проверено");`, ok: true, gaps: 1},
	} {
		t.Run(name, func(t *testing.T) {
			ok, out := runScript(t, makeFeatureRepo(t, minimalClaude), `const { Stage } = require("llamer");
const logic = new Stage("logic").addInstruction("Review.")`+c.stage+`;
exports.review = async (review) => { await review.run(logic); `+c.script+` review.publish([]); };
`, c.reason, false)
			assert.Equal(t, c.ok, ok)
			var doc struct {
				OK      bool     `yaml:"ok"`
				Gaps    []string `yaml:"gaps"`
				Notices []string `yaml:"notices"`
			}
			require.NoError(t, yaml.Unmarshal([]byte(out), &doc))
			assert.True(t, doc.OK)
			assert.Len(t, doc.Gaps, c.gaps)
			assert.Len(t, doc.Notices, c.notices)
		})
	}
}

func TestFailedReview(t *testing.T) {
	isolateGit(t)
	for name, c := range map[string]struct{ script, stageReason, want string }{
		"script throws":        {script: `throw new Error("boom");`, want: "script"},
		"nothing is published": {script: `await review.run(logic);`, want: "script"},
		"data of failed stage": {script: `(await review.run(logic)).last("review summary"); review.publish([]);`, stageReason: "auth", want: "auth"},
	} {
		t.Run(name, func(t *testing.T) {
			ok, out := runScript(t, makeFeatureRepo(t, minimalClaude), `const { Stage } = require("llamer");
const logic = new Stage("logic").addInstruction("Review.").allow("review summary");
exports.review = async (review) => { `+c.script+` };
`, c.stageReason, false)
			assert.False(t, ok)
			var doc struct {
				OK      bool `yaml:"ok"`
				Failure struct {
					Reason string `yaml:"reason"`
					Detail string `yaml:"detail"`
				} `yaml:"failure"`
			}
			require.NoError(t, yaml.Unmarshal([]byte(out), &doc))
			assert.False(t, doc.OK)
			assert.Equal(t, c.want, doc.Failure.Reason)
			assert.Contains(t, doc.Failure.Detail, "review.js")
		})
	}
}
