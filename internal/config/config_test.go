package config_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hakastein/llamer/internal/config"
	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/prices"
	"github.com/hakastein/smith/router"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type obj = map[string]any

type noopDriver struct{}

func (noopDriver) Run(context.Context, drivers.Args, *agent.Telemetry) (*agent.Outcome, error) {
	return &agent.Outcome{OK: true}, nil
}

func (noopDriver) Limits(context.Context, string) (*agent.Limits, error) { return nil, nil }

func testFactories(captured map[string][]drivers.Settings) router.Factories {
	out := router.Factories{}
	for _, typ := range []string{"claude", "codex", "antigravity"} {
		t := typ
		out[t] = drivers.Factory{
			Defaults: drivers.Settings{Bin: t},
			Gaps:     func(context.Context, drivers.Settings, map[string]string) []drivers.Gap { return nil },
			New: func(s drivers.Settings, _ drivers.Setup) (drivers.Driver, error) {
				if captured != nil {
					captured[t] = append(captured[t], s)
				}
				return noopDriver{}, nil
			},
		}
	}
	return out
}

func testLevels(prefix string) []obj {
	out := make([]obj, 5)
	for i := range 5 {
		out[i] = obj{"model": prefix + "-" + string(rune('1'+i)), "effort": "effort-" + string(rune('1'+i))}
	}
	return out
}

func minimalObj(extra obj) obj {
	out := obj{
		"version": 3,
		"driver":  "main",
		"drivers": obj{
			"main": obj{"type": "claude"},
		},
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

func parseObj(t *testing.T, raw obj, file string, env map[string]string) (*config.Config, error) {
	t.Helper()
	data, err := json.Marshal(raw)
	require.NoError(t, err)
	return config.Parse(data, nil, file, testFactories(nil), env, file)
}

func envMapOf(s drivers.Settings) map[string]string {
	m := make(map[string]string, len(s.Env))
	for _, kv := range s.Env {
		m[kv[0]] = kv[1]
	}
	return m
}

func TestParseErrors(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), ".llamer.json")
	cases := []struct {
		name string
		raw  obj
	}{
		{"v2 rejected", obj{"version": 2, "driver": "claude"}},
		{"v1 rejected", obj{"version": 1, "driver": "claude"}},
		{"unknown top key", minimalObj(obj{"extra": true})},
		{"stages not object", minimalObj(obj{"stages": []any{}})},
		{"null driver", obj{"version": 3, "driver": nil, "drivers": obj{"main": obj{"type": "claude"}}}},
		{"missing driver", obj{"version": 3, "drivers": obj{"main": obj{"type": "claude"}}}},
		{"missing drivers", obj{"version": 3, "driver": "main"}},
		{"root undeclared driver", obj{"version": 3, "driver": "nope", "drivers": obj{"main": obj{"type": "claude"}}}},
		{"stage undeclared driver", minimalObj(obj{"stages": obj{"logic": obj{"driver": "nope"}}})},
		{"candidate undeclared", obj{
			"version": 3, "driver": "pool",
			"drivers": obj{
				"c1":   obj{"type": "claude"},
				"pool": obj{"type": "fallback", "candidates": []string{"c1", "missing"}},
			},
		}},
		{"cycle in drivers", obj{
			"version": 3, "driver": "a",
			"drivers": obj{
				"a": obj{"type": "fallback", "candidates": []string{"b"}},
				"b": obj{"type": "fallback", "candidates": []string{"a"}},
			},
		}},
		{"unknown leaf key", obj{
			"version": 3, "driver": "main",
			"drivers": obj{"main": obj{"type": "claude", "unknown": true}},
		}},
		{"unknown composite key", obj{
			"version": 3, "driver": "pool",
			"drivers": obj{
				"c1":   obj{"type": "claude"},
				"pool": obj{"type": "fallback", "candidates": []string{"c1"}, "extra": 1},
			},
		}},
		{"minRemaining above 100", obj{
			"version": 3, "driver": "main",
			"drivers": obj{"main": obj{"type": "claude", "minRemaining": 101}},
		}},
		{"minRemaining negative", obj{
			"version": 3, "driver": "main",
			"drivers": obj{"main": obj{"type": "claude", "minRemaining": -1}},
		}},
		{"minRemaining on composite", obj{
			"version": 3, "driver": "pool",
			"drivers": obj{
				"c1":   obj{"type": "claude"},
				"pool": obj{"type": "fallback", "candidates": []string{"c1"}, "minRemaining": 10},
			},
		}},
		{"scope on leaf", obj{
			"version": 3, "driver": "main",
			"drivers": obj{"main": obj{"type": "claude", "scope": "stage"}},
		}},
		{"parallel require invalid", obj{
			"version": 3, "driver": "a",
			"drivers": obj{
				"a":    obj{"type": "claude"},
				"b":    obj{"type": "codex"},
				"dual": obj{"type": "parallel", "candidates": []string{"a", "b"}, "require": "most"},
			},
			"stages": obj{"logic": obj{"driver": "dual"}},
		}},
		{"parallel with scope", obj{
			"version": 3, "driver": "a",
			"drivers": obj{
				"a":    obj{"type": "claude"},
				"b":    obj{"type": "codex"},
				"dual": obj{"type": "parallel", "candidates": []string{"a", "b"}, "scope": "run"},
			},
			"stages": obj{"logic": obj{"driver": "dual"}},
		}},
		{"parallel nested in fallback", obj{
			"version": 3, "driver": "a",
			"drivers": obj{
				"a":    obj{"type": "claude"},
				"b":    obj{"type": "codex"},
				"dual": obj{"type": "parallel", "candidates": []string{"a", "b"}},
				"top":  obj{"type": "fallback", "candidates": []string{"dual", "a"}},
			},
			"stages": obj{"logic": obj{"driver": "top"}},
		}},
		{"parallel inherited by service stages from root driver", obj{
			"version": 3, "driver": "dual",
			"drivers": obj{
				"a":    obj{"type": "claude"},
				"b":    obj{"type": "codex"},
				"dual": obj{"type": "parallel", "candidates": []string{"a", "b"}},
			},
		}},
		{"balance with composite candidate", obj{
			"version": 3, "driver": "top",
			"drivers": obj{
				"c1":  obj{"type": "claude"},
				"fb":  obj{"type": "fallback", "candidates": []string{"c1"}},
				"top": obj{"type": "balance", "candidates": []string{"fb"}},
			},
		}},
		{"uppercase driver node name", obj{
			"version": 3, "driver": "Main",
			"drivers": obj{"Main": obj{"type": "claude"}},
		}},
		{"stage plural drivers rejected", minimalObj(obj{"stages": obj{"logic": obj{"drivers": []string{"main"}}}})},
		{"builtin logic task", minimalObj(obj{"stages": obj{"logic": obj{"task": "x"}}})},
		{"custom stage unknown key", minimalObj(obj{"stages": obj{"docs": obj{"mandate": "x", "paths": []string{"docs/**"}}}})},
		{"service stage paths", minimalObj(obj{"stages": obj{"assess": obj{"paths": []string{"src/**"}}}})},
		{"unknown prompt key", minimalObj(obj{"prompt": obj{"system": "x"}})},
		{"empty prompt plan", minimalObj(obj{"stages": obj{"quality": obj{"prompt": obj{"plan": ""}}}})},
		{"custom stage missing task", minimalObj(obj{"stages": obj{"docs": obj{"paths": []string{"docs/**"}}}})},
		{"uppercase stage name", minimalObj(obj{"stages": obj{"Docs": obj{"task": "x"}}})},
		{"skill in both lists", minimalObj(obj{"stages": obj{"docs": obj{"task": "x", "skills": obj{"always": []string{"a"}, "onDemand": []string{"a"}}}}})},
		{"builtin skill in onDemand", minimalObj(obj{"stages": obj{"logic": obj{"skills": obj{"onDemand": []string{"reviewing-business-logic"}}}}})},
		{"level above ladder", minimalObj(obj{"stages": obj{"docs": obj{"task": "x", "level": 9}}})},
		{"level zero", minimalObj(obj{"stages": obj{"docs": obj{"task": "x", "level": 0}}})},
		{"level unknown string", minimalObj(obj{"stages": obj{"docs": obj{"task": "x", "level": "deep"}}})},
		{"level float", minimalObj(obj{"stages": obj{"docs": obj{"task": "x", "level": 2.5}}})},
		{"level above shortest leaf ladder of route", obj{
			"version": 3,
			"driver":  "pool",
			"drivers": obj{
				"c1":   obj{"type": "claude", "levels": testLevels("c")[:3]},
				"c2":   obj{"type": "codex", "levels": testLevels("g")},
				"pool": obj{"type": "fallback", "candidates": []string{"c1", "c2"}},
			},
			"stages": obj{"logic": obj{"driver": "pool", "level": 4}},
		}},
		{"builtin level above driver ladder", obj{
			"version": 3, "driver": "main",
			"drivers": obj{"main": obj{"type": "claude", "levels": testLevels("model")[:1]}},
		}},
		{"assess level assessed", minimalObj(obj{"stages": obj{"assess": obj{"level": "assessed"}}})},
		{"threads level assessed", minimalObj(obj{"stages": obj{"threads": obj{"level": "assessed"}}})},
		{"empty driver levels", obj{
			"version": 3, "driver": "main",
			"drivers": obj{"main": obj{"type": "claude", "levels": []obj{}}},
		}},
		{"driver level missing effort", obj{
			"version": 3, "driver": "main",
			"drivers": obj{"main": obj{"type": "codex", "levels": []obj{{"model": "m"}}}},
		}},
		{"top allow shell metachar", minimalObj(obj{"allow": []string{"rg; rm -rf /"}})},
		{"stage allow shell metachar", minimalObj(obj{"stages": obj{"skeptic": obj{"allow": []string{"rg | sh"}}}})},
		{"unset env in skillPaths", minimalObj(obj{"skillPaths": []string{"${NOPE}/skills"}})},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := parseObj(t, c.raw, file, nil)
			var cfgErr *config.Error
			require.ErrorAs(t, err, &cfgErr)
		})
	}
}

func TestParallelRoutesAndServiceStageRejection(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), ".llamer.json")

	// parallel на разбирающем этапе: require по умолчанию any, явный all, InstanceName.
	raw := obj{
		"version": 3,
		"driver":  "a",
		"drivers": obj{
			"a":        obj{"type": "claude", "levels": testLevels("a")[:3]},
			"b":        obj{"type": "claude", "levels": testLevels("b")[:4]},
			"c":        obj{"type": "codex", "levels": testLevels("c")},
			"pool-ab":  obj{"type": "balance", "candidates": []string{"a", "b"}},
			"dual-any": obj{"type": "parallel", "candidates": []string{"pool-ab", "c"}},
			"dual-all": obj{"type": "parallel", "candidates": []string{"a", "c"}, "require": "all"},
		},
		"stages": obj{
			"logic":   obj{"driver": "dual-any", "level": 3},
			"quality": obj{"driver": "dual-all", "level": 2},
		},
	}
	cfg, err := parseObj(t, raw, file, nil)
	require.NoError(t, err)

	branches, req, ok := cfg.Graph.Branches("dual-any")
	require.True(t, ok)
	assert.Equal(t, []string{"pool-ab", "c"}, branches)
	assert.Equal(t, router.RequireAny, req)

	branchesAll, reqAll, ok := cfg.Graph.Branches("dual-all")
	require.True(t, ok)
	assert.Equal(t, []string{"a", "c"}, branchesAll)
	assert.Equal(t, router.RequireAll, reqAll)

	assert.Equal(t, "logic·pool-ab", cfg.InstanceName(cfg.Stage("logic"), "pool-ab"))
	assert.Equal(t, "logic·c", cfg.InstanceName(cfg.Stage("logic"), "c"))
	assert.Equal(t, "comments", cfg.InstanceName(cfg.Stage("comments"), "a"))

	// Верх лестницы на parallel(balance(a, b), c) — минимум по a (3), b (4), c (5).
	tooHigh := obj{
		"version": 3,
		"driver":  "c",
		"drivers": obj{
			"a":       obj{"type": "claude", "levels": testLevels("a")[:3]},
			"b":       obj{"type": "claude", "levels": testLevels("b")[:4]},
			"c":       obj{"type": "codex", "levels": testLevels("c")},
			"pool-ab": obj{"type": "balance", "candidates": []string{"a", "b"}},
			"dual":    obj{"type": "parallel", "candidates": []string{"pool-ab", "c"}},
		},
		"stages": obj{
			"logic": obj{"driver": "dual", "level": 4},
		},
	}
	_, err = parseObj(t, tooHigh, file, nil)
	var cfgErr *config.Error
	require.ErrorAs(t, err, &cfgErr)

	// Каждый служебный этап отклоняет parallel — и явно, и через корневой driver.
	for _, svc := range config.ServiceStages {
		t.Run("explicit "+svc, func(t *testing.T) {
			r := obj{
				"version": 3,
				"driver":  "a",
				"drivers": obj{
					"a":    obj{"type": "claude"},
					"b":    obj{"type": "codex"},
					"dual": obj{"type": "parallel", "candidates": []string{"a", "b"}},
				},
				"stages": obj{svc: obj{"driver": "dual"}},
			}
			_, err := parseObj(t, r, file, nil)
			var ce *config.Error
			require.ErrorAs(t, err, &ce)
		})
		t.Run("inherited "+svc, func(t *testing.T) {
			st := obj{}
			for _, other := range config.ServiceStages {
				if other != svc {
					st[other] = obj{"driver": "a"}
				}
			}
			r := obj{
				"version": 3,
				"driver":  "dual",
				"drivers": obj{
					"a":    obj{"type": "claude"},
					"b":    obj{"type": "codex"},
					"dual": obj{"type": "parallel", "candidates": []string{"a", "b"}},
				},
				"stages": st,
			}
			_, err := parseObj(t, r, file, nil)
			var ce *config.Error
			require.ErrorAs(t, err, &ce)
		})
	}
}

func TestMinimalV3AndCustomLevels(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), ".llamer.json")
	raw := obj{
		"version": 3,
		"driver":  "pool",
		"drivers": obj{
			"c1":   obj{"type": "claude"},
			"g1":   obj{"type": "codex", "levels": testLevels("gpt")},
			"a1":   obj{"type": "antigravity"},
			"pool": obj{"type": "fallback", "candidates": []string{"c1", "g1"}, "scope": "run"},
		},
		"stages": obj{
			"logic": obj{"level": 4},
			"aaa":   obj{"task": "Своё.", "driver": "a1"},
			"docs":  obj{"task": "Документация.", "paths": []string{"docs/**"}},
		},
	}
	data, err := json.Marshal(raw)
	require.NoError(t, err)

	cfg, err := config.Parse(data, []string{"logic", "aaa", "docs"}, file, testFactories(nil), nil, file)
	require.NoError(t, err)

	assert.Equal(t, "pool", cfg.Driver)
	assert.Len(t, cfg.Levels["c1"], 5)
	assert.Len(t, cfg.Levels["a1"], 5)
	assert.Equal(t, config.Level{Model: "gpt-1", Effort: "effort-1"}, cfg.Levels["g1"][0])
	assert.Equal(t, 4, cfg.Stage("logic").Level)
	assert.Equal(t, 2, cfg.Stage("quality").Level)
	assert.Equal(t, "a1", cfg.Stage("aaa").Driver)
	assert.Equal(t, "pool", cfg.Stage("docs").Driver)
	assert.ElementsMatch(t, []string{"pool", "a1"}, cfg.Routes())
	assert.True(t, cfg.NeedsPrices())

	var analysisKeys []string
	for _, s := range cfg.AnalysisStages() {
		analysisKeys = append(analysisKeys, s.Key)
	}
	assert.Equal(t, []string{"logic", "quality", "comments", "tests", "aaa", "docs"}, analysisKeys)
}

func TestNeedsPricesByLeafType(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), ".llamer.json")
	raw := obj{
		"version": 3,
		"driver":  "main",
		"drivers": obj{
			"claude-1": obj{"type": "claude"},
			"claude-2": obj{"type": "claude"},
			"unused":   obj{"type": "codex"},
			"main":     obj{"type": "fallback", "candidates": []string{"claude-1", "claude-2"}},
		},
	}
	cfg, err := parseObj(t, raw, file, nil)
	require.NoError(t, err)
	assert.False(t, cfg.NeedsPrices())
}

func TestSkillPathsExpandEnvAndHomeFromEnv(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	home := t.TempDir()
	tools := t.TempDir()
	raw := minimalObj(obj{"skillPaths": []string{"${TOOLS}/skills", "~/extra", "local"}})

	cfg, err := parseObj(t, raw, filepath.Join(dir, "review.json"), map[string]string{"TOOLS": tools, "HOME": home})
	require.NoError(t, err)
	assert.Equal(t, []string{
		filepath.Join(tools, "skills"),
		filepath.Join(home, "extra"),
		filepath.Join(dir, "local"),
	}, cfg.SkillPaths)
}

func TestLeafEnvExpansionAndConfigEnvGaps(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	home := t.TempDir()
	file := filepath.Join(dir, ".llamer.json")

	// ~ и ${VAR} в CLAUDE_CONFIG_DIR, CODEX_HOME и HOME у antigravity;
	// незаданная ${VAR} в прочей переменной отбрасывается без пробела.
	captured := map[string][]drivers.Settings{}
	raw := obj{
		"version": 3,
		"driver":  "pool",
		"drivers": obj{
			"c1": obj{
				"type": "claude",
				"env": obj{
					"CLAUDE_CONFIG_DIR": "~/.claude-1",
					"EXTRA":             "${TOOLS}/x",
					"OPT":               "${NOPE}",
				},
			},
			"g1": obj{
				"type": "codex",
				"env": obj{
					"CODEX_HOME": "${TOOLS}/codex",
				},
			},
			"a1": obj{
				"type": "antigravity",
				"env": obj{
					"HOME": "~/agy-home",
				},
			},
			"pool": obj{"type": "fallback", "candidates": []string{"c1", "g1", "a1"}},
		},
	}
	data, err := json.Marshal(raw)
	require.NoError(t, err)
	env := map[string]string{"HOME": home, "TOOLS": "/opt/tools"}
	cfg, err := config.Parse(data, nil, file, testFactories(captured), env, file)
	require.NoError(t, err)

	ready := cfg.Graph.Check(context.Background(), cfg.Routes(), env)
	gaps, warnings := ready.Route("pool")
	assert.Empty(t, gaps)
	assert.Empty(t, warnings)

	_, err = router.New(cfg.Graph, ready, drivers.Setup{Env: env}, time.Now)
	require.NoError(t, err)
	require.Len(t, captured["claude"], 1)
	cEnv := envMapOf(captured["claude"][0])
	assert.Equal(t, filepath.Join(home, ".claude-1"), cEnv["CLAUDE_CONFIG_DIR"])
	assert.Equal(t, "/opt/tools/x", cEnv["EXTRA"])
	assert.NotContains(t, cEnv, "OPT")
	require.Len(t, captured["codex"], 1)
	assert.Equal(t, "/opt/tools/codex", envMapOf(captured["codex"][0])["CODEX_HOME"])
	require.Len(t, captured["antigravity"], 1)
	assert.Equal(t, filepath.Join(home, "agy-home"), envMapOf(captured["antigravity"][0])["HOME"])

	// Незаданная ${VAR} в переменной входа даёт пробел config-env у листа.
	missingLeaf := obj{
		"version": 3,
		"driver":  "ci",
		"drivers": obj{
			"ci": obj{"type": "claude", "env": obj{"CLAUDE_CONFIG_DIR": "${MISSING_DIR}"}},
		},
	}
	cfg2, err := parseObj(t, missingLeaf, file, env)
	require.NoError(t, err)
	ready2 := cfg2.Graph.Check(context.Background(), cfg2.Routes(), env)
	gaps2, warnings2 := ready2.Route("ci")
	require.Len(t, gaps2, 1)
	assert.Equal(t, "ci", gaps2[0].Leaf)
	assert.Equal(t, "config-env", gaps2[0].ID)
	assert.Empty(t, warnings2)

	// В balance из такого листа и готового маршрут готов с предупреждением.
	mixedPool := obj{
		"version": 3,
		"driver":  "pool",
		"drivers": obj{
			"ci":   obj{"type": "claude", "env": obj{"CLAUDE_CONFIG_DIR": "${MISSING_DIR}"}},
			"ok":   obj{"type": "claude"},
			"pool": obj{"type": "balance", "candidates": []string{"ci", "ok"}},
		},
	}
	cfg3, err := parseObj(t, mixedPool, file, env)
	require.NoError(t, err)
	ready3 := cfg3.Graph.Check(context.Background(), cfg3.Routes(), env)
	gaps3, warnings3 := ready3.Route("pool")
	assert.Empty(t, gaps3)
	require.Len(t, warnings3, 1)
	assert.Equal(t, "ci", warnings3[0].Leaf)
	assert.Equal(t, "config-env", warnings3[0].ID)
}

func TestLocalConfigReplaceAndMergePatch(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, "review.json")
	local := filepath.Join(dir, config.LocalFile)

	base := obj{
		"version":    3,
		"driver":     "main",
		"skillPaths": []string{"../skills"},
		"allow":      []string{"rg", "git log"},
		"drivers": obj{
			"main": obj{"type": "claude", "bin": "claude-ci", "minRemaining": 10},
			"cx":   obj{"type": "codex", "bin": "codex-ci", "levels": testLevels("gpt")},
		},
		"stages": obj{
			"logic": obj{"driver": "main", "level": 4},
		},
	}
	baseData, err := json.Marshal(base)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(file, baseData, 0o600))

	// Узел с type заменяет прежний узел целиком (лист -> balance без правки stages);
	// узел без type (cx) накладывается по RFC 7396.
	patch := `{
		"allow": ["rg"],
		"drivers": {
			"c1": {"type": "claude"},
			"c2": {"type": "claude"},
			"main": {"type": "balance", "candidates": ["c1", "c2"]},
			"cx": {"bin": "codex-mine"}
		},
		"stages": {"tests": {"driver": "cx"}}
	}`
	require.NoError(t, os.WriteFile(local, []byte(patch), 0o600))

	captured := map[string][]drivers.Settings{}
	cfg, err := config.Load(file, testFactories(captured), nil)
	require.NoError(t, err)
	assert.Equal(t, file+" + "+local, cfg.Source)
	assert.Equal(t, []string{"c1", "c2"}, cfg.Graph.Leaves("main"))
	assert.Equal(t, "main", cfg.Stage("logic").Driver)
	assert.Equal(t, 4, cfg.Stage("logic").Level)
	assert.Equal(t, "cx", cfg.Stage("tests").Driver)
	assert.Equal(t, "gpt-1", cfg.Levels["cx"][0].Model)
	assert.Equal(t, []string{"rg"}, cfg.Allow)

	ready := cfg.Graph.Check(context.Background(), cfg.Routes(), nil)
	_, err = router.New(cfg.Graph, ready, drivers.Setup{}, time.Now)
	require.NoError(t, err)
	require.Len(t, captured["codex"], 1)
	assert.Equal(t, "codex-mine", captured["codex"][0].Bin)

	// Проверяется итог наложения.
	require.NoError(t, os.WriteFile(local, []byte(`{"driver": "unknown"}`), 0o600))
	_, err = config.Load(file, testFactories(nil), nil)
	var cfgErr *config.Error
	require.ErrorAs(t, err, &cfgErr)
}

func TestLadderScale(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), ".llamer.json")
	six := append(testLevels("gpt"), obj{"model": "gpt-6", "effort": "effort-6"})

	raw := obj{
		"version": 3,
		"driver":  "pool",
		"drivers": obj{
			"c1":   obj{"type": "claude", "levels": testLevels("claude")},
			"g1":   obj{"type": "codex", "levels": six},
			"pool": obj{"type": "fallback", "candidates": []string{"c1", "g1"}},
		},
		"stages": obj{"skeptic": obj{"driver": "g1", "level": 6}},
	}
	cfg, err := parseObj(t, raw, file, nil)
	require.NoError(t, err)
	assert.Equal(t, 5, cfg.Scale)
	assert.Equal(t, 6, cfg.Stage("skeptic").Level)

	allSix := obj{
		"version": 3,
		"driver":  "c1",
		"drivers": obj{
			"c1": obj{"type": "claude", "levels": append(testLevels("claude"), obj{"model": "claude-6", "effort": "effort-6"})},
		},
	}
	cfg, err = parseObj(t, allSix, file, nil)
	require.NoError(t, err)
	assert.Equal(t, 6, cfg.Scale)
}

func TestMinimalConfigSkillsInUse(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), ".llamer.json")

	cfg, err := parseObj(t, minimalObj(nil), file, nil)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{
		"assessing-review-scope",
		"refuting-review-findings",
		"reviewing-business-logic",
		"reviewing-code-comments",
		"reviewing-code-quality",
		"reviewing-unit-tests",
	}, cfg.SkillsInUse())
}

func TestConfigPrompt(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), ".llamer.json")
	raw := minimalObj(obj{
		"prompt": obj{"protocol": "`nav` is up.", "plan": "Plan with `nav def`."},
		"stages": obj{
			"quality": obj{"prompt": obj{"plan": "Quality plan."}},
			"docs":    obj{"task": "Docs.", "prompt": obj{"protocol": "docs nav."}},
		},
	})

	cfg, err := parseObj(t, raw, file, nil)
	require.NoError(t, err)

	assert.Equal(t, config.Prompt{Protocol: "`nav` is up.", Plan: "Plan with `nav def`."}, cfg.Stage("logic").Prompt)
	assert.Equal(t, config.Prompt{Protocol: "`nav` is up.", Plan: "Quality plan."}, cfg.Stage("quality").Prompt)
	assert.Equal(t, config.Prompt{Protocol: "docs nav.", Plan: "Plan with `nav def`."}, cfg.Stage("docs").Prompt)

	plain, err := parseObj(t, minimalObj(nil), file, nil)
	require.NoError(t, err)
	assert.Equal(t, config.Prompt{}, plain.Stage("logic").Prompt)
}

func TestPricesSource(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, ".llamer.json")

	cases := []struct {
		name  string
		value string
		env   map[string]string
		want  string
	}{
		{"default", "", nil, prices.LiteLLM},
		{"https url with env", "https://${HOST}/prices.json", map[string]string{"HOST": "prices.example.com"}, "https://prices.example.com/prices.json"},
		{"http url", "http://prices.example.com/p.json", nil, "http://prices.example.com/p.json"},
		{"relative path", "data/litellm.json", nil, filepath.Join(dir, "data", "litellm.json")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			raw := minimalObj(nil)
			if c.value != "" {
				raw["prices"] = c.value
			}
			cfg, err := parseObj(t, raw, file, c.env)
			require.NoError(t, err)
			assert.Equal(t, c.want, cfg.Prices)
		})
	}
}

func TestStageTimeout(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), ".llamer.json")

	cfg, err := parseObj(t, minimalObj(nil), file, nil)
	require.NoError(t, err)
	assert.Equal(t, 20*time.Minute, cfg.Stage("logic").Timeout)

	cfg, err = parseObj(t, minimalObj(obj{
		"timeout": "30m",
		"stages": obj{
			"assess":  obj{"timeout": "5m"},
			"skeptic": obj{"timeout": "45m"},
			"logic":   obj{"timeout": "1h30m"},
			"docs":    obj{"task": "Review the docs.", "timeout": "90s"},
		},
	}), file, nil)
	require.NoError(t, err)
	for stage, want := range map[string]time.Duration{
		"assess": 5 * time.Minute, "skeptic": 45 * time.Minute, "logic": 90 * time.Minute, "docs": 90 * time.Second, "quality": 30 * time.Minute,
	} {
		assert.Equal(t, want, cfg.Stage(stage).Timeout, stage)
	}

	for _, bad := range []any{"0s", "-5m", "20", "долго", 20} {
		_, err := parseObj(t, minimalObj(obj{"timeout": bad}), file, nil)
		var cfgErr *config.Error
		assert.ErrorAs(t, err, &cfgErr, "timeout: %v", bad)
		_, err = parseObj(t, minimalObj(obj{"stages": obj{"logic": obj{"timeout": bad}}}), file, nil)
		assert.ErrorAs(t, err, &cfgErr, "stages.logic.timeout: %v", bad)
	}
}
