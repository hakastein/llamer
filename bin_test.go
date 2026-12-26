package main_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestArgumentErrors(t *testing.T) {
	t.Parallel()
	root := makeRepo(t, baseConfig())
	cases := [][]string{
		{"--base", "main", "--exclude", "main", "--head", "HEAD"},
		append(slices.Clone(worktreeArgs), "--since-last"),
		{"--head", "HEAD"},
		{"--mr", "g/p!1", "--head", "HEAD"},
		{"--exclude", "main"},
		{"--mr", "g/p!1", "--publish", "github"},
		{"--nope"},
	}
	for _, args := range cases {
		r := runLlamer(t, root, args, nil)
		assert.Equal(t, 1, r.status, "args: %v", args)
		assert.Empty(t, r.stdout, "args: %v", args)
		assert.NotEmpty(t, r.stderr, "args: %v", args)
	}

	help := runLlamer(t, root, []string{"-h"}, nil)
	assert.Equal(t, 0, help.status)
	assert.NotEmpty(t, help.stdout)
}

func TestVersion(t *testing.T) {
	t.Parallel()
	r := runLlamer(t, t.TempDir(), []string{"--version"}, nil)
	assert.Equal(t, 0, r.status, r.stderr)
	assert.Regexp(t, `^llamer version \S+\n$`, r.stdout)
	assert.Empty(t, r.stderr)
}

func TestDataArguments(t *testing.T) {
	t.Parallel()
	root := makeRepo(t, baseConfig())
	writeFile(t, root, "task.md", "Текст задачи.")
	for name, c := range map[string]struct {
		data   []string
		stderr string
	}{
		"undeclared name": {data: []string{"isue=task.md"}, stderr: "issue"},
		"repeated name":   {data: []string{"issue=task.md", "issue=task.md"}, stderr: "issue"},
		"missing file":    {data: []string{"issue=нет.md"}, stderr: "нет.md"},
		"no file":         {data: []string{"issue"}, stderr: "issue"},
	} {
		args := []string{"--base", "HEAD", "--head", "index"}
		for _, value := range c.data {
			args = append(args, "--data", value)
		}
		r := runLlamer(t, root, args, nil)
		assert.Equal(t, 1, r.status, name)
		assert.Empty(t, r.stdout, name)
		assert.Contains(t, r.stderr, c.stderr, name)
	}

	r := runLlamer(t, root, append(slices.Clone(worktreeArgs), "--data", "issue=task.md"), nil)
	path, _ := r.answer["artifacts"].(string)
	require.NotEmpty(t, path, r.stderr)
	assert.Contains(t, readFile(t, filepath.Join(path, "logic.prompt.md")), "Текст задачи.")
}

func TestMissingScript(t *testing.T) {
	t.Parallel()
	root := makeRepo(t, baseConfig())
	require.NoError(t, os.RemoveAll(filepath.Join(root, ".llamer")))

	r := runLlamer(t, root, worktreeArgs, nil)
	assert.Equal(t, 1, r.status)
	assert.Empty(t, r.stdout)
	assert.Contains(t, r.stderr, filepath.Join(root, ".llamer/workflows/review.js"))
	_, err := os.Stat(filepath.Join(root, ".llamer"))
	assert.ErrorIs(t, err, os.ErrNotExist, "до проверки окружения артефактов нет")
}

func TestPreflightOutput(t *testing.T) {
	t.Parallel()
	preflight := runLlamer(t, makeRepo(t, baseConfig()), append(slices.Clone(worktreeArgs), "--preflight"), nil)
	assert.Equal(t, 0, preflight.status, preflight.stderr)
	assert.Equal(t, "version: 4\nok: true\ngaps: []\nnotices: []\n", preflight.stdout)
}

func TestEmptyIndexNothingToReview(t *testing.T) {
	t.Parallel()
	root := makeRepo(t, baseConfig())

	r := runLlamer(t, root, []string{"--base", "HEAD", "--head", "index"}, nil)
	assert.Equal(t, 0, r.status, r.stderr)
	assert.Equal(t, true, r.answer["ok"])
	assert.Empty(t, r.list("findings"))
	assert.Empty(t, r.list("stages"))
}

func TestNothingToReviewAndScopeFailure(t *testing.T) {
	t.Parallel()
	empty := makeRepo(t, baseConfig())
	runGit(t, empty, "checkout", "-q", "-f", "main")
	runGit(t, empty, "clean", "-qfd", "--", "src")
	runGit(t, empty, "checkout", "-q", "-b", "feature/empty")

	nothing := runLlamer(t, empty, worktreeArgs, nil)
	assert.Equal(t, 0, nothing.status, nothing.stderr)
	assert.Equal(t, resultKeys, yamlTopKeys(t, nothing.stdout))
	assert.Empty(t, nothing.list("findings"))
	assert.Empty(t, nothing.list("stages"))
	assert.Empty(t, nothing.answer["limits"])
	assert.Equal(t, 0, nothing.answer["cost"].(obj)["usd"])

	lonely := makeRepo(t, baseConfig())
	runGit(t, lonely, "checkout", "-q", "--orphan", "lonely")
	runGit(t, lonely, "commit", "-q", "--allow-empty", "-m", "сирота")
	runGit(t, lonely, "checkout", "-q", "feature/dev-7-orders")
	broken := runLlamer(t, lonely, append(slices.Clone(worktreeArgs), "--exclude", "lonely"), nil)
	assert.Equal(t, 1, broken.status)
	assert.Equal(t, false, broken.answer["ok"])
	assert.Equal(t, "scope", broken.answer["failure"].(obj)["reason"])
}

func TestMergeRequestPreflightGaps(t *testing.T) {
	t.Parallel()
	root := makeRepo(t, baseConfig())
	srv := startGitlab(t, "group/demo", "7", obj{}, nil, nil, nil)
	mr := srv.URL + "/group/demo/-/merge_requests/7"

	noTok := runLlamer(t, root, []string{"--mr", mr, "--preflight"}, map[string]string{"GITLAB_TOKEN": ""})
	assert.Equal(t, 1, noTok.status)
	assert.Equal(t, []string{"gitlab-token"}, gapIDs(noTok))
	assert.Empty(t, srv.all())

	noURL := runLlamer(t, root, []string{"--mr", "group/demo!7", "--preflight"}, nil)
	assert.Equal(t, 1, noURL.status)
	assert.Equal(t, []string{"gitlab-url"}, gapIDs(noURL))

	badRef := runLlamer(t, root, []string{"--mr", "что-то", "--preflight"}, nil)
	assert.Equal(t, 1, badRef.status)
	assert.Equal(t, []string{"mr-ref"}, gapIDs(badRef))
}

func TestDryRunNothingOwn(t *testing.T) {
	t.Parallel()
	root := makeRepo(t, baseConfig())
	runGit(t, root, "add", "-A")
	runGit(t, root, "commit", "-q", "-m", "finish")
	base := runGit(t, root, "merge-base", "main", "HEAD")
	head := runGit(t, root, "rev-parse", "HEAD")
	// Голова MR совпадает с целевой веткой: своих изменений нет, этапы не поднимаются.
	runGit(t, root, "update-ref", "refs/remotes/origin/main", head)

	srv := startGitlab(t, "group/demo", "7",
		obj{"title": "Заказы", "source_branch": "feature/dev-7-orders", "target_branch": "main",
			"diff_refs": obj{"base_sha": base, "head_sha": head, "start_sha": base}},
		[]obj{},
		[]obj{{"head_commit_sha": head, "base_commit_sha": base, "start_commit_sha": base}},
		nil)
	mr := srv.URL + "/group/demo/-/merge_requests/7"

	r := runLlamer(t, root, []string{"--mr", mr, "--publish", "gitlab", "--dry-run"}, nil)
	assert.Equal(t, 0, r.status, r.stderr)
	assert.Equal(t, true, r.answer["ok"])
	assert.Empty(t, r.list("findings"))
	assert.Empty(t, srv.writes())
}

// Отмена запуска завершает внешнюю команду подготовки вместе с её потомками:
// потомок, держащий трубы команды, не задерживает выход, worktree головы снят с учёта.
func TestSigtermDuringExternalCommand(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"driver", "git"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			llamerPid, childPid := filepath.Join(tmp, "llamer.pid"), filepath.Join(tmp, "child.pid")
			record := func(value, path string) string {
				return "echo " + value + " > " + path + ".part && mv " + path + ".part " + path + "\n"
			}
			driver := "#!/bin/sh\n" + record("$PPID", llamerPid) + "sleep 30 &\n" + record("$!", childPid) + "wait\n"
			if name == "git" {
				driver = "#!/bin/sh\n[ \"$1\" = --version ] && " + record("$PPID", llamerPid) + "exit 0\nexit 0\n"
			}
			writeFile(t, tmp, "claude", driver)
			require.NoError(t, os.Chmod(filepath.Join(tmp, "claude"), 0o755))

			root := makeRepo(t, withKeys(baseConfig(), "drivers", obj{"claude": obj{"type": "claude", "bin": filepath.Join(tmp, "claude")}}))
			args := append(slices.Clone(worktreeArgs), "--preflight")
			if name == "git" {
				writeFile(t, root, ".gitattributes", "src/Order.php filter=hang\n")
				runGit(t, root, "add", "-A")
				runGit(t, root, "commit", "-qm", "filter")
				args = []string{"--base", "main", "--head", runGit(t, root, "rev-parse", "HEAD")}
				runGit(t, root, "checkout", "-q", "-f", "main")
				writeFile(t, tmp, "filter", "#!/bin/sh\n"+record("$$", childPid)+"exec sleep 30\n")
				require.NoError(t, os.Chmod(filepath.Join(tmp, "filter"), 0o755))
				runGit(t, root, "config", "filter.hang.smudge", filepath.Join(tmp, "filter"))
			}

			done := make(chan *runResult)
			go func() { done <- runLlamer(t, root, args, nil) }()
			for range 500 {
				if _, err := os.Stat(childPid); err == nil {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			var pid, child int
			_, err := fmt.Sscan(readFile(t, llamerPid)+readFile(t, childPid), &pid, &child)
			require.NoError(t, err)
			t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })

			signalled := time.Now()
			require.NoError(t, syscall.Kill(pid, syscall.SIGTERM))
			r := <-done

			assert.Equal(t, 143, r.status, r.stderr)
			assert.Empty(t, r.stdout)
			assert.Less(t, time.Since(signalled), 10*time.Second)
			for wait := 0; wait < 50 && !processDead(child); wait++ {
				time.Sleep(20 * time.Millisecond)
			}
			assert.True(t, processDead(child), "потомок команды остановлен")
			assert.Len(t, strings.Split(runGit(t, root, "worktree", "list", "--porcelain"), "\n\n"), 1)
		})
	}
}

func processDead(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return true
	}
	// В контейнере или песочнице без init убитый потомок может оставаться зомби до конца процесса.
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	_, after, ok := strings.Cut(string(data), ") ")
	return ok && strings.HasPrefix(after, "Z")
}
