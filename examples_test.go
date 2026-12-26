package main_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hakastein/llamer/internal/config"
	"github.com/hakastein/llamer/internal/workflow"
	"github.com/hakastein/smith/drivers"
	_ "github.com/hakastein/smith/drivers/antigravity"
	_ "github.com/hakastein/smith/drivers/claude"
	_ "github.com/hakastein/smith/drivers/codex"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExampleReview(t *testing.T) {
	t.Parallel()
	const root = "examples/review"
	factories := map[string]drivers.Factory{}
	for _, name := range drivers.Names() {
		factories[name] = drivers.Get(name)
	}
	cfg, err := config.Load(filepath.Join(root, config.File), factories, nil)
	require.NoError(t, err)
	flow, err := workflow.Load(t.Context(), filepath.Join(root, ".llamer/workflows"))
	require.NoError(t, err)
	require.NotNil(t, flow)

	var names []string
	skills := map[string][]string{}
	for _, stage := range flow.Stages {
		names = append(names, stage.Name)
		used := stage.Skills
		for _, instruction := range stage.Instructions {
			if instruction.Skill != "" {
				used = append(used, instruction.Skill)
			}
		}
		for _, name := range used {
			skills[stage.Name] = append(skills[stage.Name], name)
			_, err := os.Stat(filepath.Join(root, ".llamer/skills", name, "SKILL.md"))
			assert.NoError(t, err)
		}

		route, level := stage.Driver, stage.Level
		if route == "" {
			route = cfg.Driver
		}
		if level == 0 {
			level = cfg.Level
		}
		assert.Positive(t, level, stage.Name)
		profiles := cfg.Graph.Leaves(route)
		assert.NotEmpty(t, profiles, stage.Name)
		for _, profile := range profiles {
			assert.LessOrEqual(t, level, len(cfg.Levels[profile]), stage.Name)
		}
	}
	assert.ElementsMatch(t, []string{"assess", "threads", "logic", "quality", "comments", "tests", "dedupe", "skeptic"}, names)
	assert.Equal(t, map[string][]string{
		"assess":   {"assessing-review-scope"},
		"logic":    {"reviewing-business-logic"},
		"quality":  {"reviewing-code-quality"},
		"comments": {"reviewing-code-comments"},
		"tests":    {"reviewing-unit-tests"},
		"skeptic":  {"refuting-review-findings"},
	}, skills)
}
