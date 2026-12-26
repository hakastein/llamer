package workflow_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/hakastein/llamer/internal/domain"
	"github.com/hakastein/llamer/internal/materials"
	"github.com/hakastein/llamer/internal/workflow"
	"github.com/hakastein/smith/cost"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type executorFunc func(ctx context.Context, task workflow.Task, responding func()) (workflow.Execution, error)

func (f executorFunc) Execute(ctx context.Context, task workflow.Task, responding func()) (workflow.Execution, error) {
	return f(ctx, task, responding)
}

func TestRunStartsRestWhenFirstResponds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		started := make(chan string, 2)
		respond, finish := make(chan struct{}), make(chan struct{})
		executor := executorFunc(func(_ context.Context, task workflow.Task, responding func()) (workflow.Execution, error) {
			started <- task.Name
			if task.Name == "logic" {
				<-respond
				responding()
				<-finish
			}
			return workflow.Execution{}, nil
		})
		logic, tests := &workflow.Stage{Name: "logic"}, &workflow.Stage{Name: "tests"}
		review := workflow.NewReview(&workflow.Workflow{Stages: []*workflow.Stage{logic, tests}}, executor, t.TempDir())

		done := make(chan error, 1)
		go func() {
			_, err := review.Run(t.Context(), workflow.Launch{Stage: logic}, workflow.Launch{Stage: tests})
			done <- err
		}()

		synctest.Wait()
		assert.Len(t, started, 1)
		close(respond)
		synctest.Wait()
		assert.Len(t, started, 2)
		close(finish)
		require.NoError(t, <-done)
	})
}

func TestRunStartsRestWhenFirstEndsWithoutResponse(t *testing.T) {
	t.Parallel()
	started := make(chan string, 2)
	executor := executorFunc(func(_ context.Context, task workflow.Task, _ func()) (workflow.Execution, error) {
		started <- task.Name
		return workflow.Execution{}, nil
	})
	logic, tests := &workflow.Stage{Name: "logic"}, &workflow.Stage{Name: "tests"}
	review := workflow.NewReview(&workflow.Workflow{Stages: []*workflow.Stage{logic, tests}}, executor, t.TempDir())

	_, err := review.Run(t.Context(), workflow.Launch{Stage: logic}, workflow.Launch{Stage: tests})
	require.NoError(t, err)
	assert.Len(t, started, 2)
}

func TestTaskSeesFinishedRunsOnly(t *testing.T) {
	t.Parallel()
	visible := make(chan []string, 3)
	executor := executorFunc(func(_ context.Context, task workflow.Task, _ func()) (workflow.Execution, error) {
		visible <- task.Visible
		return workflow.Execution{}, nil
	})
	logic, tests, skeptic := &workflow.Stage{Name: "logic"}, &workflow.Stage{Name: "tests"}, &workflow.Stage{Name: "skeptic"}
	review := workflow.NewReview(&workflow.Workflow{Stages: []*workflow.Stage{logic, tests, skeptic}}, executor, t.TempDir())

	_, err := review.Run(t.Context(), workflow.Launch{Stage: logic}, workflow.Launch{Stage: tests})
	require.NoError(t, err)
	_, err = review.Run(t.Context(), workflow.Launch{Stage: skeptic})
	require.NoError(t, err)
	require.Len(t, visible, 3)
	assert.Empty(t, <-visible)
	assert.Empty(t, <-visible)
	assert.ElementsMatch(t, []string{"logic", "tests"}, <-visible)
}

func TestOverlappingRunsDoNotSeeEachOther(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		visible := make(chan []string, 2)
		finish := make(chan struct{})
		executor := executorFunc(func(_ context.Context, task workflow.Task, _ func()) (workflow.Execution, error) {
			visible <- task.Visible
			<-finish
			return workflow.Execution{}, nil
		})
		logic, tests := &workflow.Stage{Name: "logic"}, &workflow.Stage{Name: "tests"}
		review := workflow.NewReview(&workflow.Workflow{Stages: []*workflow.Stage{logic, tests}}, executor, t.TempDir())

		done := make(chan error, 2)
		for _, stage := range []*workflow.Stage{logic, tests} {
			go func() {
				_, err := review.Run(t.Context(), workflow.Launch{Stage: stage})
				done <- err
			}()
		}
		synctest.Wait()
		assert.Len(t, visible, 2)
		close(finish)
		require.NoError(t, <-done)
		require.NoError(t, <-done)
		close(visible)
		for names := range visible {
			assert.Empty(t, names)
		}
	})
}

func TestRepeatedRunHasOwnName(t *testing.T) {
	t.Parallel()
	names := make(chan string, 2)
	executor := executorFunc(func(_ context.Context, task workflow.Task, _ func()) (workflow.Execution, error) {
		names <- task.Name
		return workflow.Execution{}, nil
	})
	logic := &workflow.Stage{Name: "logic"}
	review := workflow.NewReview(&workflow.Workflow{Stages: []*workflow.Stage{logic}}, executor, t.TempDir())

	for range 2 {
		_, err := review.Run(t.Context(), workflow.Launch{Stage: logic})
		require.NoError(t, err)
	}
	require.Len(t, names, 2)
	assert.Equal(t, "logic", <-names)
	assert.Equal(t, "logic_2", <-names)
}

func TestLaunchLevelOverridesStageLevel(t *testing.T) {
	t.Parallel()
	levels := make(chan int, 2)
	executor := executorFunc(func(_ context.Context, task workflow.Task, _ func()) (workflow.Execution, error) {
		levels <- task.Level
		return workflow.Execution{}, nil
	})
	logic := &workflow.Stage{Name: "logic", Level: 2}
	review := workflow.NewReview(&workflow.Workflow{Stages: []*workflow.Stage{logic}}, executor, t.TempDir())

	_, err := review.Run(t.Context(), workflow.Launch{Stage: logic}, workflow.Launch{Stage: logic, Level: 4})
	require.NoError(t, err)
	require.Len(t, levels, 2)
	assert.Equal(t, 2, <-levels)
	assert.Equal(t, 4, <-levels)
}

func TestTaskCarriesLaunch(t *testing.T) {
	t.Parallel()
	tasks := make(chan workflow.Task, 1)
	executor := executorFunc(func(_ context.Context, task workflow.Task, _ func()) (workflow.Execution, error) {
		tasks <- task
		return workflow.Execution{}, nil
	})
	logic := &workflow.Stage{Name: "logic"}
	launch := workflow.Launch{
		Stage:        logic,
		Level:        1,
		Diffs:        []*materials.Diff{{Files: []string{"src/a.go"}}},
		Threads:      []materials.Thread{{ID: "t1"}},
		Findings:     []*domain.Finding{{ID: 1}},
		Data:         []*workflow.Datum{{Name: "issue", Text: "Сделать A."}},
		Instructions: []string{"Проверь."},
	}
	review := workflow.NewReview(&workflow.Workflow{Stages: []*workflow.Stage{logic}}, executor, t.TempDir())

	_, err := review.Run(t.Context(), launch)
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	assert.Equal(t, launch, (<-tasks).Launch)
}

func TestExecutorErrorKeepsAttempts(t *testing.T) {
	t.Parallel()
	broken := errors.New("диск заполнен")
	attempts := []*cost.Stage{{Name: "logic", Driver: "main"}}
	executor := executorFunc(func(context.Context, workflow.Task, func()) (workflow.Execution, error) {
		return workflow.Execution{Attempts: attempts}, broken
	})
	logic := &workflow.Stage{Name: "logic"}
	review := workflow.NewReview(&workflow.Workflow{Stages: []*workflow.Stage{logic}}, executor, t.TempDir())

	_, err := review.Run(t.Context(), workflow.Launch{Stage: logic})
	assert.ErrorIs(t, err, broken)
	assert.Equal(t, attempts, review.Attempts())
}

func TestCancelledRunStartsNoMoreStages(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan string, 2)
	executor := executorFunc(func(_ context.Context, task workflow.Task, _ func()) (workflow.Execution, error) {
		started <- task.Name
		cancel()
		return workflow.Execution{}, nil
	})
	logic, tests := &workflow.Stage{Name: "logic"}, &workflow.Stage{Name: "tests"}
	review := workflow.NewReview(&workflow.Workflow{Stages: []*workflow.Stage{logic, tests}}, executor, t.TempDir())

	_, err := review.Run(ctx, workflow.Launch{Stage: logic}, workflow.Launch{Stage: tests})
	assert.ErrorIs(t, err, context.Canceled)
	assert.Len(t, started, 1)
}

func TestRequiredStageFailure(t *testing.T) {
	t.Parallel()
	failure := &workflow.StageError{Stage: "logic", Reason: "timeout"}
	executor := executorFunc(func(context.Context, workflow.Task, func()) (workflow.Execution, error) {
		return workflow.Execution{Failure: failure}, nil
	})
	logic := &workflow.Stage{Name: "logic"}
	review := workflow.NewReview(&workflow.Workflow{Stages: []*workflow.Stage{logic}}, executor, t.TempDir())

	results, err := review.Run(t.Context(), workflow.Launch{Stage: logic})
	require.NoError(t, err)
	_, err = results[0].Records("summary")
	assert.ErrorIs(t, err, failure)

	require.NoError(t, review.Publish(nil))
	outcome, err := review.Outcome()
	require.NoError(t, err)
	assert.True(t, outcome.Failed)
	assert.Equal(t, []string{failure.Error()}, outcome.Gaps)
	assert.Empty(t, outcome.Notices)
}

func TestOptionalStageFailure(t *testing.T) {
	t.Parallel()
	failure := &workflow.StageError{Stage: "logic", Reason: "timeout"}
	executor := executorFunc(func(context.Context, workflow.Task, func()) (workflow.Execution, error) {
		return workflow.Execution{Failure: failure}, nil
	})
	logic := &workflow.Stage{Name: "logic", Optional: true}
	review := workflow.NewReview(&workflow.Workflow{Stages: []*workflow.Stage{logic}}, executor, t.TempDir())

	_, err := review.Run(t.Context(), workflow.Launch{Stage: logic})
	require.NoError(t, err)
	require.NoError(t, review.Publish(nil))
	outcome, err := review.Outcome()
	require.NoError(t, err)
	assert.False(t, outcome.Failed)
	assert.Empty(t, outcome.Gaps)
	assert.Equal(t, []string{failure.Error()}, outcome.Notices)
}

func TestStoppedStage(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		stage         workflow.Stage
		gaps, notices int
	}{
		"required": {stage: workflow.Stage{Name: "logic"}, gaps: 1},
		"optional": {stage: workflow.Stage{Name: "logic", Optional: true}, notices: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			executor := executorFunc(func(context.Context, workflow.Task, func()) (workflow.Execution, error) {
				return workflow.Execution{}, domain.OpenJournal(dir, "logic").Append(
					&domain.Stop{Meta: domain.Meta{Stage: "logic"}, Reason: "слишком много файлов"})
			})
			review := workflow.NewReview(&workflow.Workflow{Stages: []*workflow.Stage{&tc.stage}}, executor, dir)

			_, err := review.Run(t.Context(), workflow.Launch{Stage: &tc.stage})
			require.NoError(t, err)
			require.NoError(t, review.Publish(nil))
			outcome, err := review.Outcome()
			require.NoError(t, err)
			assert.False(t, outcome.Failed)
			assert.Len(t, outcome.Gaps, tc.gaps)
			assert.Len(t, outcome.Notices, tc.notices)
		})
	}
}

func TestRecordsKeepCallOrder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	executor := executorFunc(func(context.Context, workflow.Task, func()) (workflow.Execution, error) {
		journal, meta := domain.OpenJournal(dir, "logic"), domain.Meta{Stage: "logic"}
		return workflow.Execution{}, errors.Join(
			journal.Append(&domain.Command{Meta: meta, Command: "assess", Values: map[string]any{"risk": "low"}}),
			journal.Append(&domain.Command{Meta: meta, Command: "assess", Values: map[string]any{"risk": "high"}}),
			journal.Append(&domain.Summary{Meta: meta, Text: "сводка"}),
		)
	})
	logic := &workflow.Stage{Name: "logic"}
	review := workflow.NewReview(&workflow.Workflow{Stages: []*workflow.Stage{logic}}, executor, dir)

	results, err := review.Run(t.Context(), workflow.Launch{Stage: logic})
	require.NoError(t, err)
	assessed, err := results[0].Records("assess")
	require.NoError(t, err)
	assert.Equal(t, []map[string]any{{"risk": "low"}, {"risk": "high"}}, assessed)
	summary, err := results[0].Records("summary")
	require.NoError(t, err)
	assert.Equal(t, []map[string]any{{"text": "сводка"}}, summary)
}

func TestStateShowsLaterVerdict(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	events := map[string]domain.Event{
		"logic":   &domain.FindingEvent{Meta: domain.Meta{Stage: "logic"}, Text: "находка"},
		"skeptic": &domain.Verdict{Meta: domain.Meta{Stage: "skeptic"}, ID: 1, Refuted: true},
	}
	executor := executorFunc(func(_ context.Context, task workflow.Task, _ func()) (workflow.Execution, error) {
		return workflow.Execution{}, domain.OpenJournal(dir, task.Name).Append(events[task.Name])
	})
	logic, skeptic := &workflow.Stage{Name: "logic"}, &workflow.Stage{Name: "skeptic"}
	review := workflow.NewReview(&workflow.Workflow{Stages: []*workflow.Stage{logic, skeptic}}, executor, dir)

	_, err := review.Run(t.Context(), workflow.Launch{Stage: logic})
	require.NoError(t, err)
	before := review.State()
	require.Len(t, before.Findings, 1)
	_, err = review.Run(t.Context(), workflow.Launch{Stage: skeptic})
	require.NoError(t, err)
	assert.False(t, before.Findings[0].Refuted)
	assert.True(t, review.State().FindingByID(1).Refuted)
}

func TestStateKeepsFindingsOfFailedStage(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	executor := executorFunc(func(context.Context, workflow.Task, func()) (workflow.Execution, error) {
		return workflow.Execution{Failure: &workflow.StageError{Stage: "logic", Reason: "timeout"}},
			domain.OpenJournal(dir, "logic").Append(&domain.FindingEvent{Meta: domain.Meta{Stage: "logic"}, Text: "до срыва"})
	})
	logic := &workflow.Stage{Name: "logic"}
	review := workflow.NewReview(&workflow.Workflow{Stages: []*workflow.Stage{logic}}, executor, dir)

	_, err := review.Run(t.Context(), workflow.Launch{Stage: logic})
	require.NoError(t, err)
	assert.Len(t, review.State().Findings, 1)
}

func TestPublishTwice(t *testing.T) {
	t.Parallel()
	review := workflow.NewReview(&workflow.Workflow{}, nil, t.TempDir())
	require.NoError(t, review.Publish(nil))
	assert.Error(t, review.Publish(nil))
}

func TestOutcomeNeedsPublish(t *testing.T) {
	t.Parallel()
	review := workflow.NewReview(&workflow.Workflow{}, nil, t.TempDir())
	_, err := review.Outcome()
	require.Error(t, err)
	require.NoError(t, review.Publish(nil))
	_, err = review.Outcome()
	assert.NoError(t, err)
}

func TestCloseOpenThread(t *testing.T) {
	t.Parallel()
	review := workflow.NewReview(&workflow.Workflow{}, nil, t.TempDir())
	assert.Error(t, review.CloseThread("t1"))
}

func TestOutcome(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	executor := executorFunc(func(context.Context, workflow.Task, func()) (workflow.Execution, error) {
		journal, meta := domain.OpenJournal(dir, "logic"), domain.Meta{Stage: "logic"}
		return workflow.Execution{}, errors.Join(
			journal.Append(&domain.FindingEvent{Meta: meta, Text: "первая"}),
			journal.Append(&domain.FindingEvent{Meta: meta, Text: "вторая"}),
			journal.Append(&domain.Resolve{Meta: meta, ID: "t1", Reason: "исправлено"}),
		)
	})
	logic, tests := &workflow.Stage{Name: "logic"}, &workflow.Stage{Name: "tests"}
	review := workflow.NewReview(&workflow.Workflow{Stages: []*workflow.Stage{logic, tests}}, executor, dir)
	_, err := review.Run(t.Context(), workflow.Launch{Stage: logic})
	require.NoError(t, err)
	state := review.State()
	require.Len(t, state.Findings, 2)
	require.Len(t, state.Resolved, 1)

	review.Comment("до")
	review.AddGap("миграции не проверены")
	require.NoError(t, review.CloseThread("t1"))
	require.NoError(t, review.Publish(state.Findings[1:]))
	review.Comment("после")

	outcome, err := review.Outcome()
	require.NoError(t, err)
	assert.Equal(t, &workflow.Outcome{
		Findings:    state.Findings[1:],
		Comments:    []workflow.Comment{{Text: "до"}, {Text: "после", AfterFindings: true}},
		Resolved:    state.Resolved,
		Gaps:        []string{"миграции не проверены"},
		NotLaunched: []string{"tests"},
	}, outcome)
}
