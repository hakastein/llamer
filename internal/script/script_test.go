package script_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/hakastein/llamer/internal/domain"
	"github.com/hakastein/llamer/internal/harness"
	"github.com/hakastein/llamer/internal/materials"
	"github.com/hakastein/llamer/internal/script"
	"github.com/hakastein/llamer/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func scriptDir(t *testing.T, name string) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("testdata", name))
	require.NoError(t, err)
	return dir
}

func load(t *testing.T, name string) *script.Script {
	t.Helper()
	s, err := script.Load(t.Context(), scriptDir(t, name))
	require.NoError(t, err)
	require.NotNil(t, s)
	t.Cleanup(s.Close)
	return s
}

func readFile(t *testing.T, path ...string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(append([]string{"testdata"}, path...)...))
	require.NoError(t, err)
	return string(data)
}

// executor: logic пишет в журнал две находки, две оценки и закрытый тред, tests срывается, skeptic выносит вердикты.
type executor struct {
	journalDir string

	mu       sync.Mutex
	launches map[string]workflow.Launch
}

func (e *executor) Execute(_ context.Context, l workflow.Launch, _ func()) (workflow.Execution, error) {
	e.mu.Lock()
	e.launches[l.Name] = l
	e.mu.Unlock()
	meta := domain.Meta{Stage: l.Name}
	events := map[string][]domain.Event{
		"logic": {
			&domain.FindingEvent{Meta: meta, File: "src/a.go", Line: 3, LineEnd: 3, Severity: "major", Text: "первая"},
			&domain.FindingEvent{Meta: meta, File: "src/a.go", Line: 3, LineEnd: 3, Severity: "major", Text: "вторая"},
			&domain.Command{Meta: meta, Command: "assess", Values: map[string]any{"reason": "первый"}},
			&domain.Command{Meta: meta, Command: "assess", Values: map[string]any{"reason": "второй"}},
			&domain.Resolve{Meta: meta, ID: "t1", Reason: "исправлено"},
		},
		"skeptic": {
			&domain.Verdict{Meta: meta, ID: 1, Refuted: true, Reason: "проверено"},
			&domain.Dupe{Meta: meta, ID: 2, Of: 1, Reason: "то же"},
		},
	}
	for _, event := range events[l.Name] {
		if err := domain.OpenJournal(e.journalDir, l.Name).Append(event); err != nil {
			return workflow.Execution{}, err
		}
	}
	if l.Name == "tests" {
		return workflow.Execution{Failure: &workflow.Failure{Reason: "timeout"}}, nil
	}
	return workflow.Execution{}, nil
}

func start(t *testing.T, w *workflow.Workflow) (*workflow.Review, *executor, *materials.Materials) {
	t.Helper()
	diff, err := materials.FromText(readFile(t, "review", "change.diff"), strings.Repeat("1", 40), nil)
	require.NoError(t, err)
	m := &materials.Materials{Diff: diff, Threads: []materials.Thread{{ID: "t1", Ours: true}}}
	e := &executor{journalDir: t.TempDir(), launches: map[string]workflow.Launch{}}
	return w.Start(workflow.Input{Materials: m, JournalDir: e.journalDir, Level: 1}, e), e, m
}

func TestDeclarations(t *testing.T) {
	t.Parallel()
	got := load(t, "declarations").Workflow

	want := workflow.New()
	verdict, err := want.AddCommand("assess", "record the verdict")
	require.NoError(t, err)
	_, err = want.AddStage("bare")
	require.NoError(t, err)
	logic, err := want.AddStage("logic")
	require.NoError(t, err)
	for _, err := range []error{
		verdict.AddOption(harness.DeclaredOption{Name: "risk", Type: "choice", Choices: []string{"low", "high"}, Hint: "how risky"}),
		verdict.AddOption(harness.DeclaredOption{Name: "level", Type: "integer", Min: 1, Max: 5, Hint: "how deep"}),
		verdict.AddOption(harness.DeclaredOption{Name: "reason", Type: "text", Hint: "why"}),
		want.AddData("issue", "The issue"),
		logic.AddInstruction(workflow.Instruction{Text: "Отвечай по-русски."}),
		logic.AddInstruction(workflow.Instruction{Text: readFile(t, "declarations", "prompts", "logic.md")}),
		logic.AddInstruction(workflow.Instruction{MissingFile: filepath.Join(scriptDir(t, "declarations"), "prompts", "absent.md")}),
		logic.AddInstruction(workflow.Instruction{Skill: "reviewing"}),
		logic.AddSkill("backend"), logic.AllowCommand("rg"), logic.AllowCommand("review finding"),
		logic.RequireCommand(verdict.Line()), logic.RequireCommand("review summary"),
		logic.UseProjectInstructions(), logic.SetDriver("pool"), logic.SetLevel(2), logic.SetTimeout("40m"), logic.SetOptional(),
	} {
		require.NoError(t, err)
	}
	assert.Equal(t, want.Stages, got.Stages)
	assert.Equal(t, want.Data, got.Data)
}

func TestReview(t *testing.T) {
	t.Parallel()
	s := load(t, "review")
	require.NoError(t, s.Workflow.SetData("issue", "Сделать A."))
	review, e, m := start(t, s.Workflow)
	require.NoError(t, s.Run(review))
	out, err := review.Finish(nil)
	require.NoError(t, err)

	issue := []*workflow.Datum{{Name: "issue", Description: "The issue", Text: "Сделать A."}}
	logic, tests, skeptic := e.launches["logic"], e.launches["tests"], e.launches["skeptic"]
	assert.Contains(t, logic.Place, "review.js:")
	assert.Equal(t, []int{3, 1, 1}, []int{logic.Level, tests.Level, skeptic.Level})
	assert.Equal(t, []string{"Общее.", "Своё."}, logic.Instructions)
	assert.Equal(t, []string{"Общее."}, tests.Instructions)
	assert.Equal(t, issue, logic.Data)
	assert.Equal(t, issue, tests.Data)
	assert.Equal(t, m.Threads, logic.Threads)
	assert.Empty(t, tests.Threads)
	for _, launch := range []workflow.Launch{logic, tests} {
		require.Len(t, launch.Diffs, 1)
		assert.Same(t, m.Diff, launch.Diffs[0])
	}
	require.Len(t, skeptic.Diffs, 2)
	assert.Equal(t, []string{"src/a_test.go", "src/b_test.go"}, skeptic.Diffs[0].Files)
	assert.Equal(t, []string{"src/a.go"}, skeptic.Diffs[1].Files)
	require.Len(t, skeptic.Findings, 1)
	assert.Equal(t, 2, skeptic.Findings[0].ID)

	require.Len(t, out.Comments, 2)
	assert.JSONEq(t, readFile(t, "review", "comment.json"), out.Comments[0].Text)
	assert.Equal(t, workflow.Comment{Text: "после", AfterFindings: true}, out.Comments[1])
	require.Len(t, out.Findings, 1)
	assert.Equal(t, 1, out.Findings[0].ID)
	require.Len(t, out.Resolved, 1)
	assert.Equal(t, "t1", out.Resolved[0].ID)
	assert.Contains(t, out.Gaps, "миграции")
}

func TestRefusals(t *testing.T) {
	t.Parallel()
	t.Run("declaration", func(t *testing.T) {
		t.Parallel()
		stage, err := workflow.New().AddStage("logic")
		require.NoError(t, err)
		refusal := stage.SetLevel(0)
		require.Error(t, refusal)

		_, err = script.Load(t.Context(), scriptDir(t, "refusals/declaration"))
		require.ErrorContains(t, err, "review.js:3")
		assert.ErrorContains(t, err, refusal.Error())
	})

	run := func(t *testing.T, name string) error {
		t.Parallel()
		s := load(t, name)
		review, _, _ := start(t, s.Workflow)
		return s.Run(review)
	}
	t.Run("copy", func(t *testing.T) {
		assert.ErrorContains(t, run(t, "refusals/copy"), "review.js:8")
	})
	t.Run("failed", func(t *testing.T) {
		err := run(t, "refusals/failed")
		require.ErrorContains(t, err, "review.js:7")
		var failed *workflow.StageFailedError
		require.ErrorAs(t, err, &failed)
		assert.Equal(t, "tests", failed.Stage)
		assert.Equal(t, "timeout", failed.Reason)
	})
}
