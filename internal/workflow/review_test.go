package workflow_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/hakastein/llamer/internal/domain"
	"github.com/hakastein/llamer/internal/materials"
	"github.com/hakastein/llamer/internal/workflow"
	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/cost"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stageRun func(ctx context.Context, l workflow.Launch, j *domain.Journal, responding func()) (workflow.Execution, error)

// executor записывает запуски и выполняет их функциями stages; этап без функции завершается без записей.
type executor struct {
	journalDir string
	stages     map[string]stageRun

	mu       sync.Mutex
	launches []workflow.Launch
}

func (e *executor) Execute(ctx context.Context, l workflow.Launch, responding func()) (workflow.Execution, error) {
	e.mu.Lock()
	e.launches = append(e.launches, l)
	e.mu.Unlock()
	done := workflow.Execution{Attempts: []*cost.Stage{{Name: l.Name, OK: true, Outcome: &agent.Outcome{OK: true}}}}
	run := e.stages[l.Name]
	if run == nil {
		return done, nil
	}
	execution, err := run(ctx, l, domain.OpenJournal(e.journalDir, l.Name), responding)
	execution.Attempts = done.Attempts
	return execution, err
}

func (e *executor) names() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for _, l := range e.launches {
		out = append(out, l.Name)
	}
	return out
}

func (e *executor) launch(t *testing.T, name string) workflow.Launch {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	i := slices.IndexFunc(e.launches, func(l workflow.Launch) bool { return l.Name == name })
	require.GreaterOrEqual(t, i, 0, "этап %s не запускался", name)
	return e.launches[i]
}

func records(events ...domain.Event) stageRun {
	return func(_ context.Context, l workflow.Launch, j *domain.Journal, _ func()) (workflow.Execution, error) {
		for _, e := range events {
			e.Header().Stage = l.Name
			if err := j.Append(e); err != nil {
				return workflow.Execution{}, err
			}
		}
		return workflow.Execution{}, nil
	}
}

func fails(failure workflow.Failure, events ...domain.Event) stageRun {
	return func(ctx context.Context, l workflow.Launch, j *domain.Journal, responding func()) (workflow.Execution, error) {
		_, err := records(events...)(ctx, l, j, responding)
		return workflow.Execution{Failure: &failure}, err
	}
}

func finding(text string) *domain.FindingEvent {
	return &domain.FindingEvent{File: "src/a.go", Line: 2, LineEnd: 2, Severity: "major", Text: text}
}

func texts(findings []*domain.Finding) []string {
	var out []string
	for _, f := range findings {
		out = append(out, f.Text)
	}
	return out
}

type process struct {
	t                            *testing.T
	workflow                     *workflow.Workflow
	logic, tests, skeptic, spare *workflow.Stage
	executor                     *executor
	in                           workflow.Input
	*workflow.Review
}

func declare(t *testing.T, stages map[string]stageRun) *process {
	t.Helper()
	diff, err := materials.FromText("diff --git a/src/a.go b/src/a.go\n--- a/src/a.go\n+++ b/src/a.go\n@@ -2,1 +2,1 @@\n-old\n+new\n", strings.Repeat("1", 40), nil)
	require.NoError(t, err)
	p := &process{t: t, workflow: workflow.New(), executor: &executor{journalDir: t.TempDir(), stages: stages}}
	p.in = workflow.Input{JournalDir: p.executor.journalDir, Materials: &materials.Materials{Diff: diff,
		Threads: []materials.Thread{{ID: "t1", Ours: true}, {ID: "t2", Ours: true}}}}
	verdict := addAssess(t, p.workflow)
	for name, stage := range map[string]**workflow.Stage{"logic": &p.logic, "tests": &p.tests, "skeptic": &p.skeptic, "spare": &p.spare} {
		*stage = addStage(t, p.workflow, name)
		require.NoError(t, (*stage).SetLevel(1))
		require.NoError(t, (*stage).AllowCommand(verdict.Line()))
	}
	require.NoError(t, p.spare.SetOptional())
	require.NoError(t, p.workflow.AddData("issue", "The issue"))
	return p
}

func start(t *testing.T, stages map[string]stageRun) *process {
	t.Helper()
	p := declare(t, stages)
	p.Review = p.workflow.Start(p.in, p.executor)
	return p
}

func (p *process) run(stages ...*workflow.Stage) []*workflow.Result {
	p.t.Helper()
	var launches []*workflow.Launch
	for _, stage := range stages {
		launches = append(launches, p.NewLaunch(stage, "review.js:1"))
	}
	results, err := p.Run(p.t.Context(), launches...)
	require.NoError(p.t, err)
	require.Len(p.t, results, len(stages))
	return results
}

func TestWaveWaitsForFirstStage(t *testing.T) {
	t.Parallel()
	for name, responds := range map[string]bool{"first stage responds": true, "first stage ends without response": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var p *process
				var before, during []string
				p = start(t, map[string]stageRun{"logic": func(_ context.Context, _ workflow.Launch, _ *domain.Journal, responding func()) (workflow.Execution, error) {
					synctest.Wait()
					before = p.executor.names()
					if responds {
						responding()
						synctest.Wait()
					}
					during = p.executor.names()
					return workflow.Execution{}, nil
				}})
				p.run(p.logic, p.tests, p.skeptic)
				assert.Equal(t, []string{"logic"}, before)
				assert.Equal(t, responds, len(during) == 3)
				assert.ElementsMatch(t, []string{"logic", "tests", "skeptic"}, p.executor.names())
				assert.Empty(t, p.executor.launch(t, "tests").Visible)
			})
		})
	}
}

func TestOverlappingRunsDoNotSeeEachOther(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var both, finished sync.WaitGroup
		both.Add(2)
		meet := func(_ context.Context, _ workflow.Launch, _ *domain.Journal, _ func()) (workflow.Execution, error) {
			both.Done()
			both.Wait()
			return workflow.Execution{}, nil
		}
		p := start(t, map[string]stageRun{"logic": meet, "tests": meet})
		for _, stage := range []*workflow.Stage{p.logic, p.tests} {
			finished.Go(func() {
				_, err := p.Run(t.Context(), p.NewLaunch(stage, ""))
				assert.NoError(t, err)
			})
		}
		finished.Wait()
		p.run(p.logic)
		assert.Empty(t, p.executor.launch(t, "logic").Visible)
		assert.Empty(t, p.executor.launch(t, "tests").Visible)
		assert.ElementsMatch(t, []string{"logic", "tests"}, p.executor.launch(t, "logic_2").Visible)
	})
}

func TestLevelSources(t *testing.T) {
	t.Parallel()
	p := declare(t, nil)
	plain := addStage(t, p.workflow, "plain")
	p.in.Level = 3
	p.Review = p.workflow.Start(p.in, p.executor)
	launched := p.NewLaunch(p.tests, "")
	require.NoError(t, launched.SetLevel(4))
	_, err := p.Run(t.Context(), p.NewLaunch(plain, ""), p.NewLaunch(p.logic, ""), launched)
	require.NoError(t, err)
	assert.Equal(t, 3, p.executor.launch(t, "plain").Level)
	assert.Equal(t, 1, p.executor.launch(t, "logic").Level)
	assert.Equal(t, 4, p.executor.launch(t, "tests").Level)
}

func TestLaunchCarriesOnlyWhatWasPassed(t *testing.T) {
	t.Parallel()
	p := declare(t, map[string]stageRun{"logic": records(finding("первая"), finding("вторая"))})
	require.NoError(t, p.workflow.SetData("issue", "Сделать A."))
	p.Review = p.workflow.Start(p.in, p.executor)
	p.run(p.logic)

	skeptic := p.NewLaunch(p.skeptic, "")
	for _, err := range []error{
		skeptic.AddDiff(p.in.Materials.Diff), skeptic.AddDiff(p.in.Materials.Diff), skeptic.AddThreads("t2"),
		skeptic.AddFindings(2), skeptic.AddData("issue"), skeptic.AddInstruction("Проверь."),
	} {
		require.NoError(t, err)
	}
	_, err := p.Run(t.Context(), skeptic, p.NewLaunch(p.tests, ""))
	require.NoError(t, err)

	full := p.executor.launch(t, "skeptic")
	assert.Equal(t, []*materials.Diff{p.in.Materials.Diff}, full.Diffs)
	require.Len(t, full.Threads, 1)
	assert.Equal(t, "t2", full.Threads[0].ID)
	assert.Equal(t, []string{"вторая"}, texts(full.Findings))
	assert.Equal(t, []*workflow.Datum{{Name: "issue", Description: "The issue", Text: "Сделать A."}}, full.Data)
	assert.Equal(t, []string{"Проверь."}, full.Instructions)

	bare := p.executor.launch(t, "tests")
	assert.Empty(t, bare.Diffs)
	assert.Empty(t, bare.Threads)
	assert.Empty(t, bare.Findings)
	assert.Empty(t, bare.Data)
	assert.Empty(t, bare.Instructions)
}

func TestReviewRefuses(t *testing.T) {
	t.Parallel()
	p := start(t, map[string]stageRun{"logic": records(finding("находка"))})
	p.run(p.logic)
	launch := p.NewLaunch(p.tests, "")
	_, unknownData := p.Has("absent")
	require.NoError(t, p.Publish(1))
	for name, err := range map[string]error{
		"question about undeclared data": unknownData,
		"undeclared data":                launch.AddData("absent"),
		"data not passed":                launch.AddData("issue"),
		"unknown finding for a stage":    launch.AddFindings(2),
		"unknown thread for a stage":     launch.AddThreads("t3"),
		"level":                          launch.SetLevel(0),
		"second publication":             p.Publish(1),
		"open thread closed":             p.CloseThreads("t1"),
		"unknown thread closed":          p.CloseThreads("t3"),
	} {
		assert.Error(t, err, name)
	}
	assert.Error(t, start(t, nil).Publish(1), "unknown finding published")
}

func TestStageFailure(t *testing.T) {
	t.Parallel()
	for name, optional := range map[string]bool{"required": false, "optional": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			broken := fails(workflow.Failure{Reason: "timeout"}, finding("до срыва"))
			p := start(t, map[string]stageRun{"logic": broken, "spare": broken})
			stage := p.logic
			if optional {
				stage = p.spare
			}
			results := p.run(stage, p.tests)
			assert.True(t, results[0].Failed)
			assert.False(t, results[1].Failed)
			assert.Equal(t, []string{"до срыва"}, texts(p.Findings()))
			require.NoError(t, p.Publish())

			out, err := p.Finish(nil)
			require.NoError(t, err)
			assert.Equal(t, !optional, out.Failed)
			assert.Equal(t, !optional, len(out.Gaps) == 1)
			assert.Equal(t, optional, len(out.Notices) == 1)
			assert.Len(t, out.Attempts, 2)
		})
	}
}

func TestStageData(t *testing.T) {
	t.Parallel()
	resets := int64(1700000000)
	assessed := func(risk string) *domain.Command {
		return &domain.Command{Command: "assess", Values: map[string]any{"risk": risk}}
	}
	p := start(t, map[string]stageRun{
		"logic": records(assessed("low"), assessed("high"), &domain.Summary{Text: "сводка"}),
		"spare": fails(workflow.Failure{Reason: "rate_limit", ResetsAt: &resets}, assessed("low")),
	})
	results := p.run(p.logic, p.tests, p.spare)

	last, err := results[0].Last("review assess")
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"risk": "high"}, last)
	all, err := results[0].All("review assess")
	require.NoError(t, err)
	assert.Equal(t, []map[string]any{{"risk": "low"}, {"risk": "high"}}, all)
	summary, err := results[0].Last("review summary")
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"text": "сводка"}, summary)
	_, err = results[0].Last("review finding")
	assert.Error(t, err)

	absent, err := results[1].Last("review assess")
	require.NoError(t, err)
	assert.Nil(t, absent)

	_, err = results[2].Last("review assess")
	var failed *workflow.StageFailedError
	require.ErrorAs(t, err, &failed)
	assert.Equal(t, workflow.StageFailedError{Stage: "spare", Failure: workflow.Failure{Reason: "rate_limit", ResetsAt: &resets}}, *failed)
}

func TestFindingShowsLaterVerdict(t *testing.T) {
	t.Parallel()
	p := start(t, map[string]stageRun{
		"logic":   records(finding("ложная"), finding("верная"), finding("повтор")),
		"skeptic": records(&domain.Verdict{ID: 1, Refuted: true, Reason: "проверено"}, &domain.Dupe{ID: 3, Of: 2, Reason: "то же"}),
	})
	p.run(p.logic)
	require.NotNil(t, p.Finding(1))
	assert.False(t, p.Finding(1).Refuted)
	p.run(p.skeptic)
	assert.True(t, p.Finding(1).Refuted)
	assert.Equal(t, 2, p.Finding(3).DuplicateOf)
}

func TestOutcome(t *testing.T) {
	t.Parallel()
	p := start(t, map[string]stageRun{
		"logic": records(finding("первая"), finding("вторая"), &domain.Resolve{ID: "t1", Reason: "исправлено"}, &domain.Stop{Reason: "слишком много файлов"}),
		"spare": records(&domain.Stop{Reason: "нет доступа"}),
	})
	p.run(p.logic, p.spare)
	threads := p.Threads()
	require.Len(t, threads, 2)
	assert.Equal(t, []bool{true, false}, []bool{threads[0].Settled, threads[1].Settled})
	for _, err := range []error{p.Comment("до"), p.CloseThreads("t1"), p.AddGap("миграции"), p.Publish(2), p.Comment("после")} {
		require.NoError(t, err)
	}

	out, err := p.Finish(nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"вторая"}, texts(out.Findings))
	assert.Equal(t, []workflow.Comment{{Text: "до"}, {Text: "после", AfterFindings: true}}, out.Comments)
	require.Len(t, out.Resolved, 1)
	assert.Equal(t, "t1", out.Resolved[0].ID)
	assert.Len(t, out.Gaps, 2)
	assert.Len(t, out.Notices, 1)
	assert.False(t, out.Failed)
	assert.ElementsMatch(t, []string{"tests", "skeptic"}, out.NotLaunched)
}

func TestReviewEndsWithError(t *testing.T) {
	t.Parallel()
	disk, script := errors.New("диск заполнен"), errors.New("ошибка скрипта")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	for name, c := range map[string]struct {
		logic  stageRun
		ctx    context.Context
		script error
		check  func(t *testing.T, err error)
	}{
		"LLaMer failure outweighs script error": {
			logic: func(context.Context, workflow.Launch, *domain.Journal, func()) (workflow.Execution, error) {
				return workflow.Execution{}, disk
			},
			ctx: t.Context(), script: script,
			check: func(t *testing.T, err error) {
				var failure *workflow.ExecutorError
				require.ErrorAs(t, err, &failure)
				assert.ErrorIs(t, err, disk)
			},
		},
		"script error": {ctx: t.Context(), script: script, check: func(t *testing.T, err error) { assert.ErrorIs(t, err, script) }},
		"interrupted launch": {
			logic: func(ctx context.Context, _ workflow.Launch, _ *domain.Journal, _ func()) (workflow.Execution, error) {
				cancel()
				<-ctx.Done()
				return workflow.Execution{}, ctx.Err()
			},
			ctx: ctx,
			check: func(t *testing.T, err error) {
				assert.ErrorContains(t, err, "logic")
				assert.ErrorContains(t, err, "review.js:7")
			},
		},
		"nothing is published": {ctx: t.Context(), check: func(t *testing.T, err error) { assert.Error(t, err) }},
	} {
		t.Run(name, func(t *testing.T) {
			p := start(t, map[string]stageRun{"logic": c.logic})
			p.run(p.tests)
			_, _ = p.Run(c.ctx, p.NewLaunch(p.logic, "review.js:7"), p.NewLaunch(p.skeptic, "review.js:8"))
			out, err := p.Finish(c.script)
			c.check(t, err)
			require.NotEmpty(t, out.Attempts)
			assert.Equal(t, "tests", out.Attempts[0].Name)
			assert.Equal(t, c.logic == nil, slices.Contains(p.executor.names(), "skeptic"))
		})
	}
}
