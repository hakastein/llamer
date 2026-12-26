package workflow_test

import (
	"testing"
	"time"

	"github.com/hakastein/llamer/internal/harness"
	"github.com/hakastein/llamer/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var risk = harness.DeclaredOption{Name: "risk", Type: "choice", Choices: []string{"low", "high"}, Hint: "how risky"}

func addStage(t *testing.T, w *workflow.Workflow, name string) *workflow.Stage {
	t.Helper()
	stage, err := w.AddStage(name)
	require.NoError(t, err)
	return stage
}

func addAssess(t *testing.T, w *workflow.Workflow) *workflow.Command {
	t.Helper()
	command, err := w.AddCommand("assess", "record the verdict")
	require.NoError(t, err)
	require.NoError(t, command.AddOption(risk))
	return command
}

func TestStageDeclaration(t *testing.T) {
	t.Parallel()
	w := workflow.New()
	verdict := addAssess(t, w)
	bare := addStage(t, w, "bare")
	assert.Equal(t, []*workflow.Stage{bare}, w.Stages)
	assert.Equal(t, "bare", bare.Name)
	assert.Equal(t, 20*time.Minute, bare.Timeout)
	readOnly := []string{"diff", "list", "blame", "thread", "stop"}
	assert.ElementsMatch(t, readOnly, bare.Commands)

	logic := addStage(t, w, "logic")
	for _, err := range []error{
		logic.SetDriver("pool"), logic.SetLevel(2), logic.SetTimeout("40m"), logic.SetOptional(), logic.UseProjectInstructions(),
		logic.AddInstruction(workflow.Instruction{Text: "Проверь логику."}), logic.AddSkill("backend"),
		logic.AllowCommand("git log"), logic.AllowCommand("review finding"), logic.RequireCommand(verdict.Line()),
	} {
		require.NoError(t, err)
	}
	assert.Equal(t, "pool", logic.Driver)
	assert.Equal(t, 2, logic.Level)
	assert.Equal(t, 40*time.Minute, logic.Timeout)
	assert.True(t, logic.Optional)
	assert.True(t, logic.ProjectInstructions)
	assert.Equal(t, []workflow.Instruction{{Text: "Проверь логику."}}, logic.Instructions)
	assert.Equal(t, []string{"backend"}, logic.Skills)
	assert.Equal(t, []string{"git log"}, logic.Allow)
	assert.ElementsMatch(t, append(readOnly, "finding", "assess"), logic.Commands)
	assert.Equal(t, []string{"assess"}, logic.Required)
	assert.Equal(t, []*harness.DeclaredCommand{{Name: "assess", Description: "record the verdict", Options: []harness.DeclaredOption{risk}}}, logic.Declared)
}

func TestDeclarationsRefuse(t *testing.T) {
	t.Parallel()
	w := workflow.New()
	verdict := addAssess(t, w)
	logic := addStage(t, w, "logic")
	require.NoError(t, w.AddData("issue", "The issue"))
	require.NoError(t, logic.AddSkill("offered"))
	require.NoError(t, logic.AddInstruction(workflow.Instruction{Skill: "inserted"}))
	stage := func(name string) error { _, err := w.AddStage(name); return err }
	command := func(name string) error { _, err := w.AddCommand(name, "d"); return err }

	for name, err := range map[string]error{
		"stage name":                 stage("Logic"),
		"stage declared twice":       stage("logic"),
		"command name":               command("Assess"),
		"command declared twice":     command("assess"),
		"name of a built-in command": command("finding"),
		"data name":                  w.AddData("Issue", "d"),
		"data declared twice":        w.AddData("issue", "d"),
		"option name":                verdict.AddOption(harness.DeclaredOption{Name: "Reason", Type: "text", Hint: "h"}),
		"option declared twice":      verdict.AddOption(risk),
		"choice without values":      verdict.AddOption(harness.DeclaredOption{Name: "nature", Type: "choice", Hint: "h"}),
		"integer bounds":             verdict.AddOption(harness.DeclaredOption{Name: "level", Type: "integer", Min: 5, Max: 1, Hint: "h"}),
		"unknown allowed command":    logic.AllowCommand("review fnding"),
		"unknown required command":   logic.RequireCommand("review fnding"),
		"required shell command":     logic.RequireCommand("rg"),
		"shell metacharacters":       logic.AllowCommand("rg | sh"),
		"offered skill inserted":     logic.AddInstruction(workflow.Instruction{Skill: "offered"}),
		"inserted skill offered":     logic.AddSkill("inserted"),
		"level":                      logic.SetLevel(0),
		"timeout":                    logic.SetTimeout("долго"),
	} {
		assert.Error(t, err, name)
	}
}

func TestSetData(t *testing.T) {
	t.Parallel()
	w := workflow.New()
	require.NoError(t, w.AddData("issue", "The issue"))
	assert.ErrorContains(t, w.SetData("isue", "текст"), "issue")
	require.NoError(t, w.SetData("issue", "текст"))
	assert.Error(t, w.SetData("issue", "другой"))
	assert.Equal(t, []*workflow.Datum{{Name: "issue", Description: "The issue", Text: "текст"}}, w.Data)
}

func TestDeclarationsCloseAtStart(t *testing.T) {
	t.Parallel()
	w := workflow.New()
	logic := addStage(t, w, "logic")
	w.Start(workflow.Input{}, &executor{})
	_, err := w.AddStage("late")
	assert.Error(t, err)
	assert.Error(t, logic.SetLevel(2))
}
