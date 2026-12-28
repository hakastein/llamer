package materials_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hakastein/llamer/internal/gitlab"
	"github.com/hakastein/llamer/internal/materials"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	gl "gitlab.com/gitlab-org/api/client-go"
)

var sharedBranches = []string{"release", "main"}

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

func commit(t *testing.T, dir string, files map[string]string, message string) string {
	t.Helper()
	for p, content := range files {
		writeFile(t, dir, p, content)
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", message)
	return runGit(t, dir, "rev-parse", "HEAD")
}

func upstream(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "-q", "-b", "main")
	runGit(t, dir, "config", "uploadpack.allowFilter", "true")
	commit(t, dir, map[string]string{"shared.php": "один\nдва\nтри\n", "core.php": "ядро\n"}, "начало")
	runGit(t, dir, "branch", "release")
	runGit(t, dir, "branch", "develop")
	runGit(t, dir, "checkout", "-q", "release")
	commit(t, dir, map[string]string{"release-only.php": "релиз\n"}, "в релизе")
	runGit(t, dir, "checkout", "-q", "develop")
	commit(t, dir, map[string]string{"develop-only.php": "разработка\n"}, "в develop")
	runGit(t, dir, "checkout", "-q", "main")
	commit(t, dir, map[string]string{"main-only.php": "main\n"}, "в main")
	return dir
}

func branchFrom(t *testing.T, dir, name, from string) {
	t.Helper()
	runGit(t, dir, "checkout", "-q", "-b", name, from)
}

func mergeBranch(t *testing.T, dir, branch string) {
	t.Helper()
	runGit(t, dir, "merge", "-q", "--no-ff", "--no-edit", branch)
}

func mergeConflicted(t *testing.T, dir, branch string) {
	t.Helper()
	cmd := exec.Command("git", "merge", "-q", "--no-ff", "--no-edit", branch)
	cmd.Dir = dir
	_ = cmd.Run()
}

func cloneRepo(t *testing.T, dir, head string, shallow bool) string {
	t.Helper()
	path := t.TempDir()
	args := []string{"clone", "-q", dir, path}
	if shallow {
		args = []string{"clone", "-q", "--depth", "1", "--no-single-branch", "file://" + dir, path}
	}
	runGit(t, dir, args...)
	runGit(t, path, "checkout", "-q", "--detach", head)
	return path
}

type fakeRequest struct {
	kind         string
	head         string
	base         string
	excludes     []string
	explicitBase string
	discussions  []*gl.Discussion
	requestDiff  func(ctx context.Context, cwd string) (*materials.Diff, error)
}

func (r *fakeRequest) Kind() string         { return r.kind }
func (r *fakeRequest) HeadSha() string      { return r.head }
func (r *fakeRequest) BaseSha() string      { return r.base }
func (r *fakeRequest) Excludes() []string   { return r.excludes }
func (r *fakeRequest) ExplicitBase() string { return r.explicitBase }
func (r *fakeRequest) Discussions() ([]*gl.Discussion, error) {
	return r.discussions, nil
}
func (r *fakeRequest) RequestDiff(ctx context.Context, cwd string) (*materials.Diff, error) {
	if r.requestDiff != nil {
		return r.requestDiff(ctx, cwd)
	}
	return materials.OverRange(ctx, r.base, []string{r.base, r.head}, cwd)
}

func statusDiscussions(marks ...string) []*gl.Discussion {
	out := make([]*gl.Discussion, 0, len(marks))
	for _, mark := range marks {
		out = append(out, &gl.Discussion{
			ID:             "status-" + mark,
			IndividualNote: true,
			Notes: []*gl.Note{{
				Body: gitlab.StatusMarker + "\nСтатус.\n\n<sub>ревизия</sub><!-- llamer-rev:" + mark + " -->",
			}},
		})
	}
	return out
}

func excludeRefs(target string) []string {
	out := []string{"origin/" + target}
	for _, b := range sharedBranches {
		out = append(out, "origin/"+b)
	}
	return out
}

func planOverBranches(t *testing.T, dir, head, target string, shallow bool) (*materials.Scope, string) {
	t.Helper()
	ws := cloneRepo(t, dir, head, shallow)
	base := runGit(t, dir, "merge-base", target, head)
	req := &fakeRequest{
		kind:     "revisions",
		head:     head,
		base:     base,
		excludes: excludeRefs(target),
		requestDiff: func(ctx context.Context, cwd string) (*materials.Diff, error) {
			return materials.OverRange(ctx, base, []string{base, head}, cwd)
		},
	}
	scope, err := materials.PlanReviewScope(context.Background(), req, ws, false)
	require.NoError(t, err)
	return scope, ws
}

func planSinceLast(t *testing.T, dir, head string, marks ...string) *materials.Scope {
	t.Helper()
	ws := cloneRepo(t, dir, head, false)
	base := runGit(t, dir, "merge-base", "develop", head)
	req := &fakeRequest{
		kind:        "gitlab",
		head:        head,
		base:        base,
		excludes:    excludeRefs("develop"),
		discussions: statusDiscussions(marks...),
	}
	scope, err := materials.PlanReviewScope(context.Background(), req, ws, true)
	require.NoError(t, err)
	return scope
}

func baseRevs(bases []materials.Base) []string {
	out := make([]string, len(bases))
	for i, b := range bases {
		out[i] = b.Rev
	}
	return out
}

func TestScopeReleaseIntoRelease(t *testing.T) {
	isolateGit(t)
	dir := upstream(t)
	branchFrom(t, dir, "PROJ-10", "release")
	head := commit(t, dir, map[string]string{"task.php": "задача\n"}, "задача")

	scope, _ := planOverBranches(t, dir, head, "release", false)

	assert.Equal(t, []string{"task.php"}, scope.Diff.Files)
	assert.Empty(t, scope.Task.Excluded)
	assert.Empty(t, scope.Task.Conflicted)
	assert.Equal(t, "task", scope.Task.Kind)
	assert.Equal(t, []string{"origin/release", "origin/main"}, baseRevs(scope.Task.Bases))
}

func TestScopeReleaseIntoDevelop(t *testing.T) {
	isolateGit(t)
	dir := upstream(t)
	branchFrom(t, dir, "PROJ-10", "release")
	head := commit(t, dir, map[string]string{"task.php": "задача\n"}, "задача")

	scope, _ := planOverBranches(t, dir, head, "develop", false)

	assert.Equal(t, []string{"task.php"}, scope.Diff.Files)
	assert.Equal(t, []string{"release-only.php"}, scope.Task.Excluded)
}

func TestScopeMergedReleaseKeepsConflictResolution(t *testing.T) {
	isolateGit(t)
	dir := upstream(t)
	branchFrom(t, dir, "PROJ-10", "release")
	commit(t, dir, map[string]string{"task.php": "задача\n", "shared.php": "один\nдва задачи\nтри\n"}, "задача")
	runGit(t, dir, "checkout", "-q", "release")
	commit(t, dir, map[string]string{"release-two.php": "релиз 2\n", "shared.php": "один\nдва релиза\nтри\n"}, "ещё в релизе")
	runGit(t, dir, "checkout", "-q", "PROJ-10")
	mergeConflicted(t, dir, "release")
	head := commit(t, dir, map[string]string{"shared.php": "один\nдва задачи и релиза\nтри\n"}, "Merge release into PROJ-10")

	scope, _ := planOverBranches(t, dir, head, "develop", false)

	assert.ElementsMatch(t, []string{"shared.php", "task.php"}, scope.Diff.Files)
	assert.ElementsMatch(t, []string{"release-only.php", "release-two.php"}, scope.Task.Excluded)
	added := scope.Diff.Added.Get("shared.php")
	require.NotNil(t, added)
	var addedTexts []string
	for _, n := range added.Order {
		addedTexts = append(addedTexts, added.ByNum[n].Text)
	}
	assert.Equal(t, []string{"два задачи и релиза"}, addedTexts)
}

func TestScopeCrossMergedSubtaskExcluded(t *testing.T) {
	isolateGit(t)
	dir := upstream(t)
	branchFrom(t, dir, "PROJ-1", "release")
	branchFrom(t, dir, "PROJ-2", "release")
	commit(t, dir, map[string]string{"sub.php": "подзадача\n"}, "подзадача")
	runGit(t, dir, "checkout", "-q", "PROJ-1")
	mergeBranch(t, dir, "PROJ-2")
	branchFrom(t, dir, "PROJ-3", "PROJ-1")
	commit(t, dir, map[string]string{"task.php": "задача\n"}, "задача")
	runGit(t, dir, "checkout", "-q", "release")
	commit(t, dir, map[string]string{"release-two.php": "релиз 2\n"}, "ещё в релизе")
	runGit(t, dir, "checkout", "-q", "PROJ-3")
	mergeBranch(t, dir, "release")
	head := runGit(t, dir, "rev-parse", "HEAD")
	runGit(t, dir, "checkout", "-q", "PROJ-1")
	mergeBranch(t, dir, "release")

	scope, _ := planOverBranches(t, dir, head, "PROJ-1", false)

	assert.Equal(t, []string{"task.php"}, scope.Diff.Files)
}

func TestScopeDevelopMergedIntoReleaseBranchStays(t *testing.T) {
	isolateGit(t)
	dir := upstream(t)
	branchFrom(t, dir, "PROJ-10", "release")
	commit(t, dir, map[string]string{"task.php": "задача\n"}, "задача")
	mergeBranch(t, dir, "develop")
	head := runGit(t, dir, "rev-parse", "HEAD")

	scope, _ := planOverBranches(t, dir, head, "release", false)

	assert.ElementsMatch(t, []string{"develop-only.php", "task.php"}, scope.Diff.Files)
}

func TestScopeConflictBetweenSharedBranches(t *testing.T) {
	isolateGit(t)
	dir := upstream(t)
	runGit(t, dir, "checkout", "-q", "main")
	commit(t, dir, map[string]string{"shared.php": "один\nдва из main\nтри\n"}, "в main")
	runGit(t, dir, "checkout", "-q", "release")
	commit(t, dir, map[string]string{"shared.php": "один\nдва релиза\nтри\n"}, "в релизе")
	branchFrom(t, dir, "PROJ-10", "release")
	commit(t, dir, map[string]string{"task.php": "задача\n"}, "задача")
	mergeConflicted(t, dir, "main")
	head := commit(t, dir, map[string]string{"shared.php": "один\nдва из main и релиза\nтри\n"}, "Merge main into PROJ-10")

	scope, _ := planOverBranches(t, dir, head, "release", false)

	assert.Equal(t, "mixed", scope.Task.Kind)
	assert.Equal(t, []string{"shared.php"}, scope.Task.Conflicted)
	assert.ElementsMatch(t, []string{"shared.php", "task.php"}, scope.Diff.Files)
	assert.Equal(t, []string{"main-only.php"}, scope.Task.Excluded)
	removed := scope.Diff.Removed.Get("shared.php")
	require.NotNil(t, removed)
	var removedTexts []string
	for _, n := range removed.Order {
		removedTexts = append(removedTexts, removed.ByNum[n].Text)
	}
	assert.Equal(t, []string{"два релиза"}, removedTexts)
}

func TestScopeNothingOwn(t *testing.T) {
	isolateGit(t)
	dir := upstream(t)
	head := runGit(t, dir, "rev-parse", "release")

	scope, _ := planOverBranches(t, dir, head, "develop", false)

	assert.True(t, scope.NothingOwn)
	assert.Empty(t, scope.Diff.Files)
	assert.Equal(t, []string{"release-only.php"}, scope.Task.Excluded)
}

func TestScopeShallowCloneWithoutHistory(t *testing.T) {
	isolateGit(t)
	dir := upstream(t)
	branchFrom(t, dir, "PROJ-10", "release")
	head := commit(t, dir, map[string]string{"task.php": "задача\n"}, "задача")
	ws := cloneRepo(t, dir, head, true)
	base := runGit(t, dir, "merge-base", "develop", head)

	req := &fakeRequest{
		kind:     "gitlab",
		head:     head,
		base:     base,
		excludes: excludeRefs("develop"),
		requestDiff: func(context.Context, string) (*materials.Diff, error) {
			return materials.FromText("", base, []string{"task.php"})
		},
	}

	_, err := materials.PlanReviewScope(context.Background(), req, ws, false)
	var scopeErr *materials.TaskChangesError
	require.ErrorAs(t, err, &scopeErr)
}

func TestSinceLastMergedSharedAfterMarkExcluded(t *testing.T) {
	isolateGit(t)
	dir := upstream(t)
	branchFrom(t, dir, "PROJ-10", "release")
	mark := commit(t, dir, map[string]string{"task.php": "задача\n"}, "задача")
	runGit(t, dir, "checkout", "-q", "release")
	commit(t, dir, map[string]string{"release-late.php": "поздний релиз\n"}, "релиз ушёл вперёд")
	runGit(t, dir, "checkout", "-q", "PROJ-10")
	mergeBranch(t, dir, "release")
	head := commit(t, dir, map[string]string{"task-2.php": "правка после запуска\n"}, "после запуска")

	scope := planSinceLast(t, dir, head, mark)

	assert.Equal(t, []string{"task-2.php"}, scope.Diff.Files)
	assert.Equal(t, mark, scope.Task.Since)
	assert.Equal(t, []string{"origin/develop", "origin/release", "origin/main", "прошлое ревью"}, baseRevs(scope.Task.Bases))
}

func TestSinceLastLaterOfTwoMarks(t *testing.T) {
	isolateGit(t)
	dir := upstream(t)
	branchFrom(t, dir, "PROJ-10", "release")
	early := commit(t, dir, map[string]string{"task.php": "задача\n"}, "первый запуск")
	late := commit(t, dir, map[string]string{"task-2.php": "правка\n"}, "второй запуск")
	head := commit(t, dir, map[string]string{"task-3.php": "после запусков\n"}, "после запусков")

	for _, marks := range [][]string{{late, early}, {early, late}} {
		scope := planSinceLast(t, dir, head, marks...)
		assert.Equal(t, late, scope.Task.Since)
		assert.Equal(t, late, scope.Task.BaseSha)
		assert.Equal(t, []string{"task-3.php"}, scope.Diff.Files)
	}
}

func TestSinceLastMarkAtRequestBase(t *testing.T) {
	isolateGit(t)
	dir := upstream(t)
	branchFrom(t, dir, "PROJ-10", "release")
	head := commit(t, dir, map[string]string{"task.php": "задача\n"}, "задача")
	base := runGit(t, dir, "merge-base", "develop", head)

	scope := planSinceLast(t, dir, head, base)

	assert.Empty(t, scope.Task.Since)
	assert.Equal(t, []string{"task.php"}, scope.Diff.Files)
	assert.Equal(t, []string{"origin/develop", "origin/release", "origin/main"}, baseRevs(scope.Task.Bases))
}

func TestSinceLastMarkStates(t *testing.T) {
	isolateGit(t)
	dir := t.TempDir()
	runGit(t, dir, "init", "-q", "-b", "main")
	base := commit(t, dir, map[string]string{"base.php": "base\n"}, "base")
	branchFrom(t, dir, "feat", "main")
	mid := commit(t, dir, map[string]string{"a.php": "a\n"}, "a")
	head := commit(t, dir, map[string]string{"b.php": "b\n"}, "b")
	// Коммит в main вне истории ветки feat.
	runGit(t, dir, "checkout", "-q", "main")
	outside := commit(t, dir, map[string]string{"other.php": "o\n"}, "other")
	runGit(t, dir, "checkout", "-q", "feat")

	runCase := func(discussions []*gl.Discussion) *materials.Scope {
		req := &fakeRequest{
			kind:        "gitlab",
			head:        head,
			base:        base,
			excludes:    []string{base},
			discussions: discussions,
		}
		scope, err := materials.PlanReviewScope(context.Background(), req, dir, true)
		require.NoError(t, err)
		return scope
	}

	// Метка в истории.
	s := runCase(statusDiscussions(mid))
	assert.Equal(t, mid, s.Task.Since)
	assert.Equal(t, mid, s.Task.BaseSha)
	assert.Equal(t, []string{"b.php"}, s.Diff.Files)

	// Метка вне истории головы — разбирается весь реквест.
	s = runCase(statusDiscussions(outside))
	assert.Empty(t, s.Task.Since)
	assert.Equal(t, base, s.Task.BaseSha)
	assert.ElementsMatch(t, []string{"a.php", "b.php"}, s.Diff.Files)

	// Метка в обычном треде, а не в заметке-статусе — игнорируется.
	s = runCase([]*gl.Discussion{{
		ID:    "thread-1",
		Notes: []*gl.Note{{Body: "Замечание <!-- llamer-rev:" + mid + " -->"}},
	}})
	assert.Empty(t, s.Task.Since)
	assert.Equal(t, base, s.Task.BaseSha)

	// Метка на самой голове — новых изменений нет.
	s = runCase(statusDiscussions(head))
	assert.True(t, s.NothingOwn)
	assert.Equal(t, head, s.Task.Since)
	assert.Equal(t, head, s.Task.BaseSha)
}

func TestCommentsBySyntax(t *testing.T) {
	isolateGit(t)
	dir := t.TempDir()
	runGit(t, dir, "init", "-q", "-b", "main")
	base := commit(t, dir, map[string]string{"init.txt": "init\n"}, "init")
	head := commit(t, dir, map[string]string{
		"scripts/ci/Readme.md": "# scripts/ci\n<!-- note -->\n",
		"scripts/ci/run.sh":    "# run\nmake\n",
		"src/A.php":            "#[Route]\n# note\n// note\nreturn 1;\n",
		"db/m.sql":             "-- note\nSELECT 1;\n",
	}, "add files")

	diff, err := materials.OverRange(context.Background(), base, []string{base, head}, dir)
	require.NoError(t, err)

	got := diff.AddedCommentLines()
	files := make([]string, len(got))
	byFile := make(map[string][]int, len(got))
	for i, c := range got {
		files[i] = c.File
		byFile[c.File] = c.Numbers
	}
	slices.Sort(files)
	assert.Equal(t, []string{"db/m.sql", "scripts/ci/run.sh", "src/A.php"}, files)
	assert.Equal(t, []int{2, 3}, byFile["src/A.php"])

	ctxText := materials.CommentsContext(diff, dir)
	assert.Contains(t, ctxText, "src/A.php\nL2+\t# note\nL3+\t// note\n")
	assert.NotContains(t, ctxText, "L1+\t#[Route]")
}

func TestHunkEndingWithBlankContext(t *testing.T) {
	isolateGit(t)
	dir := t.TempDir()
	runGit(t, dir, "init", "-q", "-b", "main")
	base := commit(t, dir, map[string]string{"zz.txt": "x\n\n"}, "base")
	head := commit(t, dir, map[string]string{"zz.txt": "y\n\n"}, "edit")

	diff, err := materials.OverRange(t.Context(), base, []string{base, head}, dir)
	require.NoError(t, err)
	text, err := diff.Text(t.Context(), 3)
	require.NoError(t, err)
	parsed, err := materials.FromText(text, base, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"zz.txt"}, parsed.Files)
	assert.True(t, parsed.HasLine("zz.txt", 1, false))
}

func branchDiff(t *testing.T) *materials.Diff {
	t.Helper()
	isolateGit(t)
	dir := t.TempDir()
	runGit(t, dir, "init", "-q", "-b", "main")
	base := commit(t, dir, map[string]string{"src/kept.go": "package a\n", "src/gone.go": "b\n", "src/old_test.go": "line1\nline2\nline3\n"}, "base")
	runGit(t, dir, "rm", "-q", "src/gone.go")
	runGit(t, dir, "mv", "src/old_test.go", "src/new_test.go")
	head := commit(t, dir, map[string]string{"src/kept.go": "package b\n", "src/fresh.go": "// заметка\nvar A = 1\n", "src/new_test.go": "line1\nline2\nline3\nline4\n"}, "head")
	diff, err := materials.OverRange(t.Context(), base, []string{base, head}, dir)
	require.NoError(t, err)
	return diff
}

func TestStatus(t *testing.T) {
	diff := branchDiff(t)
	for file, want := range map[string]materials.Status{
		"src/fresh.go":    materials.StatusAdded,
		"src/kept.go":     materials.StatusModified,
		"src/gone.go":     materials.StatusDeleted,
		"src/new_test.go": materials.StatusRenamed,
	} {
		t.Run(string(want), func(t *testing.T) {
			assert.Equal(t, want, diff.Status(file))
		})
	}
}

func TestOnly(t *testing.T) {
	only, err := branchDiff(t).Only("**/*_test.go")
	require.NoError(t, err)
	assert.Equal(t, []string{"src/new_test.go"}, only.Files)
	assert.Equal(t, 1, only.ChangedLineCount())
	assert.Equal(t, "src/old_test.go", only.OldPathOf("src/new_test.go"))
	text, err := only.Text(t.Context(), 3)
	require.NoError(t, err)
	assert.Contains(t, text, "+line4")
	assert.NotContains(t, text, "package b")
}

func TestOnlyEveryFileIsNewDiff(t *testing.T) {
	diff := branchDiff(t)
	only, err := diff.Only("**")
	require.NoError(t, err)
	assert.Equal(t, diff.Files, only.Files)
	assert.NotSame(t, diff, only)
}

func TestMatchesAny(t *testing.T) {
	diff := branchDiff(t)
	tests, err := diff.MatchesAny("**/*_test.go")
	require.NoError(t, err)
	assert.True(t, tests)
	docs, err := diff.MatchesAny("docs/**")
	require.NoError(t, err)
	assert.False(t, docs)
}

func TestOnlyBadMask(t *testing.T) {
	diff := branchDiff(t)
	_, err := diff.Only("src/[")
	require.Error(t, err)
	_, err = diff.Only("src/**")
	assert.NoError(t, err)
}

func TestMatchesAnyBadMask(t *testing.T) {
	diff := branchDiff(t)
	_, err := diff.MatchesAny("src/[")
	require.Error(t, err)
	_, err = diff.MatchesAny("src/**")
	assert.NoError(t, err)
}

func TestComments(t *testing.T) {
	comments := branchDiff(t).Comments()
	assert.Equal(t, []string{"src/fresh.go"}, comments.Files)
	text, err := comments.Text(t.Context(), 0)
	require.NoError(t, err)
	assert.Contains(t, text, "заметка")
	assert.Contains(t, text, "var A = 1")
	assert.NotContains(t, text, "package b")
}

func TestRepeatedShare(t *testing.T) {
	t.Parallel()
	diff, err := materials.FromText("diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,1 +1,1 @@\n-one(1)\n+two(1)\n@@ -5,1 +5,1 @@\n-one(2)\n+two(2)\n@@ -9,0 +10,2 @@\n+x\n+y\n@@ -20,0 +23,2 @@\n+z\n+w\n", "", nil)
	require.NoError(t, err)
	share, err := diff.RepeatedShare(t.Context())
	require.NoError(t, err)
	assert.InDelta(t, 0.5, share, 0)
}

func TestMatchesAnyMask(t *testing.T) {
	t.Parallel()
	files := []string{"src/Fresh.php"}
	cases := []struct {
		name  string
		masks []string
		want  bool
	}{
		{"deep", []string{"src/**"}, true},
		{"php", []string{"**/*.php"}, true},
		{"vue", []string{"**/*.vue"}, false},
		{"fresh", []string{"**/*Fresh.php"}, true},
		{"repo", []string{"**/*Repository.php"}, false},
		{"all", []string{"**"}, true},
		{"none", nil, true},
		{"negated", []string{"src/**", "!src/*.php"}, false},
		{"only-neg", []string{"!docs/**"}, true},
		{"star", []string{"src/*.php"}, true},
		{"star-deep", []string{"*.php"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, materials.MatchesAnyMask(c.masks, files))
		})
	}
}
