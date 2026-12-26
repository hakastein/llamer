package stages_test

import (
	"context"
	"testing"

	"github.com/hakastein/llamer/internal/config"
	"github.com/hakastein/llamer/internal/stages"
	"github.com/hakastein/llamer/internal/workflow"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/router"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func gapIDs(gaps []drivers.Gap) []string {
	var ids []string
	for _, gap := range gaps {
		ids = append(ids, gap.ID)
	}
	return ids
}

func checkConfig(t *testing.T) *config.Config {
	t.Helper()
	graph, err := router.Compile([]router.Node{
		{Name: "main", Type: "fake"},
		{Name: "small", Type: "fake"},
		{Name: "ci", Type: "fake", Gaps: []drivers.Gap{{ID: "config-env"}}},
		{Name: "pool", Type: router.Balance, Candidates: []string{"main", "small"}},
		{Name: "spare", Type: router.Fallback, Candidates: []string{"ci", "main"}},
	}, router.Factories{"fake": {Gaps: func(context.Context, drivers.Settings, map[string]string) []drivers.Gap { return nil }}})
	require.NoError(t, err)
	low, high := config.Level{Model: "m-1", Effort: "low"}, config.Level{Model: "m-2", Effort: "high"}
	return &config.Config{Driver: "ci", Graph: graph, Levels: map[string][]config.Level{
		"main": {low, high}, "small": {low}, "ci": {low, high},
	}}
}

func TestCheck(t *testing.T) {
	t.Parallel()
	cfg, lib := checkConfig(t), library(t)

	for name, tc := range map[string]struct {
		stage         workflow.Stage
		gaps, notices []string
	}{
		"ready while default route is not": {
			stage: workflow.Stage{Name: "logic", Level: 1, Route: "main", Skills: []string{"backend"},
				Instructions: []workflow.Instruction{{Text: "Проверь."}, {Skill: "method"}, {File: "testdata/prompt.md"}}},
		},
		"unknown route": {
			stage: workflow.Stage{Name: "logic", Level: 1, Route: "absent"},
			gaps:  []string{stages.GapRoute},
		},
		"no level": {
			stage: workflow.Stage{Name: "logic", Route: "main"},
			gaps:  []string{stages.GapLevel},
		},
		"level above the shortest ladder of the route": {
			stage: workflow.Stage{Name: "logic", Level: 2, Route: "pool"},
			gaps:  []string{stages.GapLevel},
		},
		"offered skill is missing": {
			stage: workflow.Stage{Name: "logic", Level: 1, Route: "main", Skills: []string{"absent"}},
			gaps:  []string{stages.GapSkills},
		},
		"skill of the prompt is missing": {
			stage: workflow.Stage{Name: "logic", Level: 1, Route: "main", Instructions: []workflow.Instruction{{Skill: "absent"}}},
			gaps:  []string{stages.GapSkills},
		},
		"file of the prompt is missing": {
			stage: workflow.Stage{Name: "logic", Level: 1, Route: "main", Instructions: []workflow.Instruction{{File: "testdata/absent.md"}}},
			gaps:  []string{stages.GapPrompt},
		},
		"profile is not ready": {
			stage: workflow.Stage{Name: "logic", Level: 1, Route: "ci"},
			gaps:  []string{"config-env"},
		},
		"profile of an optional stage is not ready": {
			stage:   workflow.Stage{Name: "logic", Level: 1, Route: "ci", Optional: true},
			notices: []string{"config-env"},
		},
		"skill of an optional stage is missing": {
			stage: workflow.Stage{Name: "logic", Level: 1, Route: "main", Optional: true, Skills: []string{"absent"}},
			gaps:  []string{stages.GapSkills},
		},
		"one profile of the route is ready": {
			stage: workflow.Stage{Name: "logic", Level: 1, Route: "spare"},
		},
		"every gap at once": {
			stage: workflow.Stage{Name: "logic", Route: "ci", Skills: []string{"absent"}, Instructions: []workflow.Instruction{{File: "testdata/absent.md"}}},
			gaps:  []string{"config-env", stages.GapLevel, stages.GapSkills, stages.GapPrompt},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ready := stages.Check(t.Context(), &workflow.Workflow{Stages: []*workflow.Stage{&tc.stage}}, cfg, lib, nil)
			require.NotNil(t, ready.Profiles)
			assert.Equal(t, tc.gaps, gapIDs(ready.Gaps))
			assert.Equal(t, tc.notices, gapIDs(ready.Notices))
		})
	}
}

func TestCheckEveryStage(t *testing.T) {
	t.Parallel()
	ready := stages.Check(t.Context(), &workflow.Workflow{Level: 1, Stages: []*workflow.Stage{
		{Name: "logic", Route: "main"},
		{Name: "tests", Route: "main", Skills: []string{"absent"}},
	}}, checkConfig(t), library(t), nil)
	assert.Equal(t, []string{stages.GapSkills}, gapIDs(ready.Gaps))
}
