package script_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hakastein/llamer/internal/domain"
	"github.com/hakastein/llamer/internal/harness"
	"github.com/hakastein/llamer/internal/materials"
	"github.com/hakastein/llamer/internal/script"
	"github.com/hakastein/llamer/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type executorFunc func(ctx context.Context, task workflow.Task, responding func()) (workflow.Execution, error)

func (f executorFunc) Execute(ctx context.Context, task workflow.Task, responding func()) (workflow.Execution, error) {
	return f(ctx, task, responding)
}

func load(t *testing.T, dir string) *script.Script {
	t.Helper()
	loaded, err := script.Load(t.Context(), dir)
	require.NoError(t, err)
	t.Cleanup(loaded.Close)
	return loaded
}

func TestLoad(t *testing.T) {
	t.Parallel()
	dir, err := filepath.Abs("testdata/declarations")
	require.NoError(t, err)

	assert.Equal(t, &workflow.Workflow{
		Commands: []*harness.DeclaredCommand{{Name: "assess", Description: "record the verdict", Options: []harness.DeclaredOption{
			{Name: "risk", Type: harness.OptionChoice, Choices: []string{"low", "high"}, Hint: "how risky"},
			{Name: "level", Type: harness.OptionInteger, Min: 1, Max: 5, Hint: "how deep"},
			{Name: "reason", Type: harness.OptionText, Hint: "why"},
		}}},
		Data: []*workflow.Datum{{Name: "issue", Description: "The issue"}},
		Stages: []*workflow.Stage{
			{Name: "assess", Commands: []string{"assess"}},
			{
				Name: "logic", Route: "pool", Level: 2, Timeout: 40 * time.Minute, Optional: true, ProjectInstructions: true,
				Instructions: []workflow.Instruction{
					{Text: "Отвечай по-русски."}, {File: filepath.Join(dir, "prompts/logic.md")}, {Skill: "reviewing"},
				},
				Skills: []string{"backend"}, Shell: []string{"rg"}, Commands: []string{"finding"}, Required: []string{"assess", "summary"},
			},
		},
	}, load(t, dir).Workflow)
}

func TestLoadInvalidDeclaration(t *testing.T) {
	t.Parallel()
	_, err := script.Load(t.Context(), "testdata/errors/invalid")
	var scriptErr *script.Error
	require.ErrorAs(t, err, &scriptErr)
	assert.Equal(t, 4, scriptErr.Line)
	var invalid *workflow.InvalidError
	require.ErrorAs(t, err, &invalid)
	assert.Equal(t, "stages[1].name", invalid.Field)
}

func TestLoadRefusedArgument(t *testing.T) {
	t.Parallel()
	for _, dir := range []string{"outside", "zero-level", "bad-timeout"} {
		t.Run(dir, func(t *testing.T) {
			t.Parallel()
			_, err := script.Load(t.Context(), filepath.Join("testdata/errors", dir))
			var scriptErr *script.Error
			require.ErrorAs(t, err, &scriptErr)
			assert.Equal(t, script.File, scriptErr.File)
			assert.Equal(t, 3, scriptErr.Line)
		})
	}
}

func TestRun(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tasks := make(chan workflow.Task, 3)
	executor := executorFunc(func(_ context.Context, task workflow.Task, _ func()) (workflow.Execution, error) {
		tasks <- task
		journal, meta := domain.OpenJournal(dir, task.Name), domain.Meta{Stage: task.Name}
		switch task.Name {
		case "logic":
			return workflow.Execution{}, errors.Join(
				journal.Append(&domain.FindingEvent{Meta: meta, Text: "первая"}),
				journal.Append(&domain.FindingEvent{Meta: meta, Text: "вторая"}),
				journal.Append(&domain.Resolve{Meta: meta, ID: "t1", Reason: "исправлено"}),
			)
		case "skeptic":
			return workflow.Execution{}, journal.Append(&domain.Verdict{Meta: meta, ID: 1, Reason: "проверено"})
		}
		return workflow.Execution{}, nil
	})
	loaded := load(t, "testdata/run")
	require.Len(t, loaded.Workflow.Stages, 3)
	loaded.Workflow.Level = 1
	require.NoError(t, loaded.Workflow.SetData("issue", "Сделать A."))
	review := workflow.NewReview(loaded.Workflow, executor, dir)
	m := &materials.Materials{
		Diff:    materials.NewDiff("", []string{"src/a.go"}, nil, "", nil),
		Threads: []materials.Thread{{ID: "t1", Ours: true}},
	}

	require.NoError(t, loaded.Run(review, m))
	close(tasks)
	var got []workflow.Task
	for task := range tasks {
		got = append(got, task)
	}
	state := review.State()
	require.Len(t, state.Findings, 2)
	logic, tests, skeptic := loaded.Workflow.Stages[0], loaded.Workflow.Stages[1], loaded.Workflow.Stages[2]
	issue := []*workflow.Datum{{Name: "issue", Description: "The issue", Text: "Сделать A."}}
	require.Equal(t, []workflow.Task{
		{Name: "logic", Launch: workflow.Launch{
			Stage: logic, Level: 3, Diffs: []*materials.Diff{m.Diff}, Threads: m.Threads, Data: issue,
			Instructions: []string{"Общее.", "Своё."},
		}},
		{Name: "tests", Launch: workflow.Launch{
			Stage: tests, Level: 1, Diffs: []*materials.Diff{m.Diff}, Data: issue, Instructions: []string{"Общее."},
		}},
		{Name: "skeptic", Launch: workflow.Launch{Stage: skeptic, Level: 1, Findings: state.Findings[1:]},
			Visible: []string{"logic", "tests"}},
	}, got)
	assert.Same(t, m.Diff, got[0].Diffs[0])

	outcome, err := review.Outcome()
	require.NoError(t, err)
	assert.Equal(t, &workflow.Outcome{
		Findings: state.Findings[:1],
		Comments: []workflow.Comment{{Text: "до"}, {Text: "после", AfterFindings: true}},
		Resolved: state.Resolved,
		Gaps:     []string{"миграции"},
	}, outcome)
}

func TestScriptReadsReview(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	executor := executorFunc(func(_ context.Context, task workflow.Task, _ func()) (workflow.Execution, error) {
		journal, meta := domain.OpenJournal(dir, task.Name), domain.Meta{Stage: task.Name}
		if task.Name == "skeptic" {
			return workflow.Execution{}, errors.Join(
				journal.Append(&domain.Verdict{Meta: meta, ID: 1, Refuted: true}),
				journal.Append(&domain.Dupe{Meta: meta, ID: 2, Of: 1}),
			)
		}
		return workflow.Execution{}, errors.Join(
			journal.Append(&domain.FindingEvent{Meta: meta, Severity: "major", Text: "первая"}),
			journal.Append(&domain.FindingEvent{Meta: meta, Severity: "minor", Text: "вторая"}),
			journal.Append(&domain.Command{Meta: meta, Command: "assess", Values: map[string]any{"reason": "первый"}}),
			journal.Append(&domain.Command{Meta: meta, Command: "assess", Values: map[string]any{"reason": "второй"}}),
			journal.Append(&domain.Resolve{Meta: meta, ID: "t1"}),
		)
	})
	text, err := os.ReadFile("testdata/reads/change.diff")
	require.NoError(t, err)
	diff, err := materials.FromText(string(text), "", nil)
	require.NoError(t, err)
	loaded := load(t, "testdata/reads")
	require.NoError(t, loaded.Workflow.SetData("issue", "Сделать A."))
	review := workflow.NewReview(loaded.Workflow, executor, dir)

	require.NoError(t, loaded.Run(review, &materials.Materials{Diff: diff, Threads: []materials.Thread{{ID: "t1", Ours: true}}}))
	outcome, err := review.Outcome()
	require.NoError(t, err)
	require.Len(t, outcome.Comments, 1)
	want, err := os.ReadFile("testdata/reads/comment.json")
	require.NoError(t, err)
	assert.JSONEq(t, string(want), outcome.Comments[0].Text)
}

func TestScriptErrorHasLine(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		line int
		err  error
	}{
		"late": {line: 4, err: script.ErrStarted},
		"copy": {line: 8, err: script.ErrForeign},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			executor := executorFunc(func(context.Context, workflow.Task, func()) (workflow.Execution, error) {
				return workflow.Execution{}, domain.OpenJournal(dir, "logic").Append(
					&domain.FindingEvent{Meta: domain.Meta{Stage: "logic"}, Text: "находка"})
			})
			loaded := load(t, filepath.Join("testdata/errors", name))

			err := loaded.Run(workflow.NewReview(loaded.Workflow, executor, dir), &materials.Materials{})
			var scriptErr *script.Error
			require.ErrorAs(t, err, &scriptErr)
			assert.Equal(t, tc.line, scriptErr.Line)
			assert.ErrorIs(t, err, tc.err)
		})
	}
}

func TestRunWithoutAwait(t *testing.T) {
	t.Parallel()
	executor := executorFunc(func(ctx context.Context, _ workflow.Task, _ func()) (workflow.Execution, error) {
		<-ctx.Done()
		return workflow.Execution{}, ctx.Err()
	})
	loaded := load(t, "testdata/errors/not-awaited")

	err := loaded.Run(workflow.NewReview(loaded.Workflow, executor, t.TempDir()), &materials.Materials{})
	var scriptErr *script.Error
	require.ErrorAs(t, err, &scriptErr)
	assert.Equal(t, 6, scriptErr.Line)
	assert.ErrorIs(t, err, script.ErrNotAwaited)
}

func TestReadingFailedStage(t *testing.T) {
	t.Parallel()
	failure := &workflow.StageError{Stage: "logic", Reason: "timeout"}
	executor := executorFunc(func(context.Context, workflow.Task, func()) (workflow.Execution, error) {
		return workflow.Execution{Failure: failure}, nil
	})
	loaded := load(t, "testdata/errors/failed-stage")

	err := loaded.Run(workflow.NewReview(loaded.Workflow, executor, t.TempDir()), &materials.Materials{})
	var scriptErr *script.Error
	require.ErrorAs(t, err, &scriptErr)
	assert.Equal(t, 7, scriptErr.Line)
	assert.ErrorIs(t, err, failure)
}

func TestSetupErrorStartsNoStage(t *testing.T) {
	t.Parallel()
	started := make(chan string, 2)
	executor := executorFunc(func(_ context.Context, task workflow.Task, _ func()) (workflow.Execution, error) {
		started <- task.Name
		return workflow.Execution{}, nil
	})
	loaded := load(t, "testdata/errors/setup")

	err := loaded.Run(workflow.NewReview(loaded.Workflow, executor, t.TempDir()), &materials.Materials{})
	var scriptErr *script.Error
	require.ErrorAs(t, err, &scriptErr)
	assert.Equal(t, 8, scriptErr.Line)
	assert.Empty(t, started)
}

func TestCaughtExecutorErrorEndsRun(t *testing.T) {
	t.Parallel()
	broken := errors.New("диск заполнен")
	executor := executorFunc(func(context.Context, workflow.Task, func()) (workflow.Execution, error) {
		return workflow.Execution{}, broken
	})
	loaded := load(t, "testdata/errors/caught")

	err := loaded.Run(workflow.NewReview(loaded.Workflow, executor, t.TempDir()), &materials.Materials{})
	require.ErrorIs(t, err, broken)
	var scriptErr *script.Error
	assert.NotErrorAs(t, err, &scriptErr)
}
