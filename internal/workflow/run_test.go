package workflow_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hakastein/llamer/internal/domain"
	"github.com/hakastein/llamer/internal/materials"
	"github.com/hakastein/llamer/internal/workflow"
	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/cost"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const taskDiff = "diff --git a/src/a.go b/src/a.go\n--- a/src/a.go\n+++ b/src/a.go\n@@ -2,1 +2,2 @@\n-old\n+new\n+newer\n"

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
		responding()
		return done, nil
	}
	execution, err := run(ctx, l, domain.OpenJournal(e.journalDir, l.Name), responding)
	if execution.Attempts == nil {
		execution.Attempts = done.Attempts
	}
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
	return func(_ context.Context, l workflow.Launch, j *domain.Journal, responding func()) (workflow.Execution, error) {
		responding()
		for _, e := range events {
			e.Header().Stage = l.Name
			if err := j.Append(e); err != nil {
				return workflow.Execution{}, err
			}
		}
		return workflow.Execution{}, nil
	}
}

func fails(reason string, events ...domain.Event) stageRun {
	return func(ctx context.Context, l workflow.Launch, j *domain.Journal, _ func()) (workflow.Execution, error) {
		_, err := records(events...)(ctx, l, j, func() {})
		return workflow.Execution{Failure: &workflow.Failure{Reason: reason}}, err
	}
}

func finding(text string) *domain.FindingEvent {
	return &domain.FindingEvent{File: "src/a.go", Line: 2, LineEnd: 2, Severity: "major", Text: text}
}

func assessed(level int) *domain.Command {
	return &domain.Command{Command: "assess", Values: map[string]any{"risk": "high", "level": level}}
}

func texts(findings []*domain.Finding) []string {
	out := []string{}
	for _, f := range findings {
		out = append(out, f.Text)
	}
	return out
}

func diffMaterials(t *testing.T) *materials.Materials {
	t.Helper()
	diff, err := materials.FromText(taskDiff, strings.Repeat("1", 40), nil)
	require.NoError(t, err)
	return &materials.Materials{Diff: diff}
}

const declarations = sdk + `
const verdict = new Command("assess", "record the verdict")
  .addOption("risk", choice("low", "high"), "how risky").addOption("level", integer(1, 5), "how deep");
const assess = new Stage("assess").setLevel(1).requireCommand(verdict);
const [logic, tests, skeptic] = ["logic", "tests", "skeptic"].map((name) => new Stage(name).setLevel(1));
const spare = new Stage("spare").setLevel(1).setOptional();
const issue = new Data("issue", "The issue");
`

// bodyLine — строка review.js, на которой начинается тело exports.review.
var bodyLine = strings.Count(declarations, "\n") + 2

func run(t *testing.T, e *executor, body string, change ...func(*workflow.Input)) (*workflow.Outcome, error) {
	t.Helper()
	w := load(t, files{"review.js": declarations + "exports.review = async (review) => {\n" + body + "\n};\n"})
	e.journalDir = t.TempDir()
	in := workflow.Input{Materials: diffMaterials(t), JournalDir: e.journalDir}
	for _, c := range change {
		c(&in)
	}
	out, err := w.Run(t.Context(), in, e)
	require.NotNil(t, out)
	return out, err
}

func TestRunAllStartsRestWhenFirstResponds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var beforeResponse, afterResponse []string
		e := &executor{}
		e.stages = map[string]stageRun{"logic": func(_ context.Context, _ workflow.Launch, _ *domain.Journal, responding func()) (workflow.Execution, error) {
			synctest.Wait()
			beforeResponse = e.names()
			responding()
			synctest.Wait()
			afterResponse = e.names()
			return workflow.Execution{}, nil
		}}

		_, err := run(t, e, `await review.runAll([logic, tests, skeptic]); review.publish([]);`)
		require.NoError(t, err)
		assert.Equal(t, []string{"logic"}, beforeResponse)
		assert.ElementsMatch(t, []string{"logic", "tests", "skeptic"}, afterResponse)
	})
}

func TestConcurrentStagesDoNotSeeEachOther(t *testing.T) {
	t.Parallel()
	for name, wave := range map[string]string{
		"runAll":      `await review.runAll([logic, tests]);`,
		"Promise.all": `await Promise.all([review.run(logic), review.run(tests)]);`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testsStarted := make(chan struct{})
			e := &executor{stages: map[string]stageRun{
				"logic": func(_ context.Context, _ workflow.Launch, _ *domain.Journal, responding func()) (workflow.Execution, error) {
					responding()
					select {
					case <-testsStarted:
					case <-time.After(5 * time.Second):
					}
					return workflow.Execution{}, nil
				},
				"tests": func(context.Context, workflow.Launch, *domain.Journal, func()) (workflow.Execution, error) {
					close(testsStarted)
					return workflow.Execution{}, nil
				},
			}}
			_, err := run(t, e, wave+` await review.run(logic); review.publish([]);`)
			require.NoError(t, err)
			assert.Empty(t, e.launch(t, "logic").Visible)
			assert.Empty(t, e.launch(t, "tests").Visible)
			assert.ElementsMatch(t, []string{"logic", "tests"}, e.launch(t, "logic_2").Visible)
		})
	}
}

func TestStageFailure(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		stage         string
		gaps, notices int
		failed        bool
	}{
		"required": {"logic", 1, 0, true},
		"optional": {"spare", 0, 1, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := &executor{stages: map[string]stageRun{c.stage: fails("timeout", finding("до срыва"))}}
			out, err := run(t, e, `
				const [broken] = await review.runAll([`+c.stage+`, tests]);
				if (broken.failed) review.publish(review.findings());`)
			require.NoError(t, err)
			assert.Contains(t, e.names(), "tests")
			assert.Equal(t, []string{"до срыва"}, texts(out.Findings))
			assert.Len(t, out.Gaps, c.gaps)
			assert.Len(t, out.Notices, c.notices)
			assert.Equal(t, c.failed, out.Failed)
			assert.Len(t, out.Attempts, 2)
		})
	}
}

func TestDataOfFailedStageStopsReview(t *testing.T) {
	t.Parallel()
	e := &executor{stages: map[string]stageRun{"assess": fails("rate_limit", assessed(4))}}
	out, err := run(t, e, `(await review.run(assess)).last(verdict);`)

	var failed *workflow.StageFailedError
	require.ErrorAs(t, err, &failed)
	assert.Equal(t, "assess", failed.Stage)
	assert.Equal(t, "rate_limit", failed.Reason)
	assert.Contains(t, failed.Place, at(1))
	assert.Len(t, out.Attempts, 1)
}

func at(line int) string {
	return "review.js:" + strconv.Itoa(bodyLine+line-1)
}

func TestScriptErrorAtRun(t *testing.T) {
	t.Parallel()
	for name, statement := range map[string]string{
		"second publish":              `review.publish([]); review.publish([]);`,
		"copy of a finding published": `review.publish(review.findings().map((f) => ({ ...f, severity: "minor" })));`,
		"open thread closed":          `review.closeThreads(review.threads());`,
		"stage declared":              `new Stage("late");`,
		"stage changed":               `logic.setLevel(2);`,
		"file mask":                   `review.diff.touches("src/[");`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := &executor{stages: map[string]stageRun{"logic": records(finding("находка"))}}
			_, err := run(t, e, "await review.run(logic);\n"+statement, func(in *workflow.Input) {
				in.Materials.Threads = []materials.Thread{{ID: "t1", Ours: true, File: "src/a.go", Line: 2}}
			})
			assert.ErrorContains(t, err, at(2))
		})
	}
}

func TestSetupErrorStartsNoStage(t *testing.T) {
	t.Parallel()
	e := &executor{}
	_, err := run(t, e, `await review.runAll([logic, tests.with((launch) => launch.addData(issue))]);`)
	assert.ErrorContains(t, err, at(1))
	assert.Empty(t, e.names())
}

func TestReviewWithoutPublishFails(t *testing.T) {
	t.Parallel()
	_, err := run(t, &executor{}, `await review.run(logic);`)
	assert.Error(t, err)
}

func TestRunWaitsForStageNotAwaited(t *testing.T) {
	t.Parallel()
	var finished bool
	e := &executor{stages: map[string]stageRun{"logic": func(ctx context.Context, _ workflow.Launch, _ *domain.Journal, _ func()) (workflow.Execution, error) {
		<-ctx.Done()
		finished = true
		return workflow.Execution{}, ctx.Err()
	}}}
	_, err := run(t, e, `review.run(logic); review.publish([]);`)
	assert.ErrorContains(t, err, at(1))
	assert.True(t, finished)
}

func TestExecutorErrorSurvivesCatch(t *testing.T) {
	t.Parallel()
	disk := errors.New("диск заполнен")
	e := &executor{stages: map[string]stageRun{"logic": func(context.Context, workflow.Launch, *domain.Journal, func()) (workflow.Execution, error) {
		return workflow.Execution{}, disk
	}}}
	_, err := run(t, e, `try { await review.run(logic); } catch {} review.publish([]);`)
	assert.ErrorIs(t, err, disk)
}

func TestCancellationStopsReview(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	e := &executor{journalDir: t.TempDir(), stages: map[string]stageRun{"logic": func(ctx context.Context, _ workflow.Launch, _ *domain.Journal, _ func()) (workflow.Execution, error) {
		cancel()
		return workflow.Execution{}, ctx.Err()
	}}}
	w := load(t, files{"review.js": declarations + `exports.review = async (review) => { await review.run(logic); await review.run(tests); review.publish([]); };`})
	_, err := w.Run(ctx, workflow.Input{Materials: diffMaterials(t), JournalDir: e.journalDir}, e)
	require.ErrorIs(t, err, context.Canceled)
	assert.NotContains(t, e.names(), "tests")
}

func TestStageDataReachesNextStages(t *testing.T) {
	t.Parallel()
	e := &executor{stages: map[string]stageRun{
		"assess": records(assessed(2), assessed(4), &domain.Summary{Text: "сводка"}),
	}}
	out, err := run(t, e, `
		const result = await review.run(assess);
		const { risk, level } = result.last(verdict);
		review.comment([risk, result.all(verdict).length, result.last("review summary").text].join(" "));
		await review.runAll([logic, tests], (launch) => launch.setLevel(level));
		review.publish([]);`)
	require.NoError(t, err)
	assert.Equal(t, []workflow.Comment{{Text: "high 2 сводка"}}, out.Comments)
	assert.Equal(t, 4, e.launch(t, "logic").Level)
	assert.Equal(t, 4, e.launch(t, "tests").Level)
}

func TestLevelSources(t *testing.T) {
	t.Parallel()
	e := &executor{}
	w := load(t, files{"review.js": sdk + `
		const [plain, own, launched] = [new Stage("plain"), new Stage("own").setLevel(1), new Stage("launched").setLevel(1)];
		exports.review = async (review) => {
			await review.runAll([plain, own, launched.with((launch) => launch.setLevel(4))]);
			review.publish([]);
		};`})
	_, err := w.Run(t.Context(), workflow.Input{Materials: diffMaterials(t), JournalDir: t.TempDir(), Level: 3}, e)
	require.NoError(t, err)
	assert.Equal(t, 3, e.launch(t, "plain").Level)
	assert.Equal(t, 1, e.launch(t, "own").Level)
	assert.Equal(t, 4, e.launch(t, "launched").Level)
}

func TestFindingsShowLaterVerdicts(t *testing.T) {
	t.Parallel()
	e := &executor{stages: map[string]stageRun{
		"logic":   records(finding("верная"), finding("ложная"), finding("повтор")),
		"tests":   records(&domain.Dupe{ID: 3, Of: 1, Reason: "то же"}),
		"skeptic": records(&domain.Verdict{ID: 2, Refuted: true, Reason: "проверено"}),
	}}
	out, err := run(t, e, `
		await review.run(logic);
		const found = review.findings();
		await review.run(tests);
		await review.run(skeptic, (launch) => launch.addFindings(found.filter((f) => !f.duplicateOf)));
		review.publish(found.filter((f) => !f.refuted && !f.duplicateOf));`)
	require.NoError(t, err)
	assert.Equal(t, []string{"верная", "ложная"}, texts(e.launch(t, "skeptic").Findings))
	assert.Equal(t, []string{"верная"}, texts(out.Findings))
}

func TestOutcome(t *testing.T) {
	t.Parallel()
	e := &executor{stages: map[string]stageRun{
		"logic": records(&domain.Resolve{ID: "t1", Place: "src/a.go:2", Reason: "исправлено"}, &domain.Stop{Reason: "слишком много файлов"}),
	}}
	out, err := run(t, e, `
		await review.runAll([assess, logic, skeptic]);
		review.comment("до");
		review.closeThreads(review.threads().filter((t) => t.settled));
		review.addGap("не проверено: миграции");
		review.publish([]);
		review.comment("после");`, func(in *workflow.Input) {
		in.Materials.Threads = []materials.Thread{{ID: "t1", Ours: true}, {ID: "t2", Ours: true}}
	})
	require.NoError(t, err)
	assert.Equal(t, []workflow.Comment{{Text: "до"}, {Text: "после", AfterFindings: true}}, out.Comments)
	require.Len(t, out.Resolved, 1)
	assert.Equal(t, "t1", out.Resolved[0].ID)
	assert.Len(t, out.Gaps, 2)
	assert.False(t, out.Failed)
	assert.ElementsMatch(t, []string{"tests", "spare"}, out.NotLaunched)
	assert.NotContains(t, e.names(), "tests")
}

func TestLaunchCarriesOnlyWhatScriptPassed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "user.name=test", "-c", "user.email=test@localhost"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "HOME="+t.TempDir(), "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("commit", "-q", "--allow-empty", "-m", "base")
	base := git("rev-parse", "HEAD")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n\n// заметка\nvar A = 1\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a_test.go"), []byte("package a\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "b_test.go"), []byte("package b\n"), 0o600))
	git("add", "-A")
	git("commit", "-q", "-m", "head")
	diff, err := materials.OverRange(t.Context(), base, []string{base, git("rev-parse", "HEAD")}, dir)
	require.NoError(t, err)

	e := &executor{}
	out, err := run(t, e, `
		const { diff } = review;
		const open = review.threads().filter((t) => !t.resolved);
		await review.runAll([
			logic.with((launch) => launch.addDiff(diff).addThreads(review.threads()).addInstruction("Файлов: " + diff.files.length)),
			tests.with((launch) => { if (review.has(issue)) launch.addData(issue); }),
		], (launch) => launch.addDiff(diff));
		await review.run(skeptic, (launch) => launch.addDiff(diff.only("**/*_test.go")).addDiff(diff.comments()).addDiff(diff.only("**")).addThreads(open));
		await review.run(spare);
		review.comment([diff.touches("**/*_test.go"), diff.changedLines, diff.repeatedShare.toFixed(2), diff.comments().files.map((f) => f.path)].join(" "));
		review.publish([]);`, func(in *workflow.Input) {
		in.Materials = &materials.Materials{Diff: diff, Cwd: dir, Threads: []materials.Thread{{ID: "t1"}, {ID: "t2", Resolved: true}}}
		in.Data = map[string]string{"issue": "Сделать A."}
	})
	require.NoError(t, err)

	logic := e.launch(t, "logic")
	assert.Equal(t, []workflow.DiffPart{{Whole: true}}, logic.Diffs)
	assert.True(t, logic.Threads.Whole)
	assert.Equal(t, []string{"Файлов: 3"}, logic.Instructions)
	assert.Empty(t, logic.Data)

	tests := e.launch(t, "tests")
	assert.Equal(t, []workflow.Datum{{Name: "issue", Description: "The issue", Text: "Сделать A."}}, tests.Data)
	assert.Empty(t, tests.Instructions)
	assert.Empty(t, tests.Threads.List)

	skeptic := e.launch(t, "skeptic")
	require.Len(t, skeptic.Diffs, 3)
	for _, part := range skeptic.Diffs {
		assert.False(t, part.Whole)
	}
	assert.Contains(t, skeptic.Diffs[0].Text, "a_test.go")
	assert.NotContains(t, skeptic.Diffs[0].Text, "var A = 1")
	assert.Contains(t, skeptic.Diffs[1].Text, "заметка")
	assert.False(t, skeptic.Threads.Whole)
	require.Len(t, skeptic.Threads.List, 1)
	assert.Equal(t, "t1", skeptic.Threads.List[0].ID)

	spare := e.launch(t, "spare")
	assert.Empty(t, spare.Diffs)
	assert.Empty(t, spare.Findings)
	assert.Equal(t, []workflow.Comment{{Text: "true 6 0.67 a.go"}}, out.Comments)
}

func TestScriptReadsDiffFiles(t *testing.T) {
	t.Parallel()
	out, err := run(t, &executor{}, `
		for (const f of review.diff.files) {
			const lines = (side) => side.map((l) => l.number + l.text).join(",");
			review.comment([f.path, f.oldPath, f.status, lines(f.addedLines), lines(f.removedLines)].join(" "));
		}
		review.publish([]);`)
	require.NoError(t, err)
	assert.Equal(t, []workflow.Comment{{Text: "src/a.go src/a.go modified 2new,3newer 2old"}}, out.Comments)
}

func TestRunUsesLoadedSources(t *testing.T) {
	t.Parallel()
	dir := scriptDir(t, files{
		"lib.js":    `exports.text = "прежний";`,
		"review.js": `const { text } = require("./lib"); exports.review = async (review) => { review.comment(text); review.publish([]); };`,
	})
	w, err := workflow.Load(t.Context(), dir)
	require.NoError(t, err)
	require.NotNil(t, w)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "lib.js"), []byte(`exports.text = "новый";`), 0o600))

	out, err := w.Run(t.Context(), workflow.Input{Materials: diffMaterials(t), JournalDir: t.TempDir()}, &executor{})
	require.NoError(t, err)
	assert.Equal(t, []workflow.Comment{{Text: "прежний"}}, out.Comments)
}
