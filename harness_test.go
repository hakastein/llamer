package main_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hakastein/llamer/internal/domain"
	"github.com/hakastein/llamer/internal/materials"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const taskDiff = "diff --git a/src/A.php b/src/A.php\n--- a/src/A.php\n+++ b/src/A.php\n@@ -2,1 +2,2 @@\n-old\n+new\n+newer\n"

type called struct {
	status         int
	stdout, stderr string
}

func callHarness(t *testing.T, dir, brief string, args ...string) called {
	t.Helper()
	cmd := exec.Command(llamerBin, append([]string{"__harness"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "LLAMER_BRIEF="+brief, "HOME="+t.TempDir(), "GIT_CONFIG_NOSYSTEM=1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	c := called{stdout: stdout.String(), stderr: stderr.String()}
	if exit, ok := err.(*exec.ExitError); ok {
		c.status = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return c
}

type stageOpts struct {
	name, journalDir string
	threads          []obj
	visible          []string
	declared         []obj
}

type harnessStage struct {
	t               *testing.T
	dir, journalDir string
	brief           string
}

func stage(t *testing.T, commands []string, o stageOpts) *harnessStage {
	t.Helper()
	dir := t.TempDir()
	if o.name == "" {
		o.name = "logic"
	}
	if o.journalDir == "" {
		o.journalDir = filepath.Join(dir, "journal")
	}
	require.NoError(t, os.MkdirAll(o.journalDir, 0o755))
	writeFile(t, dir, "src/A.php", "one\nnew\nnewer\n")
	writeFile(t, dir, "task.diff", taskDiff)
	b := obj{
		"stage": o.name, "name": o.name, "journalDir": o.journalDir, "baseSha": strings.Repeat("a", 40),
		"diffPath": filepath.Join(dir, "task.diff"), "commands": commands, "threads": o.threads,
		"visible": o.visible, "declared": o.declared,
	}
	data, err := json.Marshal(b)
	require.NoError(t, err)
	writeFile(t, dir, "brief.json", string(data))
	return &harnessStage{t, dir, o.journalDir, filepath.Join(dir, "brief.json")}
}

func (s *harnessStage) call(args ...string) called {
	s.t.Helper()
	return callHarness(s.t, s.dir, s.brief, args...)
}

func (s *harnessStage) state() *domain.State {
	return domain.ReadRunState(s.journalDir)
}

func findingArgs(line string) []string {
	return []string{"finding", "--file", "src/A.php", "--line", line, "--line-end", line,
		"--text", "текст", "--severity", "major", "--severity-reason", "вес", "--related", "src/A.php:" + line}
}

var assessCommand = []obj{{
	"name": "assess", "description": "record the verdict on the request",
	"options": []obj{
		{"name": "risk", "type": "choice", "choices": []string{"low", "high"}, "hint": "how risky the change is"},
		{"name": "level", "type": "integer", "min": 1, "max": 5, "hint": "how deep the review goes"},
		{"name": "risk-reason", "type": "text", "hint": "what justifies the risk"},
	},
}}

func TestHarnessDeclaredCommand(t *testing.T) {
	t.Parallel()
	s := stage(t, []string{"assess", "batch"}, stageOpts{declared: assessCommand})

	help := s.call("--help").stdout
	for _, want := range []string{"assess", "record the verdict", "--risk", "how deep the review goes", "--risk-reason"} {
		assert.Contains(t, help, want)
	}

	valid := s.call("assess", "--risk", "high", "--level", "4", "--risk-reason", "меняет оплату")
	assert.Equal(t, 0, valid.status, valid.stderr)
	events, err := json.Marshal([]obj{
		{"type": "assess", "risk": "low", "level": 9, "riskReason": "вне шкалы"},
		{"type": "assess", "risk": "low", "level": 2, "riskReason": "только текст"},
	})
	require.NoError(t, err)
	batch := s.call("batch", "--json", string(events))
	assert.Equal(t, 0, batch.status, batch.stderr)

	recorded := s.state().Commands
	require.Len(t, recorded, 2)
	assert.Equal(t, "assess", recorded[0].Command)
	assert.Equal(t, "logic", recorded[0].Stage)
	assert.Equal(t, map[string]any{"risk": "high", "level": 4.0, "riskReason": "меняет оплату"}, recorded[0].Values)
	assert.Equal(t, map[string]any{"risk": "low", "level": 2.0, "riskReason": "только текст"}, recorded[1].Values)
}

func TestHarnessDeclaredCommandRefusesInput(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"unknown choice":  {"--risk", "medium", "--level", "4", "--risk-reason", "r"},
		"level above max": {"--risk", "high", "--level", "6", "--risk-reason", "r"},
		"level below min": {"--risk", "high", "--level", "0", "--risk-reason", "r"},
		"level is a word": {"--risk", "high", "--level", "deep", "--risk-reason", "r"},
		"empty text":      {"--risk", "high", "--level", "4", "--risk-reason", ""},
		"missing option":  {"--risk", "high", "--level", "4"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := stage(t, []string{"assess"}, stageOpts{declared: assessCommand})
			assert.Equal(t, 1, s.call(append([]string{"assess"}, args...)...).status)
			assert.Empty(t, s.state().Commands)
		})
	}
}

func TestHarnessFindingOnChangedLine(t *testing.T) {
	t.Parallel()
	s := stage(t, []string{"finding", "list", "stop"}, stageOpts{})

	assert.Equal(t, 0, s.call(findingArgs("3")...).status)
	assert.Equal(t, 1, s.call(findingArgs("1")...).status)
	withoutRelated := findingArgs("2")[:len(findingArgs("2"))-2]
	assert.Equal(t, 1, s.call(withoutRelated...).status)

	findings := s.state().Findings
	require.Len(t, findings, 1)
	assert.Equal(t, 3, findings[0].Line)
	assert.Equal(t, "logic", findings[0].Stage)
}

func TestHarnessAmendSuggestionChecked(t *testing.T) {
	t.Parallel()
	s := stage(t, []string{"finding", "amend", "stop"}, stageOpts{})
	require.Equal(t, 0, s.call(findingArgs("3")...).status)

	assert.Equal(t, 1, s.call("amend", "--id", "1", "--suggestion", "newer").status)
	assert.Nil(t, s.state().FindingByID(1).Suggestion)

	assert.Equal(t, 0, s.call("amend", "--id", "1", "--suggestion", "newest").status)
	require.NotNil(t, s.state().FindingByID(1).Suggestion)
	assert.Equal(t, "newest", *s.state().FindingByID(1).Suggestion)
}

func TestHarnessForeignCommandRefused(t *testing.T) {
	t.Parallel()
	s := stage(t, []string{"finding", "batch", "stop"}, stageOpts{})

	assert.Equal(t, 1, s.call("verdict", "--id", "1", "--refuted", "true", "--reason", "x").status)

	events, err := json.Marshal([]obj{
		{"type": "verdict", "id": 1, "refuted": true, "reason": "x"},
		{"type": "finding", "file": "src/A.php", "line": 2, "lineEnd": 2, "text": "t", "severity": "minor", "severityReason": "r", "related": "src/A.php:2"},
	})
	require.NoError(t, err)
	batch := s.call("batch", "--json", string(events))
	assert.Equal(t, 0, batch.status, batch.stderr)
	require.Len(t, s.state().Findings, 1)
	assert.False(t, s.state().Findings[0].Verdicted)
}

func TestHarnessUsageAndHelp(t *testing.T) {
	t.Parallel()
	s := stage(t, []string{"finding", "stop"}, stageOpts{})

	assert.Equal(t, 1, s.call("stop", "--why", "x").status)
	assert.Equal(t, 1, s.call("stop").status)
	assert.Empty(t, s.state().Stopped)

	help := s.call("--help")
	assert.Equal(t, 0, help.status)
	assert.Contains(t, help.stdout, "finding")
	assert.Contains(t, help.stdout, "stop")
	assert.NotContains(t, help.stdout, "verdict")

	cmdHelp := s.call("finding", "--help")
	assert.Equal(t, 0, cmdHelp.status)
	assert.NotEmpty(t, cmdHelp.stdout)
}

func TestHarnessBatchCoercesJSON(t *testing.T) {
	t.Parallel()
	s := stage(t, []string{"batch", "finding"}, stageOpts{})
	events, err := json.Marshal([]obj{{
		"type": "finding", "file": "src/A.php", "line": 2, "lineEnd": 3, "deleted": false,
		"text": "t", "severity": "minor", "severityReason": "r", "related": "src/A.php",
	}})
	require.NoError(t, err)

	done := s.call("batch", "--json", string(events))
	assert.Equal(t, 0, done.status, done.stderr)
	require.Len(t, s.state().Findings, 1)
	assert.False(t, s.state().Findings[0].Deleted)
}

func TestHarnessDupeAfterClockStepBack(t *testing.T) {
	t.Parallel()
	// Находки записаны, пока часы спешили на минуту: их `at` — в будущем.
	s := stage(t, []string{"dupe", "list"}, stageOpts{name: "dedupe", visible: []string{"logic"}})
	found, err := json.Marshal(obj{
		"type": "finding", "file": "src/A.php", "line": 2, "lineEnd": 2, "text": "t", "severity": "major",
		"at": time.Now().Add(time.Minute).UnixMilli(), "stage": "logic",
	})
	require.NoError(t, err)
	writeFile(t, s.journalDir, "logic.jsonl", string(found)+"\n"+string(found)+"\n")

	done := s.call("dupe", "--id", "2", "--of", "1", "--reason", "то же место")
	assert.Equal(t, 0, done.status, done.stderr)
	assert.Equal(t, 1, s.state().FindingByID(2).DuplicateOf)
}

func TestHarnessResolvedThreadKeepsFoldOrder(t *testing.T) {
	t.Parallel()
	// Файлы журнала читаются по имени: service.dedupe, service.threads, tests.
	tests := stage(t, []string{"finding", "list"}, stageOpts{name: "tests"})
	require.Equal(t, 0, tests.call(findingArgs("2")...).status)
	require.Equal(t, 0, tests.call(findingArgs("3")...).status)

	threads := stage(t, []string{"resolve"}, stageOpts{
		name: "service.threads", journalDir: tests.journalDir,
		threads: []obj{{"id": "t1", "at": "src/Order.php:4", "text": "замечание"}},
	})
	require.Equal(t, 0, threads.call("resolve", "--id", "t1", "--reason", "снято").status)

	dedupe := stage(t, []string{"dupe"}, stageOpts{
		name: "service.dedupe", journalDir: tests.journalDir, visible: []string{"tests"},
	})
	require.Equal(t, 0, dedupe.call("dupe", "--id", "2", "--of", "1", "--reason", "то же").status)

	st := tests.state()
	assert.Equal(t, 1, st.FindingByID(2).DuplicateOf)
	require.Len(t, st.Resolved, 1)
	assert.Equal(t, "t1", st.Resolved[0].ID)
	assert.Equal(t, "снято", st.Resolved[0].Reason)
	assert.Equal(t, "src/Order.php:4", st.Resolved[0].Place)
}

func TestHarnessVisibleRuns(t *testing.T) {
	t.Parallel()
	logic := stage(t, []string{"finding"}, stageOpts{})
	require.Equal(t, 0, logic.call(findingArgs("3")...).status)

	quality := stage(t, []string{"finding", "amend", "list"}, stageOpts{name: "quality", journalDir: logic.journalDir})
	assert.NotContains(t, quality.call("list").stdout, "src/A.php:3")
	assert.Equal(t, 1, quality.call("amend", "--id", "1", "--text", "чужая").status)

	require.Equal(t, 0, quality.call(findingArgs("3")...).status)
	assert.Equal(t, 0, quality.call("amend", "--id", "2", "--text", "своя").status)
	assert.Equal(t, "своя", logic.state().FindingByID(2).Text)

	skeptic := stage(t, []string{"list"}, stageOpts{name: "skeptic", journalDir: logic.journalDir, visible: []string{"logic"}})
	listed := skeptic.call("list").stdout
	assert.Contains(t, listed, "текст")
	assert.NotContains(t, listed, "своя")
}

type diffRepo struct {
	root, brief, base, head string
}

func numbers(from, to int) string {
	var b strings.Builder
	for n := from; n <= to; n++ {
		fmt.Fprintf(&b, "%d\n", n)
	}
	return b.String()
}

func makeDiffRepo(t *testing.T) diffRepo {
	t.Helper()
	root := t.TempDir()
	runGit(t, root, "init", "-q", "-b", "main")
	writeFile(t, root, "src/Kept.php", numbers(1, 30))
	writeFile(t, root, "src/Gone.php", numbers(1, 30))
	writeFile(t, root, "src/Old.php", numbers(1, 20))
	runGit(t, root, "add", "-A")
	runGit(t, root, "commit", "-qm", "base")
	base := runGit(t, root, "rev-parse", "HEAD")

	writeFile(t, root, "src/Kept.php", strings.Replace(numbers(1, 30), "\n15\n", "\nfifteen\n", 1))
	runGit(t, root, "rm", "-q", "src/Gone.php")
	runGit(t, root, "mv", "src/Old.php", "src/New.php")
	writeFile(t, root, "src/New.php", numbers(1, 21))
	writeFile(t, root, "src/Fresh.php", "a\nb\n")
	runGit(t, root, "add", "-A")
	runGit(t, root, "commit", "-qm", "head")
	head := runGit(t, root, "rev-parse", "HEAD")

	data, err := json.Marshal(obj{
		"stage": "logic", "journalDir": filepath.Join(root, ".git"), "baseSha": base,
		"revs": []string{base, head}, "diffPath": filepath.Join(root, ".git", "HEAD"), "commands": []string{"diff"},
	})
	require.NoError(t, err)
	writeFile(t, root, ".git/brief.json", string(data))
	return diffRepo{root, filepath.Join(root, ".git", "brief.json"), base, head}
}

func (d diffRepo) call(t *testing.T, args ...string) called {
	t.Helper()
	return callHarness(t, d.root, d.brief, args...)
}

func (d diffRepo) pack(t *testing.T) string {
	t.Helper()
	diff, err := materials.OverRange(t.Context(), d.base, []string{d.base, d.head}, d.root)
	require.NoError(t, err)
	fitted, err := materials.WidestFittingDiff(t.Context(), diff, materials.PackLimit)
	require.NoError(t, err)
	return strings.TrimRight(fitted.Text, "\n")
}

func section(pack, file string) string {
	for _, chunk := range regexp.MustCompile(`(?m)^diff --git `).Split(pack, -1) {
		if strings.HasSuffix(strings.SplitN(chunk, "\n", 2)[0], " b/"+file) {
			return strings.TrimRight("diff --git "+chunk, "\n")
		}
	}
	return ""
}

func TestReviewDiffMatchesPack(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	d := makeDiffRepo(t)
	pack := d.pack(t)

	kept := section(pack, "src/Kept.php")
	assert.Contains(t, kept, "\n    5  5\n")
	assert.Contains(t, kept, "\n      -15\n   15 +fifteen\n")
	assert.True(t, strings.HasSuffix(kept, "\n   25  25"))
	assert.NotContains(t, kept, "\n    4  4\n")

	gone := section(pack, "src/Gone.php")
	for n := 1; n <= 30; n++ {
		assert.Contains(t, gone, fmt.Sprintf("\n      -%d", n))
	}

	one := d.call(t, "diff", "src/Kept.php")
	assert.Equal(t, 0, one.status, one.stderr)
	assert.Equal(t, kept+"\n", one.stdout)

	several := d.call(t, "diff", "src/Gone.php", "src/Missing.php", "src/New.php")
	assert.Equal(t, 0, several.status, several.stderr)
	assert.Contains(t, several.stdout, gone)
	assert.Contains(t, several.stdout, "src/Missing.php")
	assert.Contains(t, several.stdout, section(pack, "src/New.php"))
}

func TestReviewDiffRename(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	d := makeDiffRepo(t)
	renamed := section(d.pack(t), "src/New.php")
	assert.Contains(t, renamed, "diff --git a/src/Old.php b/src/New.php")
	assert.Contains(t, renamed, "rename from src/Old.php\nrename to src/New.php")

	var changed []string
	for _, row := range strings.Split(renamed, "\n") {
		if regexp.MustCompile(`^ *\d* [+-]`).MatchString(row) {
			changed = append(changed, row)
		}
	}
	assert.Equal(t, []string{"   21 +21"}, changed)
	assert.Equal(t, renamed+"\n", d.call(t, "diff", "src/New.php").stdout)
}

func TestReviewDiffList(t *testing.T) {
	t.Parallel()
	d := makeDiffRepo(t)
	out := d.call(t, "diff")
	assert.Equal(t, 0, out.status, out.stderr)
	lines := strings.Split(strings.TrimSpace(out.stdout), "\n")
	require.Len(t, lines, 4)
	assert.Contains(t, lines[0], "src/Fresh.php")
	assert.Contains(t, lines[0], "+2 −0")
	assert.Contains(t, lines[1], "src/Gone.php")
	assert.Contains(t, lines[1], "+0 −30")
	assert.Contains(t, lines[2], "src/Kept.php")
	assert.Contains(t, lines[2], "+1 −1")
	assert.Contains(t, lines[3], "src/New.php")
	assert.Contains(t, lines[3], "src/Old.php")
	assert.Equal(t, 0, d.call(t, "diff", "--help").status)
	assert.Equal(t, 0, d.call(t, "--help").status)
}

func TestHarnessRefusesCallOverLimit(t *testing.T) {
	t.Parallel()
	s := stage(t, []string{"finding", "list", "stop"}, stageOpts{})
	args := findingArgs("3")
	args[slices.Index(args, "--text")+1] = strings.Repeat("я", 8000)

	refused := s.call(args...)
	assert.Equal(t, 1, refused.status)
	assert.Empty(t, s.state().Findings)
}
