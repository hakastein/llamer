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

func TestEnvPath(t *testing.T) {
	t.Parallel()
	env := config.Env{Vars: map[string]string{"HOME": "/home/dev", "TOOLS": "/opt/tools"}, Dir: "/repo"}
	for text, want := range map[string]string{
		"${TOOLS}/skills": "/opt/tools/skills",
		"~/extra":         "/home/dev/extra",
		"local":           "/repo/local",
	} {
		t.Run(text, func(t *testing.T) {
			t.Parallel()
			got, err := env.Path(text)
			require.NoError(t, err)
			assert.Equal(t, want, got)
		})
	}
}

func TestEnvPathUnset(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{"${TOOLS}/skills": "TOOLS", "~/extra": "HOME"} {
		t.Run(text, func(t *testing.T) {
			t.Parallel()
			_, err := config.Env{}.Path(text)
			var unset *config.UnsetError
			require.ErrorAs(t, err, &unset)
			assert.Equal(t, want, unset.Name)
		})
	}
}

func TestEnvPrices(t *testing.T) {
	t.Parallel()
	env := config.Env{Vars: map[string]string{"HOST": "prices.example.com"}, Dir: "/repo"}
	for name, tc := range map[string]struct{ source, want string }{
		"default": {source: "", want: prices.LiteLLM},
		"https":   {source: "https://${HOST}/prices.json", want: "https://prices.example.com/prices.json"},
		"http":    {source: "http://example.com/p.json", want: "http://example.com/p.json"},
		"file":    {source: "data/litellm.json", want: "/repo/data/litellm.json"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := env.Prices(tc.source)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestParseProfile(t *testing.T) {
	t.Parallel()
	env := config.Env{Vars: map[string]string{"HOME": "/home/dev", "TOOLS": "/opt/tools"}, Dir: "/repo"}
	profile, err := config.ParseProfile([]byte(`{
		"type": "codex", "bin": "codex-ci", "minRemaining": 10,
		"levels": [{"model": "m-1", "effort": "low"}, {"model": "m-2", "effort": "high"}],
		"env": {"CODEX_HOME": "~/.codex-ci", "EXTRA": "${TOOLS}/x", "OPTIONAL": "${ABSENT}"}
	}`), factories, env)
	require.NoError(t, err)
	assert.Equal(t, &config.Profile{
		Type:         "codex",
		Settings:     drivers.Settings{Bin: "codex-ci", Env: [][2]string{{"CODEX_HOME", "/home/dev/.codex-ci"}, {"EXTRA", "/opt/tools/x"}}},
		MinRemaining: 10,
		Levels:       []config.Level{{Model: "m-1", Effort: "low"}, {Model: "m-2", Effort: "high"}},
	}, profile)
}

func TestParseProfileDefaults(t *testing.T) {
	t.Parallel()
	profile, err := config.ParseProfile([]byte(`{"type": "claude"}`), factories, config.Env{})
	require.NoError(t, err)
	assert.Equal(t, "claude", profile.Settings.Bin)
	assert.NotEmpty(t, profile.Levels)
}

func TestParseProfileWithoutLogin(t *testing.T) {
	t.Parallel()
	profile, err := config.ParseProfile([]byte(`{"type": "codex", "env": {"CODEX_HOME": "${ABSENT}"}}`), factories, config.Env{})
	require.NoError(t, err)
	require.Len(t, profile.Gaps, 1)
	assert.Equal(t, "config-env", profile.Gaps[0].ID)
}

func TestParseProfileReportsKey(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ profile, key string }{
		"unknown driver":       {profile: `{"type": "gemini"}`, key: "type"},
		"unknown key":          {profile: `{"type": "claude", "scope": "run"}`, key: "scope"},
		"remaining above 100":  {profile: `{"type": "claude", "minRemaining": 101}`, key: "minRemaining"},
		"no levels":            {profile: `{"type": "claude", "levels": []}`, key: "levels"},
		"level without effort": {profile: `{"type": "claude", "levels": [{"model": "m"}]}`, key: "levels[0].effort"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := config.ParseProfile([]byte(tc.profile), factories, config.Env{})
			var invalid *config.Error
			require.ErrorAs(t, err, &invalid)
			assert.Equal(t, tc.key, invalid.Key)
		})
	}
}

func TestParseRoute(t *testing.T) {
	t.Parallel()
	route, err := config.ParseRoute([]byte(`{"type": "balance", "candidates": ["b", "a"], "scope": "stage"}`))
	require.NoError(t, err)
	assert.Equal(t, &config.Route{Type: router.Balance, Candidates: []string{"b", "a"}, Scope: router.ScopeStage}, route)
}

func TestParseRouteReportsKey(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ route, key string }{
		"parallel":      {route: `{"type": "parallel", "candidates": ["a", "b"]}`, key: "type"},
		"unknown key":   {route: `{"type": "fallback", "candidates": ["a"], "minRemaining": 10}`, key: "minRemaining"},
		"no candidates": {route: `{"type": "balance", "candidates": []}`, key: "candidates"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := config.ParseRoute([]byte(tc.route))
			var invalid *config.Error
			require.ErrorAs(t, err, &invalid)
			assert.Equal(t, tc.key, invalid.Key)
		})
	}
}

func TestMerge(t *testing.T) {
	t.Parallel()
	merged, err := config.Merge([]byte(`{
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

func TestLoadReportsKey(t *testing.T) {
	t.Parallel()
	for dir, key := range map[string]string{
		"removed-key":       "stages",
		"zero-level":        "level",
		"unknown-driver":    "driver",
		"unknown-candidate": "drivers.pool.candidates[0]",
		"bad-name":          "drivers.Spare",
		"bad-level":         "drivers.main.levels[0].effort",
	} {
		t.Run(dir, func(t *testing.T) {
			t.Parallel()
			_, err := config.Load(filepath.Join("testdata", dir, config.File), factories, nil)
			var invalid *config.Error
			require.ErrorAs(t, err, &invalid)
			assert.Equal(t, key, invalid.Key)
		})
	}
}

func TestLoadUnsupportedVersion(t *testing.T) {
	t.Parallel()
	for dir, file := range map[string]string{"version-3": config.File, "local-version-3": config.LocalFile} {
		t.Run(dir, func(t *testing.T) {
			t.Parallel()
			_, err := config.Load(filepath.Join("testdata", dir, config.File), factories, nil)
			require.ErrorIs(t, err, config.ErrVersion)
			var invalid *config.Error
			require.ErrorAs(t, err, &invalid)
			assert.Equal(t, filepath.Join("testdata", dir, file), invalid.File)
		})
	}
}
