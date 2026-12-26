package config_test

import (
	"path/filepath"
	"testing"

	"github.com/hakastein/llamer/internal/config"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/prices"
	"github.com/hakastein/smith/router"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var factories = router.Factories{
	"claude": {Defaults: drivers.Settings{Bin: "claude"}},
	"codex":  {Defaults: drivers.Settings{Bin: "codex"}},
}

func TestReadProfile(t *testing.T) {
	t.Parallel()
	env := map[string]string{"HOME": "/home/dev", "TOOLS": "/opt/tools"}

	bare, err := config.ReadProfile("main", []byte(`{"type": "claude"}`), factories, env, "/repo")
	require.NoError(t, err)
	assert.Equal(t, "main", bare.Node.Name)
	assert.Equal(t, "claude", bare.Node.Type)
	assert.Equal(t, "claude", bare.Node.Settings.Bin)
	assert.NotEmpty(t, bare.Levels)

	full, err := config.ReadProfile("ci", []byte(`{
		"type": "codex", "bin": "codex-ci", "minRemaining": 10,
		"levels": [{"model": "m-1", "effort": "low"}, {"model": "m-2", "effort": "high"}],
		"env": {"CODEX_HOME": "~/.codex-ci", "EXTRA": "${TOOLS}/x", "OPTIONAL": "${ABSENT}"}
	}`), factories, env, "/repo")
	require.NoError(t, err)
	assert.Equal(t, "codex-ci", full.Node.Settings.Bin)
	assert.InDelta(t, 10, full.Node.MinRemaining, 0)
	assert.Equal(t, []config.Level{{Model: "m-1", Effort: "low"}, {Model: "m-2", Effort: "high"}}, full.Levels)
	assert.ElementsMatch(t, [][2]string{{"CODEX_HOME", "/home/dev/.codex-ci"}, {"EXTRA", "/opt/tools/x"}}, full.Node.Settings.Env)
	assert.Empty(t, full.Node.Gaps)

	noLogin, err := config.ReadProfile("ci", []byte(`{"type": "codex", "env": {"CODEX_HOME": "${ABSENT}"}}`), factories, env, "/repo")
	require.NoError(t, err)
	require.Len(t, noLogin.Node.Gaps, 1)
	assert.Equal(t, "config-env", noLogin.Node.Gaps[0].ID)
}

func TestReadRoute(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]router.Node{
		`{"type": "fallback", "candidates": ["a", "b"], "scope": "run"}`:  {Name: "pool", Type: router.Fallback, Candidates: []string{"a", "b"}, Scope: router.ScopeRun},
		`{"type": "balance", "candidates": ["b", "a"], "scope": "stage"}`: {Name: "pool", Type: router.Balance, Candidates: []string{"b", "a"}, Scope: router.ScopeStage},
	} {
		node, err := config.ReadRoute("pool", []byte(raw))
		require.NoError(t, err)
		assert.Equal(t, want, node)
	}
}

func TestInvalidProfileAndRoute(t *testing.T) {
	t.Parallel()
	profile := func(name, raw string) error {
		_, err := config.ReadProfile(name, []byte(raw), factories, nil, "/repo")
		return err
	}
	route := func(name, raw string) error {
		_, err := config.ReadRoute(name, []byte(raw))
		return err
	}
	for name, c := range map[string]struct {
		read      func(name, raw string) error
		node, raw string
	}{
		"profile name":           {profile, "Main", `{"type": "claude"}`},
		"unknown driver":         {profile, "main", `{"type": "gemini"}`},
		"unknown profile key":    {profile, "main", `{"type": "claude", "scope": "run"}`},
		"remaining above 100":    {profile, "main", `{"type": "claude", "minRemaining": 101}`},
		"no levels":              {profile, "main", `{"type": "claude", "levels": []}`},
		"level without effort":   {profile, "main", `{"type": "claude", "levels": [{"model": "m"}]}`},
		"parallel route":         {route, "dual", `{"type": "parallel", "candidates": ["a", "b"]}`},
		"unknown route key":      {route, "pool", `{"type": "fallback", "candidates": ["a"], "minRemaining": 10}`},
		"route without profiles": {route, "pool", `{"type": "balance", "candidates": []}`},
	} {
		t.Run(name, func(t *testing.T) {
			var invalid *config.Error
			assert.ErrorAs(t, c.read(c.node, c.raw), &invalid)
		})
	}
}

func TestExpandPath(t *testing.T) {
	t.Parallel()
	env := map[string]string{"HOME": "/home/dev", "TOOLS": "/opt/tools"}
	for path, want := range map[string]string{
		"${TOOLS}/skills": "/opt/tools/skills",
		"~/extra":         "/home/dev/extra",
		"local":           "/repo/local",
	} {
		got, err := config.ExpandPath(path, env, "/repo")
		require.NoError(t, err, path)
		assert.Equal(t, want, got)
	}
	for _, path := range []string{"${TOOLS}/skills", "~/extra"} {
		_, err := config.ExpandPath(path, nil, "/repo")
		var invalid *config.Error
		assert.ErrorAs(t, err, &invalid, path)
	}
}

func TestReadPrices(t *testing.T) {
	t.Parallel()
	for source, want := range map[string]string{
		"":                            prices.LiteLLM,
		"https://${HOST}/prices.json": "https://prices.example.com/prices.json",
		"http://example.com/p.json":   "http://example.com/p.json",
		"data/litellm.json":           "/repo/data/litellm.json",
	} {
		got, err := config.ReadPrices(source, map[string]string{"HOST": "prices.example.com"}, "/repo")
		require.NoError(t, err, source)
		assert.Equal(t, want, got)
	}
}

func TestOverlay(t *testing.T) {
	t.Parallel()
	merged, err := config.Overlay([]byte(`{
		"driver": "main", "level": 3, "skillPaths": ["skills", "shared"],
		"drivers": {"main": {"type": "claude", "bin": "claude-ci"}, "cx": {"type": "codex", "bin": "codex-ci", "minRemaining": 10}}
	}`), []byte(`{
		"level": 1, "skillPaths": ["mine"],
		"drivers": {"main": {"type": "balance", "candidates": ["cx"]}, "cx": {"bin": "codex-mine"}}
	}`))
	require.NoError(t, err)
	require.NotEmpty(t, merged)
	assert.JSONEq(t, `{
		"driver": "main", "level": 1, "skillPaths": ["mine"],
		"drivers": {"main": {"type": "balance", "candidates": ["cx"]}, "cx": {"type": "codex", "bin": "codex-mine", "minRemaining": 10}}
	}`, string(merged))
}

func TestLoad(t *testing.T) {
	t.Parallel()
	dir, err := filepath.Abs("testdata/valid")
	require.NoError(t, err)
	cfg, err := config.Load(filepath.Join(dir, config.File), factories, nil)
	require.NoError(t, err)
	assert.Equal(t, "pool", cfg.Driver)
	assert.Equal(t, 1, cfg.Level)
	assert.Equal(t, []string{filepath.Join(dir, "skills")}, cfg.SkillPaths)
	assert.Equal(t, []string{"a", "b"}, cfg.Graph.Leaves("pool"))
	assert.NotEmpty(t, cfg.Levels["a"])
}

func TestLevelStartsAtOne(t *testing.T) {
	t.Parallel()
	_, err := config.Load(filepath.Join("testdata", "valid", config.File), factories, nil)
	require.NoError(t, err)
	_, err = config.Load(filepath.Join("testdata", "zero-level", config.File), factories, nil)
	var invalid *config.Error
	require.ErrorAs(t, err, &invalid)
	assert.Contains(t, invalid.Message, "level")
}

func TestLoadErrors(t *testing.T) {
	t.Parallel()
	for dir, wants := range map[string][]string{
		"version-3":         {"docs/migration-v4.md"},
		"local-version-3":   {"docs/migration-v4.md", config.File, config.LocalFile},
		"removed-key":       {"stages"},
		"unknown-driver":    {"absent"},
		"unknown-candidate": {"absent"},
	} {
		t.Run(dir, func(t *testing.T) {
			t.Parallel()
			_, err := config.Load(filepath.Join("testdata", dir, config.File), factories, nil)
			var invalid *config.Error
			require.ErrorAs(t, err, &invalid)
			for _, want := range wants {
				assert.Contains(t, invalid.Message, want)
			}
		})
	}
}
