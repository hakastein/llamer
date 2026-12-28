package stages_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/hakastein/llamer/internal/config"
	"github.com/hakastein/llamer/internal/domain"
	"github.com/hakastein/llamer/internal/harness"
	"github.com/hakastein/llamer/internal/materials"
	artifacts "github.com/hakastein/llamer/internal/reviewartifacts"
	"github.com/hakastein/llamer/internal/stages"
	"github.com/hakastein/llamer/internal/workflow"
	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/router"
	"github.com/hakastein/smith/skills"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testSecret = "tok-failover-secret-987654"

func TestMain(m *testing.M) {
	_ = os.Setenv("TEST_STAGE_TOKEN", testSecret)
	os.Exit(m.Run())
}

type agentRun struct {
	args    drivers.Args
	brief   harness.Brief
	journal *domain.Journal
	tel     *agent.Telemetry
}

// fakeAgent — профиль маршрута с подставным драйвером; act nil — успешный запуск без записей.
type fakeAgent struct {
	act          func(agentRun) *agent.Outcome
	silent       bool
	levels       int // 0 — две ступени
	usedPercent  float64
	minRemaining float64
	gaps         []drivers.Gap

	runs   []agentRun
	probed []string
}

func (a *fakeAgent) Run(_ context.Context, args drivers.Args, tel *agent.Telemetry) (*agent.Outcome, error) {
	run := agentRun{args: args, tel: tel}
	for _, kv := range args.Env {
		if path, ok := strings.CutPrefix(kv, harness.BriefEnv+"="); ok {
			data, err := os.ReadFile(path)
			if err != nil {
				return nil, err
			}
			if err := json.Unmarshal(data, &run.brief); err != nil {
				return nil, err
			}
		}
	}
	run.journal = domain.OpenJournal(run.brief.JournalDir, run.brief.Stage)
	a.runs = append(a.runs, run)
	if !a.silent {
		tel.Accept(&agent.Event{Start: true})
	}
	if a.act == nil {
		return &agent.Outcome{OK: true}, nil
	}
	return a.act(run), nil
}

func (a *fakeAgent) Limits(_ context.Context, model string) (*agent.Limits, error) {
	a.probed = append(a.probed, model)
	status := "allowed"
	return &agent.Limits{Status: &status, Windows: map[string]agent.Window{"five_hour": {UsedPercent: a.usedPercent}}}, nil
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=test", "-c", "user.email=test@localhost"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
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

func skillsDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs("testdata/skills")
	require.NoError(t, err)
	return dir
}

func library(t *testing.T) *skills.Library {
	t.Helper()
	lib, err := skills.LoadLibrary(fstest.MapFS{}, []string{skillsDir(t)})
	require.NoError(t, err)
	return lib
}

// newRunner — исполнитель на маршруте pool из профилей a и b; тип маршрута — routeType.
func newRunner(t *testing.T, routeType string, a, b *fakeAgent) *stages.Runner {
	t.Helper()
	ctx := t.Context()
	repo := t.TempDir()
	runGit(t, repo, "init", "-q", "-b", "main")
	runGit(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	base := runGit(t, repo, "rev-parse", "HEAD")
	writeFile(t, repo, "src/Fresh.php", "<?php\nreturn DIFF_LINE;\n")
	writeFile(t, repo, "src/Noted.php", "<?php\n// COMMENT_LINE\nreturn 1;\n")
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-q", "-m", "head")

	art, err := artifacts.Open(t.TempDir(), time.Unix(1700000000, 0))
	require.NoError(t, err)
	diff, err := materials.OverRange(ctx, base, []string{base, "HEAD"}, repo)
	require.NoError(t, err)
	text, err := diff.Text(ctx, 0)
	require.NoError(t, err)
	diffPath, err := art.SaveDiff("task", text)
	require.NoError(t, err)
	m := &materials.Materials{
		Diff: diff, RequestDiff: diff, TaskAnchors: diff, DiffPath: diffPath, Cwd: repo,
		Task: &materials.TaskChanges{Kind: "explicit", BaseSha: base, Diff: diff},
		Threads: []materials.Thread{
			{ID: "open-thread", Ours: true, File: "src/Fresh.php", Line: 2, Text: "OPEN_THREAD_TEXT"},
			{ID: "human-thread", File: "src/Fresh.php", Line: 1, Text: "HUMAN_THREAD_TEXT"},
		},
	}

	agents := map[string]*fakeAgent{"a": a, "b": b}
	cfg := &config.Config{Driver: "pool", SkillPaths: []string{skillsDir(t)}, Levels: map[string][]config.Level{}}
	nodes := []router.Node{{Name: "pool", Type: routeType, Candidates: []string{"a", "b"}}}
	for _, name := range []string{"a", "b"} {
		nodes = append(nodes, router.Node{Name: name, Type: "fake", Settings: drivers.Settings{Bin: name},
			MinRemaining: agents[name].minRemaining, Gaps: agents[name].gaps})
		cfg.Levels[name] = []config.Level{{Model: name + "-1", Effort: "low"}, {Model: name + "-2", Effort: "high"}}
		if n := agents[name].levels; n > 0 {
			cfg.Levels[name] = cfg.Levels[name][:n]
		}
	}
	cfg.Graph, err = router.Compile(nodes, router.Factories{"fake": {
		Gaps: func(context.Context, drivers.Settings, map[string]string) []drivers.Gap { return nil },
		New:  func(s drivers.Settings, _ drivers.Setup) (drivers.Driver, error) { return agents[s.Bin], nil },
	}})
	require.NoError(t, err)
	ready := cfg.Graph.Check(ctx, []string{"pool"}, nil)
	rt, err := router.New(cfg.Graph, ready, drivers.Setup{}, time.Now)
	require.NoError(t, err)

	return &stages.Runner{Artifacts: art, Router: rt, Readiness: ready, Materials: m, Library: library(t), Config: cfg, SharedDir: t.TempDir()}
}

func execute(t *testing.T, r *stages.Runner, task workflow.Task) workflow.Execution {
	t.Helper()
	execution, err := r.Execute(t.Context(), task, func() {})
	require.NoError(t, err)
	return execution
}

func task() workflow.Task {
	return workflow.Task{Name: "logic", Launch: workflow.Launch{Stage: &workflow.Stage{Name: "logic"}, Level: 1}}
}

func finish(ok bool, reason string) func(agentRun) *agent.Outcome {
	return func(agentRun) *agent.Outcome { return &agent.Outcome{OK: ok, Reason: reason} }
}

func TestRateLimitMovesStageToNextProfile(t *testing.T) {
	t.Parallel()
	record := func(text string, out *agent.Outcome) func(agentRun) *agent.Outcome {
		return func(run agentRun) *agent.Outcome {
			_ = run.journal.Append(&domain.FindingEvent{Meta: domain.Meta{Stage: run.brief.Stage, Driver: run.brief.Driver},
				File: "src/Fresh.php", Line: 1, LineEnd: 1, Severity: "minor", Text: text})
			return out
		}
	}
	a := &fakeAgent{act: record("partial "+testSecret, &agent.Outcome{Reason: "rate_limit"})}
	b := &fakeAgent{act: record("final", &agent.Outcome{OK: true})}
	r := newRunner(t, router.Fallback, a, b)

	ex := execute(t, r, task())

	assert.Nil(t, ex.Failure)
	require.Len(t, ex.Attempts, 2)
	assert.Equal(t, []any{"logic", "a", false, "rate_limit"}, []any{ex.Attempts[0].Name, ex.Attempts[0].Driver, ex.Attempts[0].OK, ex.Attempts[0].Reason})
	assert.Equal(t, []any{"logic_attempt2", "b", true}, []any{ex.Attempts[1].Name, ex.Attempts[1].Driver, ex.Attempts[1].OK})
	assert.NotEqual(t, a.runs[0].args.Name, b.runs[0].args.Name)

	findings := domain.ReadRunState(b.runs[0].brief.JournalDir).Findings
	require.Len(t, findings, 1)
	assert.Equal(t, "final", findings[0].Text)
	assert.Equal(t, 2, findings[0].ID)

	require.NoError(t, r.Artifacts.RedactJournals())
	journal, err := os.ReadFile(filepath.Join(b.runs[0].brief.JournalDir, "logic.jsonl"))
	require.NoError(t, err)
	assert.Contains(t, string(journal), "partial")
	assert.NotContains(t, string(journal), testSecret)
}

func TestFailedAttempts(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		a, b         *fakeAgent
		wantReason   string
		wantAttempts int
	}{
		"every profile is limited":        {&fakeAgent{act: finish(false, "rate_limit")}, &fakeAgent{act: finish(false, "rate_limit")}, "rate_limit", 2},
		"timeout stays with profile":      {&fakeAgent{act: finish(false, "timeout")}, &fakeAgent{}, "timeout", 1},
		"every profile below its minimum": {&fakeAgent{usedPercent: 80, minRemaining: 50}, &fakeAgent{usedPercent: 90, minRemaining: 50}, "rate_limit", 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := execute(t, newRunner(t, router.Fallback, c.a, c.b), task())
			require.NotNil(t, ex.Failure)
			assert.Equal(t, c.wantReason, ex.Failure.Reason)
			assert.Len(t, ex.Attempts, c.wantAttempts)
		})
	}
}

func TestLimitsProbedForModelOfLevel(t *testing.T) {
	t.Parallel()
	a, b := &fakeAgent{usedPercent: 50}, &fakeAgent{usedPercent: 10}
	execute(t, newRunner(t, router.Balance, a, b), workflow.Task{Name: "logic", Launch: workflow.Launch{Stage: &workflow.Stage{Name: "logic"}, Level: 2}})
	assert.Equal(t, []string{"a-2"}, a.probed)
	assert.Equal(t, []string{"b-2"}, b.probed)
	assert.Empty(t, a.runs)
	require.Len(t, b.runs, 1)
	assert.Equal(t, "b-2", b.runs[0].args.Model)
}

func TestStageNotStarted(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ a, b *fakeAgent }{
		"level is outside the ladder of one profile": {a: &fakeAgent{}, b: &fakeAgent{levels: 1}},
		"no profile is ready": {
			a: &fakeAgent{gaps: []drivers.Gap{{ID: "config-env"}}},
			b: &fakeAgent{gaps: []drivers.Gap{{ID: "config-env"}}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := execute(t, newRunner(t, router.Fallback, tc.a, tc.b),
				workflow.Task{Name: "logic", Launch: workflow.Launch{Stage: &workflow.Stage{Name: "logic", Optional: true}, Level: 2}})
			require.NotNil(t, ex.Failure)
			assert.Equal(t, "other", ex.Failure.Reason)
			assert.NotEmpty(t, ex.Failure.Detail)
			assert.Empty(t, tc.a.runs)
			assert.Empty(t, tc.b.runs)
		})
	}
}

func TestDriverArgsAndBrief(t *testing.T) {
	t.Parallel()
	a := &fakeAgent{}
	r := newRunner(t, router.Fallback, a, &fakeAgent{})
	assess, unused := &harness.DeclaredCommand{Name: "assess"}, &harness.DeclaredCommand{Name: "unused"}
	r.Commands = []*harness.DeclaredCommand{assess, unused}

	execute(t, r, workflow.Task{Name: "logic", Visible: []string{"quality"}, Launch: workflow.Launch{
		Stage: &workflow.Stage{
			Name: "logic", Timeout: 40 * time.Minute, ProjectInstructions: true,
			Instructions: []workflow.Instruction{{Text: "STAGE_TEXT"}, {Skill: "method"}},
			Skills:       []string{"backend"}, Shell: []string{"rg", "git log"},
			Commands: []string{"finding"}, Required: []string{"assess"},
		},
		Level: 2, Instructions: []string{"LAUNCH_TEXT"},
		Findings: []*domain.Finding{{ID: 7, FindingEvent: domain.FindingEvent{Meta: domain.Meta{Stage: "quality"},
			File: "src/Fresh.php", Line: 2, LineEnd: 2, Severity: "major", Text: "FINDING_TEXT"}}},
		Data:    []*workflow.Datum{{Name: "issue", Description: "DATA_DESCRIPTION", Text: "DATA_TEXT"}},
		Threads: r.Materials.Threads[:1],
	}})

	require.Len(t, a.runs, 1)
	args, brief := a.runs[0].args, a.runs[0].brief
	assert.Equal(t, []string{harness.Name, "rg", "git log"}, args.Allow)
	assert.Equal(t, []string{"backend"}, args.Skills)
	assert.Equal(t, []string{"a-2", "high"}, []string{args.Model, args.Effort})
	assert.Equal(t, 40*time.Minute, args.Timeout)
	assert.True(t, args.ProjectInstructions)
	assert.Equal(t, r.Materials.Cwd, args.Cwd)
	assert.True(t, args.Sandbox.ReadOnlyCLI)
	for _, part := range []string{"STAGE_TEXT", "SKILL_BODY", filepath.Join(skillsDir(t), "method"), "LAUNCH_TEXT",
		"FINDING_TEXT", "quality", "return DIFF_LINE;", "DATA_DESCRIPTION", "DATA_TEXT", "open-thread", "OPEN_THREAD_TEXT"} {
		assert.Contains(t, args.Prompt, part)
	}
	assert.NotContains(t, args.Prompt, "SKILL_HEADER")

	assert.Equal(t, "logic", brief.Stage)
	assert.Equal(t, "a", brief.Driver)
	assert.Equal(t, []string{"quality"}, brief.Visible)
	assert.Equal(t, []*harness.DeclaredCommand{assess}, brief.Declared)
	assert.ElementsMatch(t, []string{"diff", "list", "blame", "thread", "stop", "finding", "assess"}, brief.Commands)
	require.Len(t, brief.Threads, 1)
	assert.Equal(t, "open-thread", brief.Threads[0].ID)
}

func TestDefaultTimeout(t *testing.T) {
	t.Parallel()
	a := &fakeAgent{}
	execute(t, newRunner(t, router.Fallback, a, &fakeAgent{}), task())
	require.Len(t, a.runs, 1)
	assert.Equal(t, 20*time.Minute, a.runs[0].args.Timeout)
}

func TestSharedSystemPrompt(t *testing.T) {
	t.Parallel()
	a := &fakeAgent{}
	r := newRunner(t, router.Fallback, a, &fakeAgent{})
	whole := []*materials.Diff{r.Materials.Diff}
	for _, launch := range []workflow.Launch{
		{Stage: &workflow.Stage{Name: "logic"}, Level: 1, Diffs: whole},
		{Stage: &workflow.Stage{Name: "quality"}, Level: 1, Diffs: whole},
		{Stage: &workflow.Stage{Name: "skeptic"}, Level: 1, Diffs: whole, Threads: r.Materials.Threads},
		{Stage: &workflow.Stage{Name: "comments"}, Level: 1, Diffs: []*materials.Diff{r.Materials.Diff.Comments()}},
		{Stage: &workflow.Stage{Name: "dedupe"}, Level: 1},
	} {
		execute(t, r, workflow.Task{Name: launch.Stage.Name, Launch: launch})
	}
	require.Len(t, a.runs, 5)
	logic, quality, skeptic, comments, dedupe := a.runs[0].args, a.runs[1].args, a.runs[2].args, a.runs[3].args, a.runs[4].args

	assert.Equal(t, logic.SystemPromptFile, quality.SystemPromptFile)
	assert.NotEqual(t, logic.SystemPromptFile, skeptic.SystemPromptFile)
	diffOnly, err := os.ReadFile(logic.SystemPromptFile)
	require.NoError(t, err)
	assert.Contains(t, string(diffOnly), "DIFF_LINE")
	assert.NotContains(t, string(diffOnly), "HUMAN_THREAD_TEXT")
	both, err := os.ReadFile(skeptic.SystemPromptFile)
	require.NoError(t, err)
	for _, part := range []string{"DIFF_LINE", "HUMAN_THREAD_TEXT", "human-thread"} {
		assert.Contains(t, string(both), part)
	}

	assert.Empty(t, comments.SystemPromptFile)
	assert.Contains(t, comments.Prompt, "COMMENT_LINE")
	assert.Empty(t, dedupe.SystemPromptFile)
	for _, args := range []drivers.Args{logic, comments, dedupe} {
		assert.NotContains(t, args.Prompt, "DIFF_LINE")
	}
}

func call(command string, reply agent.Reply) func(agentRun) *agent.Outcome {
	reply.CallID = "c1"
	return func(agentRun) *agent.Outcome {
		return &agent.Outcome{OK: true, Events: []*agent.Event{
			{Turn: &agent.Turn{Blocks: []agent.Block{{Call: &agent.Call{ID: "c1", Name: "Bash", Command: command}}}}},
			{Replies: []agent.Reply{reply}},
		}}
	}
}

func write(e domain.Event) func(agentRun) *agent.Outcome {
	return func(run agentRun) *agent.Outcome {
		e.Header().Stage = run.brief.Stage
		_ = run.journal.Append(e)
		return &agent.Outcome{OK: true}
	}
}

func runRequiring(t *testing.T, act func(agentRun) *agent.Outcome, required []string) workflow.Execution {
	t.Helper()
	r := newRunner(t, router.Fallback, &fakeAgent{act: act}, &fakeAgent{})
	r.Commands = []*harness.DeclaredCommand{{Name: "assess"}}
	return execute(t, r, workflow.Task{Name: "logic", Launch: workflow.Launch{Level: 1, Stage: &workflow.Stage{
		Name: "logic", Commands: []string{"finding", "batch", "summary", "assess"}, Required: required,
	}}})
}

func TestStageLosingWork(t *testing.T) {
	t.Parallel()
	denied := agent.Reply{IsError: true, Text: "Permission to use Bash has been denied"}
	for name, tc := range map[string]struct {
		act      func(agentRun) *agent.Outcome
		required []string
	}{
		"batch is denied":              {act: call("review batch --json '[\n{}\n]'", denied)},
		"declared command is denied":   {act: call("review assess --level 3", denied)},
		"write after read is denied":   {act: call("review list && review finding --file a --line 1 --text 'x'", denied)},
		"write in shell wrapper fails": {act: call("/bin/bash -lc 'review batch --json []'", agent.Reply{IsError: true, Text: "сбой харнесса: EROFS"})},
		"required command is missing":  {required: []string{"assess"}},
		"stop without required":        {act: write(&domain.Stop{Reason: "no access"}), required: []string{"assess"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := runRequiring(t, tc.act, tc.required)
			require.NotNil(t, ex.Failure)
			assert.Equal(t, "other", ex.Failure.Reason)
			assert.NotEmpty(t, ex.Failure.Detail)
			require.Len(t, ex.Attempts, 1)
			assert.False(t, ex.Attempts[0].OK)
		})
	}
}

func TestStageKeepingWork(t *testing.T) {
	t.Parallel()
	failed := agent.Reply{IsError: true, Text: "Exit code 1"}
	for name, tc := range map[string]struct {
		act      func(agentRun) *agent.Outcome
		required []string
	}{
		"batch is accepted":              {act: call("review batch --json '[\n{}\n]'", agent.Reply{})},
		"declared command is accepted":   {act: call("review assess --level 3", agent.Reply{})},
		"write after read is accepted":   {act: call("review list && review finding --file a --line 1 --text 'x'", agent.Reply{})},
		"write in shell wrapper is done": {act: call("/bin/bash -lc 'review batch --json []'", agent.Reply{})},
		"command refuses the write": {act: call("review finding --file a --line 1 --text 'x'",
			agent.Reply{IsError: true, Text: "Exit code 1\nотказ: строка 1 в a не изменена"})},
		"another command fails":        {act: call("rg missing", failed)},
		"help fails":                   {act: call("review --help; lsd def X", failed)},
		"reading command fails":        {act: call("review diff a.php", failed)},
		"declared command is recorded": {act: write(&domain.Command{Command: "assess", Values: map[string]any{"level": 3}}), required: []string{"assess"}},
		"summary is recorded":          {act: write(&domain.Summary{Text: "done"}), required: []string{"summary"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := runRequiring(t, tc.act, tc.required)
			assert.Nil(t, ex.Failure)
			require.Len(t, ex.Attempts, 1)
			assert.True(t, ex.Attempts[0].OK, ex.Attempts[0].Reason)
		})
	}
}

func waitFor(responded <-chan struct{}) func(agentRun) *agent.Outcome {
	return func(agentRun) *agent.Outcome {
		select {
		case <-responded:
			return &agent.Outcome{OK: true}
		case <-time.After(5 * time.Second):
			return &agent.Outcome{Reason: "responding не вызван"}
		}
	}
}

func TestRespondingReportedWhileAgentWorks(t *testing.T) {
	t.Parallel()
	responded := make(chan struct{})
	r := newRunner(t, router.Fallback, &fakeAgent{act: waitFor(responded)}, &fakeAgent{})
	ex, err := r.Execute(t.Context(), task(), sync.OnceFunc(func() { close(responded) }))
	require.NoError(t, err)
	require.Len(t, ex.Attempts, 1)
	assert.True(t, ex.Attempts[0].OK, ex.Attempts[0].Reason)
}

func TestRespondingReportedAfterLimitedAttempt(t *testing.T) {
	t.Parallel()
	responded := make(chan struct{})
	r := newRunner(t, router.Fallback, &fakeAgent{silent: true, act: finish(false, "rate_limit")}, &fakeAgent{silent: true, act: waitFor(responded)})
	ex, err := r.Execute(t.Context(), task(), sync.OnceFunc(func() { close(responded) }))
	require.NoError(t, err)
	require.Len(t, ex.Attempts, 2)
	assert.True(t, ex.Attempts[1].OK, ex.Attempts[1].Reason)
}

func TestUnreadablePathInStageCommand(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "closed")
	require.NoError(t, os.Mkdir(dir, 0))
	a := &fakeAgent{act: func(run agentRun) *agent.Outcome {
		run.tel.Accept(&agent.Event{Turn: &agent.Turn{Blocks: []agent.Block{{
			Call: &agent.Call{Name: "Bash", Command: "ls -ld " + dir + "/pkg " + strings.Repeat("x", 5000)},
		}}}})
		return &agent.Outcome{OK: true}
	}}
	ex := execute(t, newRunner(t, router.Fallback, a, &fakeAgent{}), task())
	require.Len(t, ex.Attempts, 1)
	assert.True(t, ex.Attempts[0].OK)
}
