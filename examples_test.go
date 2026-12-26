package main_test

import (
	"context"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/hakastein/llamer/internal/config"
	"github.com/hakastein/llamer/internal/script"
	"github.com/hakastein/llamer/internal/stages"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/skills"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExampleReview(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs("examples/review")
	require.NoError(t, err)
	factories := map[string]drivers.Factory{}
	for _, name := range []string{"claude", "codex", "antigravity"} {
		factories[name] = drivers.Factory{Gaps: func(context.Context, drivers.Settings, map[string]string) []drivers.Gap { return nil }}
	}
	cfg, err := config.Load(filepath.Join(root, config.File), factories, nil)
	require.NoError(t, err)
	loaded, err := script.Load(t.Context(), filepath.Join(root, ".llamer/workflows"))
	require.NoError(t, err)
	require.NotNil(t, loaded)
	t.Cleanup(loaded.Close)
	library, err := skills.LoadLibrary(fstest.MapFS{}, append(cfg.SkillPaths, filepath.Join(root, ".llamer/skills")))
	require.NoError(t, err)

	ready := stages.Check(t.Context(), loaded.Workflow, cfg, library, nil)
	assert.Empty(t, ready.Gaps)
	assert.Empty(t, ready.Notices)

	used := map[string][]string{}
	for _, stage := range loaded.Workflow.Stages {
		names := append([]string{}, stage.Skills...)
		for _, instruction := range stage.Instructions {
			if instruction.Skill != "" {
				names = append(names, instruction.Skill)
			}
		}
		used[stage.Name] = names
	}
	assert.Equal(t, map[string][]string{
		"assess":   {"assessing-review-scope"},
		"threads":  {},
		"logic":    {"reviewing-business-logic"},
		"quality":  {"reviewing-code-quality"},
		"comments": {"reviewing-code-comments"},
		"tests":    {"reviewing-unit-tests"},
		"dedupe":   {},
		"skeptic":  {"refuting-review-findings"},
	}, used)
}
