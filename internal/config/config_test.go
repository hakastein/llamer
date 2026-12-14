package config_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/hakastein/llamer/internal/config"
	_ "github.com/hakastein/smith/drivers/antigravity"
	_ "github.com/hakastein/smith/drivers/claude"
	_ "github.com/hakastein/smith/drivers/codex"
	"github.com/hakastein/smith/prices"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type obj = map[string]any

func testLevels(prefix string) []obj {
	out := make([]obj, 5)
	for i := range 5 {
		out[i] = obj{"model": prefix + "-" + string(rune('1'+i)), "effort": "effort-" + string(rune('1'+i))}
	}
	return out
}

func minimalObj(extra obj) obj {
	out := obj{"version": 2, "driver": "claude"}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

func parseObj(t *testing.T, raw obj, file string, env map[string]string) (*config.Config, error) {
	t.Helper()
	data, err := json.Marshal(raw)
	require.NoError(t, err)
	return config.Parse(data, nil, file, env, file)
}

func TestParseErrors(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), ".llamer.json")
	cases := []struct {
		name string
		raw  obj
	}{
		{"wrong version", obj{"version": 1, "driver": "claude"}},
		{"unknown top key", minimalObj(obj{"extra": true})},
		{"unknown service key", minimalObj(obj{"service": obj{}})},
		{"stages not object", minimalObj(obj{"stages": []any{}})},
		{"null driver", obj{"version": 2, "driver": nil}},
		{"missing driver", obj{"version": 2}},
		{"builtin logic task", minimalObj(obj{"stages": obj{"logic": obj{"task": "x"}}})},
		{"custom stage unknown key", minimalObj(obj{"stages": obj{"docs": obj{"mandate": "x", "paths": []string{"docs/**"}}}})},
		{"service stage paths", minimalObj(obj{"stages": obj{"assess": obj{"paths": []string{"src/**"}}}})},
		{"builtin comments task", minimalObj(obj{"stages": obj{"comments": obj{"task": "x"}}})},
		{"unknown prompt key", minimalObj(obj{"prompt": obj{"system": "x"}})},
		{"empty prompt plan", minimalObj(obj{"stages": obj{"quality": obj{"prompt": obj{"plan": ""}}}})},
		{"custom stage missing task", minimalObj(obj{"stages": obj{"docs": obj{"paths": []string{"docs/**"}}}})},
		{"custom stage id", minimalObj(obj{"stages": obj{"docs": obj{"task": "x", "id": "docs"}}})},
		{"custom stage singular driver", minimalObj(obj{"stages": obj{"docs": obj{"task": "x", "driver": "codex"}}})},
		{"uppercase stage name", minimalObj(obj{"stages": obj{"Docs": obj{"task": "x"}}})},
		{"skills as array", minimalObj(obj{"stages": obj{"docs": obj{"task": "x", "skills": []string{"a"}}}})},
		{"skill in both lists", minimalObj(obj{"stages": obj{"docs": obj{"task": "x", "skills": obj{"always": []string{"a"}, "onDemand": []string{"a"}}}}})},
		{"builtin skill in onDemand", minimalObj(obj{"stages": obj{"logic": obj{"skills": obj{"onDemand": []string{"reviewing-business-logic"}}}}})},
		{"unknown skills key", minimalObj(obj{"stages": obj{"docs": obj{"task": "x", "skills": obj{"sometimes": []any{}}}}})},
		{"level above ladder", minimalObj(obj{"stages": obj{"docs": obj{"task": "x", "level": 9}}})},
		{"level zero", minimalObj(obj{"stages": obj{"docs": obj{"task": "x", "level": 0}}})},
		{"level unknown string", minimalObj(obj{"stages": obj{"docs": obj{"task": "x", "level": "deep"}}})},
		{"level float", minimalObj(obj{"stages": obj{"docs": obj{"task": "x", "level": 2.5}}})},
		{"level above shortest stage driver ladder", minimalObj(obj{
			"drivers": obj{"codex": obj{"levels": append(testLevels("gpt"), obj{"model": "gpt-6", "effort": "e"})}},
			"stages":  obj{"logic": obj{"drivers": []string{"claude", "codex"}, "level": 6}},
		})},
		{"builtin level above driver ladder", minimalObj(obj{"drivers": obj{"claude": obj{"levels": testLevels("model")[:1]}}})},
		{"assess level assessed", minimalObj(obj{"stages": obj{"assess": obj{"level": "assessed"}}})},
		{"threads level assessed", minimalObj(obj{"stages": obj{"threads": obj{"level": "assessed"}}})},
		{"unknown driver in drivers", minimalObj(obj{"drivers": obj{"gemini": obj{}}})},
		{"top-level levels", minimalObj(obj{"levels": testLevels("model")})},
		{"empty driver levels", minimalObj(obj{"drivers": obj{"claude": obj{"levels": []obj{}}}})},
		{"driver level unknown key", minimalObj(obj{"drivers": obj{"codex": obj{"levels": append(testLevels("model")[1:], obj{"driver": "codex", "model": "m", "effort": "e"})}}})},
		{"driver level missing effort", minimalObj(obj{"drivers": obj{"codex": obj{"levels": append(testLevels("model")[1:], obj{"model": "m"})}}})},
		{"stage drivers string", minimalObj(obj{"stages": obj{"logic": obj{"drivers": "claude"}}})},
		{"stage drivers empty", minimalObj(obj{"stages": obj{"logic": obj{"drivers": []string{}}}})},
		{"stage drivers unknown", minimalObj(obj{"stages": obj{"logic": obj{"drivers": []string{"gemini"}}}})},
		{"stage drivers duplicate", minimalObj(obj{"stages": obj{"docs": obj{"task": "x", "drivers": []string{"codex", "claude", "codex"}}}})},
		{"top allow shell metachar", minimalObj(obj{"allow": []string{"rg; rm -rf /"}})},
		{"stage allow shell metachar", minimalObj(obj{"stages": obj{"skeptic": obj{"allow": []string{"rg | sh"}}}})},
		{"unset env in skillPaths", minimalObj(obj{"skillPaths": []string{"${NOPE}/skills"}})},
	}
	for _, key := range config.ServiceStages {
		cases = append(cases, struct {
			name string
			raw  obj
		}{
			name: "service stage multiple drivers: " + key,
			raw:  minimalObj(obj{"stages": obj{key: obj{"drivers": []string{"claude", "codex"}}}}),
		})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := parseObj(t, c.raw, file, nil)
			var cfgErr *config.Error
			require.ErrorAs(t, err, &cfgErr)
		})
	}

	// Разбирающий этап на двух драйверах допустим.
	cfg, err := parseObj(t, minimalObj(obj{"stages": obj{"tests": obj{"drivers": []string{"codex", "claude"}}}}), file, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"codex", "claude"}, cfg.Stage("tests").Drivers)
}

func TestDriverOfAllStages(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), ".llamer.json")
	raw := obj{
		"version":    2,
		"driver":     "codex",
		"skillPaths": []string{"skills"},
		"stages": obj{
			"logic": obj{"drivers": []string{"claude", "codex"}},
			"docs":  obj{"task": "Docs.", "paths": []string{"src/**"}},
		},
	}

	cfg, err := parseObj(t, raw, file, nil)
	require.NoError(t, err)

	for _, s := range cfg.Stages {
		if s.Key == "logic" {
			assert.Equal(t, []string{"claude", "codex"}, s.Drivers)
		} else {
			assert.Equal(t, []string{"codex"}, s.Drivers, "stage %s", s.Key)
		}
	}
}

func TestBuiltinStageSettingsFromConfig(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), ".llamer.json")
	raw := obj{
		"version": 2,
		"driver":  "claude",
		"drivers": obj{
			"claude": obj{"levels": testLevels("claude")},
			"codex":  obj{"levels": testLevels("gpt")},
		},
		"stages": obj{
			"logic": obj{"level": 4},
			"aaa":   obj{"task": "Своё.", "drivers": []string{"claude"}},
			"docs":  obj{"task": "Документация.", "paths": []string{"docs/**"}},
		},
	}
	data, err := json.Marshal(raw)
	require.NoError(t, err)

	cfg, err := config.Parse(data, []string{"logic", "aaa", "docs"}, file, nil, file)
	require.NoError(t, err)

	assert.Equal(t, 4, cfg.Stage("logic").Level)
	assert.Equal(t, 2, cfg.Stage("quality").Level)
	assert.Equal(t, config.Level{Model: "claude-4", Effort: "effort-4"}, cfg.Levels["claude"][cfg.Stage("logic").Level-1])
	assert.Equal(t, config.Level{Model: "claude-2", Effort: "effort-2"}, cfg.Levels["claude"][cfg.Stage("quality").Level-1])
	assert.Equal(t, "gpt-1", cfg.Levels["codex"][0].Model)

	var analysisKeys []string
	for _, s := range cfg.AnalysisStages() {
		analysisKeys = append(analysisKeys, s.Key)
	}
	assert.Equal(t, []string{"logic", "quality", "comments", "tests", "aaa", "docs"}, analysisKeys)
}

func TestSkillPathsExpandEnvAndConfigDir(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tools := t.TempDir()
	raw := minimalObj(obj{"skillPaths": []string{"${TOOLS}/skills", "local"}})

	cfg, err := parseObj(t, raw, filepath.Join(dir, "review.json"), map[string]string{"TOOLS": tools})
	require.NoError(t, err)
	assert.Equal(t, []string{filepath.Join(tools, "skills"), filepath.Join(dir, "local")}, cfg.SkillPaths)
}

func TestDriverEnvExpansion(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), ".llamer.json")
	raw := minimalObj(obj{
		"drivers": obj{
			"claude": obj{
				"env": obj{
					"CLAUDE_HOME_HINT": "${TOOLS}/claude",
					"PLAIN":            "x",
					"A":                "${NOPE}",
					"B":                "${TOOLS}:${NOPE}",
				},
			},
		},
	})

	cfg, err := parseObj(t, raw, file, map[string]string{"TOOLS": "/opt/tools"})
	require.NoError(t, err)

	envMap := make(map[string]string, len(cfg.Drivers["claude"].Env))
	for _, kv := range cfg.Drivers["claude"].Env {
		envMap[kv[0]] = kv[1]
	}
	assert.Equal(t, "/opt/tools/claude", envMap["CLAUDE_HOME_HINT"])
	assert.Equal(t, "x", envMap["PLAIN"])
	assert.NotContains(t, envMap, "A")
	assert.NotContains(t, envMap, "B")
	assert.NotContains(t, envMap, "TOOLS")
}

func TestLocalConfigMergePatch(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, "review.json")
	local := filepath.Join(dir, config.LocalFile)

	base := minimalObj(obj{
		"skillPaths": []string{"../skills"},
		"allow":      []string{"rg", "git log"},
		"drivers":    obj{"codex": obj{"bin": "codex-ci", "levels": testLevels("gpt")}},
		"stages":     obj{"logic": obj{"drivers": []string{"codex"}, "level": 4}},
	})
	baseData, err := json.Marshal(base)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(file, baseData, 0o600))

	patch := `{"allow": ["rg"], "drivers": {"codex": {"bin": "codex-mine"}}, "stages": {"logic": {"drivers": null}, "tests": {"drivers": ["codex"]}}}`
	require.NoError(t, os.WriteFile(local, []byte(patch), 0o600))

	cfg, err := config.Load(file, nil)
	require.NoError(t, err)
	assert.Equal(t, file+" + "+local, cfg.Source)
	assert.Equal(t, "codex-mine", cfg.Drivers["codex"].Bin)
	assert.Equal(t, "gpt-1", cfg.Levels["codex"][0].Model)
	assert.Equal(t, []string{"claude"}, cfg.Stage("logic").Drivers)
	assert.Equal(t, 4, cfg.Stage("logic").Level)
	assert.Equal(t, []string{"codex"}, cfg.Stage("tests").Drivers)
	assert.Equal(t, []string{"rg"}, cfg.Allow)

	// Проверяется итог наложения.
	require.NoError(t, os.WriteFile(local, []byte(`{"driver": "gemini"}`), 0o600))
	_, err = config.Load(file, nil)
	var cfgErr *config.Error
	require.ErrorAs(t, err, &cfgErr)
}

func TestLadderScale(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), ".llamer.json")
	six := append(testLevels("gpt"), obj{"model": "gpt-6", "effort": "effort-6"})

	raw := minimalObj(obj{
		"drivers": obj{"claude": obj{"levels": testLevels("claude")}, "codex": obj{"levels": six}},
		"stages":  obj{"skeptic": obj{"drivers": []string{"codex"}, "level": 6}},
	})
	cfg, err := parseObj(t, raw, file, nil)
	require.NoError(t, err)
	assert.Equal(t, 5, cfg.Scale)
	assert.Equal(t, 6, cfg.Stage("skeptic").Level)

	allSix := minimalObj(obj{
		"drivers": obj{"claude": obj{"levels": append(testLevels("claude"), obj{"model": "claude-6", "effort": "effort-6"})}},
	})
	cfg, err = parseObj(t, allSix, file, nil)
	require.NoError(t, err)
	assert.Equal(t, 6, cfg.Scale)
}

func TestDriversInUse(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), ".llamer.json")

	cfg, err := parseObj(t, minimalObj(obj{"drivers": obj{"codex": obj{"bin": "codex-custom"}}}), file, nil)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"claude"}, cfg.DriversInUse())

	cfg, err = parseObj(t, minimalObj(obj{
		"stages": obj{"tests": obj{"drivers": []string{"claude", "codex"}}},
	}), file, nil)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"claude", "codex"}, cfg.DriversInUse())
}

func TestMinimalConfigSkillsInUse(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), ".llamer.json")

	cfg, err := parseObj(t, obj{"version": 2, "driver": "claude"}, file, nil)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{
		"assessing-review-scope",
		"refuting-review-findings",
		"reviewing-business-logic",
		"reviewing-code-quality",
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

func TestAntigravityDriver(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), ".llamer.json")
	raw := obj{
		"version": 2,
		"driver":  "antigravity",
		"stages":  obj{"logic": obj{"drivers": []string{"antigravity"}}},
	}

	cfg, err := parseObj(t, raw, file, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"antigravity"}, cfg.DriversInUse())
	assert.Len(t, cfg.Levels["antigravity"], 5)
	assert.Equal(t, 5, cfg.Scale)
	_, ok := cfg.Drivers["antigravity"]
	assert.True(t, ok)
}
