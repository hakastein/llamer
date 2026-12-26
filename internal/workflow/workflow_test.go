package workflow_test

import (
	"testing"

	"github.com/hakastein/llamer/internal/harness"
	"github.com/hakastein/llamer/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateReportsField(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		workflow workflow.Workflow
		field    string
	}{
		"stage name": {
			workflow: workflow.Workflow{Stages: []*workflow.Stage{{Name: "Logic"}}},
			field:    "stages[0].name",
		},
		"stage declared twice": {
			workflow: workflow.Workflow{Stages: []*workflow.Stage{{Name: "logic"}, {Name: "logic"}}},
			field:    "stages[1].name",
		},
		"command name": {
			workflow: workflow.Workflow{Commands: []*harness.DeclaredCommand{{Name: "Assess"}}},
			field:    "commands[0].name",
		},
		"command declared twice": {
			workflow: workflow.Workflow{Commands: []*harness.DeclaredCommand{{Name: "assess"}, {Name: "assess"}}},
			field:    "commands[1].name",
		},
		"built-in command redefined": {
			workflow: workflow.Workflow{Commands: []*harness.DeclaredCommand{{Name: "finding"}}},
			field:    "commands[0].name",
		},
		"data name": {
			workflow: workflow.Workflow{Data: []*workflow.Datum{{Name: "Issue"}}},
			field:    "data[0].name",
		},
		"data declared twice": {
			workflow: workflow.Workflow{Data: []*workflow.Datum{{Name: "issue"}, {Name: "issue"}}},
			field:    "data[1].name",
		},
		"option name": {
			workflow: workflow.Workflow{Commands: []*harness.DeclaredCommand{{Name: "assess", Options: []harness.DeclaredOption{
				{Name: "Reason", Type: harness.OptionText},
			}}}},
			field: "commands[0].options[0].name",
		},
		"option declared twice": {
			workflow: workflow.Workflow{Commands: []*harness.DeclaredCommand{{Name: "assess", Options: []harness.DeclaredOption{
				{Name: "reason", Type: harness.OptionText}, {Name: "reason", Type: harness.OptionText},
			}}}},
			field: "commands[0].options[1].name",
		},
		"option type": {
			workflow: workflow.Workflow{Commands: []*harness.DeclaredCommand{{Name: "assess", Options: []harness.DeclaredOption{
				{Name: "reason", Type: "string"},
			}}}},
			field: "commands[0].options[0].type",
		},
		"choice without values": {
			workflow: workflow.Workflow{Commands: []*harness.DeclaredCommand{{Name: "assess", Options: []harness.DeclaredOption{
				{Name: "risk", Type: harness.OptionChoice},
			}}}},
			field: "commands[0].options[0].choices",
		},
		"integer bounds": {
			workflow: workflow.Workflow{Commands: []*harness.DeclaredCommand{{Name: "assess", Options: []harness.DeclaredOption{
				{Name: "level", Type: harness.OptionInteger, Min: 5, Max: 1},
			}}}},
			field: "commands[0].options[0].min",
		},
		"unknown command": {
			workflow: workflow.Workflow{Stages: []*workflow.Stage{{Name: "logic", Commands: []string{"finding", "fnding"}}}},
			field:    "stages[0].commands[1]",
		},
		"unknown required command": {
			workflow: workflow.Workflow{Stages: []*workflow.Stage{{Name: "logic", Required: []string{"assess"}}}},
			field:    "stages[0].required[0]",
		},
		"shell pipeline": {
			workflow: workflow.Workflow{Stages: []*workflow.Stage{{Name: "logic", Shell: []string{"rg | sh"}}}},
			field:    "stages[0].shell[0]",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var invalid *workflow.InvalidError
			require.ErrorAs(t, tc.workflow.Validate(), &invalid)
			assert.Equal(t, tc.field, invalid.Field)
		})
	}
}

func TestValidateAcceptsDeclarations(t *testing.T) {
	t.Parallel()
	w := workflow.Workflow{
		Commands: []*harness.DeclaredCommand{{Name: "assess", Options: []harness.DeclaredOption{
			{Name: "risk", Type: harness.OptionChoice, Choices: []string{"low", "high"}},
			{Name: "level", Type: harness.OptionInteger, Min: 1, Max: 5},
			{Name: "risk-reason", Type: harness.OptionText},
		}}},
		Data: []*workflow.Datum{{Name: "issue"}},
		Stages: []*workflow.Stage{
			{Name: "assess", Required: []string{"assess"}},
			{Name: "logic", Shell: []string{"rg", "git log"}, Commands: []string{"finding", "assess"}, Required: []string{"summary"}},
		},
	}
	assert.NoError(t, w.Validate())
}

func TestLevelOf(t *testing.T) {
	t.Parallel()
	w := workflow.Workflow{Level: 3}
	assert.Equal(t, 3, w.LevelOf(&workflow.Stage{Name: "logic"}))
	assert.Equal(t, 1, w.LevelOf(&workflow.Stage{Name: "assess", Level: 1}))
}

func TestSetData(t *testing.T) {
	t.Parallel()
	w := workflow.Workflow{Data: []*workflow.Datum{{Name: "issue", Description: "The issue"}}}
	require.NoError(t, w.SetData("issue", "Сделать A."))
	assert.Equal(t, []*workflow.Datum{{Name: "issue", Description: "The issue", Text: "Сделать A."}}, w.Data)
	assert.ErrorIs(t, w.SetData("isue", "Сделать A."), workflow.ErrUnknownData)
}
