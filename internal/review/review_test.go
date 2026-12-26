package review_test

import (
	"bytes"
	"context"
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

// makeFeatureRepo — ветка feature от main с чужой правкой на main, незакоммиченной правкой и неотслеживаемым файлом.
func makeFeatureRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	runGit(t, root, "init", "-q", "-b", "main")
	writeFile(t, root, "src/Order.php", "<?php\n\nfunction total() {\n    return 1;\n}\n")
	require.NoError(t, os.CopyFS(root, os.DirFS("testdata/project")))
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

func runReview(t *testing.T, o *review.Options, factories map[string]drivers.Factory) (bool, string) {
	t.Helper()
	var stdout bytes.Buffer
	ok, err := review.Main(t.Context(), o, factories, &stdout)
	require.NoError(t, err)
	return ok, stdout.String()
}

func TestWorktreeSnapshotAndExcludesForeign(t *testing.T) {
	isolateGit(t)
	root := makeFeatureRepo(t)
	writeFile(t, root, ".llamer/workflows/fresh.js", "")
	writeFile(t, root, ".llamer/skills/fresh/SKILL.md", "---\nname: fresh\n---\n")
	before := runGit(t, root, "status", "--porcelain")
	t.Chdir(root)

	factories, _ := fakeFactories()
	ok, out := runReview(t, &review.Options{
		Input: "revisions", Head: "worktree", Exclude: []string{"main"},
	}, factories)
	assert.True(t, ok)

	diffBytes, err := os.ReadFile(filepath.Join(artifactsPathOf(t, out), "task.diff"))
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
	root := makeFeatureRepo(t)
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
	ok, out := runReview(t, &review.Options{
		Input: "revisions", Head: "worktree", Exclude: []string{"main"},
	}, factories)
	assert.True(t, ok)

	diffBytes, err := os.ReadFile(filepath.Join(artifactsPathOf(t, out), "task.diff"))
	require.NoError(t, err)
	assert.Contains(t, string(diffBytes), "return 5;")
}

func TestIndexHeadSnapshot(t *testing.T) {
	isolateGit(t)
	root := makeFeatureRepo(t)
	runGit(t, root, "add", "src/Fresh.php")
	indexBefore, err := os.ReadFile(filepath.Join(root, ".git/index"))
	require.NoError(t, err)
	statusBefore := runGit(t, root, "status", "--porcelain")
	t.Chdir(root)

	factories, _ := fakeFactories()
	ok, out := runReview(t, &review.Options{
		Input: "revisions", Base: "HEAD", Head: "index",
	}, factories)
	assert.True(t, ok)

	diffBytes, err := os.ReadFile(filepath.Join(artifactsPathOf(t, out), "task.diff"))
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
	root := makeFeatureRepo(t)
	runGit(t, root, "add", "-A")
	runGit(t, root, "commit", "-q", "-m", "finish")
	head := runGit(t, root, "rev-parse", "HEAD")
	base := runGit(t, root, "merge-base", "main", "HEAD")
	runGit(t, root, "checkout", "-q", "main")
	t.Chdir(root)

	realRoot, err := filepath.EvalSymlinks(root)
	require.NoError(t, err)

	factories, rec := fakeFactories()
	ok, _ := runReview(t, &review.Options{
		Input: "revisions", Base: base, Head: head,
	}, factories)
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
	dir, err := filepath.Abs("testdata/prices")
	require.NoError(t, err)
	for name, c := range map[string]struct {
		driver string
		loaded bool
	}{
		"codex.json":   {driver: "codex", loaded: true},
		"claude.json":  {driver: "claude"},
		"missing.json": {driver: "codex"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(makeFeatureRepo(t))
			factories, rec := fakeFactories()
			ok, _ := runReview(t, &review.Options{Input: "revisions", Head: "worktree", Exclude: []string{"main"},
				Config: filepath.Join(dir, name)}, factories)
			assert.True(t, ok)
			assert.NotEmpty(t, rec[c.driver].cwds)
			assert.Equal(t, c.loaded, len(rec[c.driver].settings.Prices) > 0)
		})
	}
}

func TestIncompleteReview(t *testing.T) {
	isolateGit(t)
	t.Chdir(makeFeatureRepo(t))
	factories, rec := fakeFactories()
	rec["claude"].reason = "died"
	ok, out := runReview(t, &review.Options{Input: "revisions", Head: "worktree", Exclude: []string{"main"}}, factories)
	assert.False(t, ok)
	var doc struct {
		OK   bool     `yaml:"ok"`
		Gaps []string `yaml:"gaps"`
	}
	require.NoError(t, yaml.Unmarshal([]byte(out), &doc))
	assert.True(t, doc.OK)
	assert.Len(t, doc.Gaps, 1)
}

func TestFailedReview(t *testing.T) {
	isolateGit(t)
	failing, err := os.ReadFile("testdata/failing.js")
	require.NoError(t, err)
	root := makeFeatureRepo(t)
	writeFile(t, root, ".llamer/workflows/review.js", string(failing))
	t.Chdir(root)
	factories, _ := fakeFactories()
	ok, out := runReview(t, &review.Options{Input: "revisions", Head: "worktree", Exclude: []string{"main"}}, factories)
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
	assert.Equal(t, "script", doc.Failure.Reason)
	assert.Contains(t, doc.Failure.Detail, "review.js")
}
