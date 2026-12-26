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

func TestCheck(t *testing.T) {
	t.Parallel()
	graph, err := router.Compile([]router.Node{
		{Name: "main", Type: "fake"},
		{Name: "ci", Type: "fake", Gaps: []drivers.Gap{{ID: "config-env", Message: "NO_LOGIN"}}},
		{Name: "pool", Type: router.Balance, Candidates: []string{"ci", "main"}},
	}, router.Factories{"fake": {Gaps: func(context.Context, drivers.Settings, map[string]string) []drivers.Gap { return nil }}})
	require.NoError(t, err)
	ladder := []config.Level{{Model: "m", Effort: "low"}}
	lib := library(t)

	missingFile := workflow.Instruction{MissingFile: "/repo/.llamer/workflows/absent.md"}
	for name, c := range map[string]struct {
		driver  string // пусто — main
		noLevel bool
		extra   func(s *workflow.Stage) []error
		gaps    []string
		notices []string
	}{
		"ready": {extra: func(s *workflow.Stage) []error {
			return []error{s.AddSkill("backend"), s.AddInstruction(workflow.Instruction{Skill: "method"})}
		}},
		"offered skill is missing": {extra: func(s *workflow.Stage) []error { return []error{s.AddSkill("absent")} }, gaps: []string{"absent"}},
		"inserted skill is missing": {extra: func(s *workflow.Stage) []error {
			return []error{s.AddInstruction(workflow.Instruction{Skill: "absent"})}
		}, gaps: []string{"absent"}},
		"prompt file is missing":      {extra: func(s *workflow.Stage) []error { return []error{s.AddInstruction(missingFile)} }, gaps: []string{missingFile.MissingFile}},
		"unknown route":               {extra: func(s *workflow.Stage) []error { return []error{s.SetDriver("absent")} }, gaps: []string{"absent"}},
		"profile is not ready":        {extra: func(s *workflow.Stage) []error { return []error{s.SetDriver("ci")} }, gaps: []string{"NO_LOGIN"}},
		"one profile of route ready":  {extra: func(s *workflow.Stage) []error { return []error{s.SetDriver("pool")} }},
		"unused default is not ready": {driver: "ci", extra: func(s *workflow.Stage) []error { return []error{s.SetDriver("main")} }},
		"level is outside the ladder": {extra: func(s *workflow.Stage) []error { return []error{s.SetLevel(2)} }, gaps: []string{"2"}},
		"no level":                    {noLevel: true, gaps: []string{""}},
		"everything at once": {noLevel: true, extra: func(s *workflow.Stage) []error {
			return []error{s.AddSkill("absent"), s.AddInstruction(missingFile), s.SetDriver("ci")}
		}, gaps: []string{"absent", missingFile.MissingFile, "NO_LOGIN", ""}},
		"optional, profile is not ready": {extra: func(s *workflow.Stage) []error { return []error{s.SetOptional(), s.SetDriver("ci")} }, notices: []string{"NO_LOGIN"}},
		"optional, skill is missing":     {extra: func(s *workflow.Stage) []error { return []error{s.SetOptional(), s.AddSkill("absent")} }, gaps: []string{"absent"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := workflow.New()
			logic, err := w.AddStage("logic")
			require.NoError(t, err)
			require.NoError(t, logic.SetDriver("main"))
			require.NoError(t, logic.SetLevel(1))
			extra, err := w.AddStage("extra")
			require.NoError(t, err)
			if c.extra != nil {
				for _, err := range c.extra(extra) {
					require.NoError(t, err)
				}
			}
			cfg := &config.Config{Driver: "main", Level: 1, Graph: graph,
				Levels: map[string][]config.Level{"main": ladder, "ci": ladder}}
			if c.driver != "" {
				cfg.Driver = c.driver
			}
			if c.noLevel {
				cfg.Level = 0
			}

			ready := stages.Check(t.Context(), w, cfg, lib, nil)
			require.NotNil(t, ready.Profiles)
			assertGaps(t, c.gaps, ready.Gaps)
			assertGaps(t, c.notices, ready.Notices)
		})
	}
}

func assertGaps(t *testing.T, want []string, got []drivers.Gap) {
	t.Helper()
	assert.Len(t, got, len(want))
	var all string
	for _, gap := range got {
		assert.Contains(t, gap.Message, "extra")
		all += gap.Message + "\n"
	}
	for _, text := range want {
		assert.Contains(t, all, text)
	}
}
