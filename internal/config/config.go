// Package config — конфиг проекта `.llamer.json` v4 и личный `.llamer.local.json`.
package config

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	jsonpatch "github.com/evanphx/json-patch/v5"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/prices"
	"github.com/hakastein/smith/router"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

const (
	File    = ".llamer.json"
	version = 4
	// localFile — личный конфиг рядом с конфигом проекта: накладывается на него, в репозиторий не идёт.
	localFile = ".llamer.local.json"
)

// Level — модель и усилие одного уровня лестницы профиля.
type Level struct {
	Model  string `json:"model"`
	Effort string `json:"effort"`
}

// defaultLevels — лестницы профилей по типу драйвера, пока `drivers.<имя>.levels` их не заменил.
var defaultLevels = map[string][]Level{
	"claude": {
		{Model: "claude-sonnet-5-5", Effort: "medium"},
		{Model: "claude-sonnet-5-5", Effort: "high"},
		{Model: "claude-opus-5-5", Effort: "low"},
		{Model: "claude-opus-5-5", Effort: "medium"},
		{Model: "claude-opus-5-5", Effort: "high"},
	},
	"codex": {
		{Model: "gpt-6.2-sol", Effort: "medium"},
		{Model: "gpt-6.2-sol", Effort: "high"},
		{Model: "gpt-6.2-sol", Effort: "xhigh"},
		{Model: "gpt-6.2-sol", Effort: "max"},
		{Model: "gpt-6.2-sol", Effort: "ultra"},
	},
	"antigravity": {
		{Model: "gemini-4-neon", Effort: "medium"},
		{Model: "gemini-4-neon", Effort: "high"},
		{Model: "gemini-4-neon", Effort: "xhigh"},
		{Model: "gemini-4-carbon", Effort: "medium"},
		{Model: "gemini-4-carbon", Effort: "high"},
	},
}

// Незаданная `${VAR}` в переменной входа даёт пробел профиля `config-env`.
var loginVars = map[string][]string{
	"claude":      {"CLAUDE_CONFIG_DIR", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"},
	"codex":       {"CODEX_HOME", "CODEX_API_KEY", "OPENAI_API_KEY"},
	"antigravity": {"HOME"},
}

// pathVars — переменные каталога входа драйвера по его типу: в них раскрываются `~` и относительный путь от конфига.
var pathVars = map[string][]string{
	"claude":      {"CLAUDE_CONFIG_DIR"},
	"codex":       {"CODEX_HOME"},
	"antigravity": {"HOME"},
}

type Config struct {
	Source     string
	SkillPaths []string
	Driver     string // маршрут по умолчанию
	Level      int    // уровень этапа без своего уровня; 0 — не задан
	Graph      *router.Graph
	// Prices — адрес http(s) или путь справочника цен LiteLLM.
	Prices string
	Levels map[string][]Level // лестница уровней каждого листового профиля: уровень N — элемент N-1

	nodes     []router.Node
	leafTypes map[string]string
	factories router.Factories
}

// NeedsPrices — есть ли среди достижимых листьев маршрутов routes профили, которым нужен справочник цен.
func (c *Config) NeedsPrices(routes []string) bool {
	for _, route := range routes {
		for _, leaf := range c.Graph.Leaves(route) {
			if c.leafTypes[leaf] != "claude" {
				return true
			}
		}
	}
	return false
}

// WithPrices — граф конфига со справочником цен в настройках всех листьев.
func (c *Config) WithPrices(catalog prices.Catalog) (*router.Graph, error) {
	if catalog == nil {
		return c.Graph, nil
	}
	nodes := slices.Clone(c.nodes)
	for i := range nodes {
		if _, isLeaf := c.leafTypes[nodes[i].Name]; isLeaf {
			nodes[i].Settings.Prices = catalog
		}
	}
	return router.Compile(nodes, c.factories)
}

// Error — конфиг не годится. Key — ключ с ошибкой: «drivers.main.levels»; пуст, когда негоден весь файл.
type Error struct {
	File, Key string
	err       error
}

func (e *Error) Error() string {
	var parts []string
	if e.File != "" {
		parts = append(parts, e.File)
	}
	if e.Key != "" {
		parts = append(parts, e.Key)
	}
	parts = append(parts, e.err.Error())
	return strings.Join(parts, ": ")
}

func (e *Error) Unwrap() error { return e.err }

//go:embed schema.json
var schemaText []byte

const schemaURL = "file:///llamer/schema.json"

var (
	rootSchema, profileSchema, routeSchema = compileSchemas()
)

// compileSchemas — встроенные схемы под постоянным адресом: относительное имя
// библиотека считает от текущего каталога и с не-ASCII в его пути не находит добавленную схему.
func compileSchemas() (root, profile, route *jsonschema.Schema) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schemaText))
	if err != nil {
		panic(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource(schemaURL, doc); err != nil {
		panic(err)
	}
	return c.MustCompile(schemaURL),
		c.MustCompile(schemaURL + "#/$defs/leafDriver"),
		c.MustCompile(schemaURL + "#/$defs/compositeDriver")
}

// Env раскрывает значения конфига. Ссылка на переменную, которой нет, — ошибка с её именем.
type Env struct {
	Vars map[string]string
	Dir  string // каталог конфига, от него считаются относительные пути
}

// `${VAR}` и `~` раскрываются: каталог скиллов и каталоги входа у CI и у
// разработчика разные, а конфиг один на репозиторий.
var (
	varRef = regexp.MustCompile(`\$\{(\w+)\}`)
	tilde  = regexp.MustCompile(`^~(/|$)`)
)

func (e Env) expandVars(raw string) (string, error) {
	var missing string
	expanded := varRef.ReplaceAllStringFunc(raw, func(m string) string {
		if missing != "" {
			return m
		}
		name := varRef.FindStringSubmatch(m)[1]
		value, ok := e.Vars[name]
		if !ok {
			missing = name
			return m
		}
		return value
	})
	if missing != "" {
		return "", fmt.Errorf("переменная %s не задана", missing)
	}
	return expanded, nil
}

func (e Env) resolvePath(expanded string) (string, error) {
	if tilde.MatchString(expanded) {
		home := e.Vars["HOME"]
		if home == "" {
			return "", errors.New("переменная HOME не задана")
		}
		expanded = home + expanded[1:]
	}
	if filepath.IsAbs(expanded) {
		return filepath.Clean(expanded), nil
	}
	return filepath.Join(e.Dir, expanded), nil
}

// Path раскрывает ${VAR} и ~ и возвращает полный путь.
func (e Env) Path(text string) (string, error) {
	expanded, err := e.expandVars(text)
	if err != nil {
		return "", err
	}
	return e.resolvePath(expanded)
}

// Prices — адрес http(s) или полный путь справочника цен; пусто — справочник LiteLLM.
func (e Env) Prices(source string) (string, error) {
	if source == "" {
		return prices.LiteLLM, nil
	}
	expanded, err := e.expandVars(source)
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(expanded, "https://") || strings.HasPrefix(expanded, "http://") {
		return expanded, nil
	}
	return e.resolvePath(expanded)
}

// Profile — разобранный листовой профиль драйвера.
type Profile struct {
	Type         string
	Settings     drivers.Settings
	MinRemaining float64
	Levels       []Level
	Gaps         []drivers.Gap
}

type rawProfile struct {
	Type         string            `json:"type"`
	Bin          string            `json:"bin"`
	Env          map[string]string `json:"env"`
	Levels       []Level           `json:"levels"`
	MinRemaining float64           `json:"minRemaining"`
}

func ParseProfile(data []byte, factories router.Factories, env Env) (*Profile, error) {
	if err := validateSchema(profileSchema, data); err != nil {
		return nil, err
	}
	var raw rawProfile
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, &Error{err: fmt.Errorf("не читается как JSON: %w", err)}
	}
	factory, ok := factories[raw.Type]
	if !ok {
		return nil, &Error{Key: "type", err: fmt.Errorf("неизвестный драйвер «%s»", raw.Type)}
	}
	settings := factory.Defaults
	settings.Env = slices.Clone(settings.Env)
	var gaps []drivers.Gap
	login := loginVars[raw.Type]
	paths := pathVars[raw.Type]
	for _, key := range slices.Sorted(maps.Keys(raw.Env)) {
		text := raw.Env[key]
		var missing []string
		for _, m := range varRef.FindAllStringSubmatch(text, -1) {
			if _, ok := env.Vars[m[1]]; !ok && !slices.Contains(missing, m[1]) {
				missing = append(missing, m[1])
			}
		}
		if len(missing) > 0 {
			if slices.Contains(login, key) {
				gaps = append(gaps, drivers.Gap{
					ID:      "config-env",
					Message: fmt.Sprintf("переменная входа %s требует не заданную %s", key, strings.Join(missing, ", ")),
				})
			}
			continue
		}
		val, err := env.expandVars(text)
		if err != nil {
			return nil, &Error{Key: "env." + key, err: err}
		}
		if slices.Contains(paths, key) {
			if tilde.MatchString(val) && env.Vars["HOME"] == "" {
				gaps = append(gaps, drivers.Gap{
					ID:      "config-env",
					Message: fmt.Sprintf("переменная входа %s использует ~, но HOME не задан", key),
				})
				continue
			}
			val, err = env.resolvePath(val)
			if err != nil {
				return nil, &Error{Key: "env." + key, err: err}
			}
		}
		settings.Env = append(settings.Env, [2]string{key, val})
	}
	if raw.Bin != "" {
		settings.Bin = raw.Bin
	}
	levels := raw.Levels
	if len(levels) == 0 {
		levels = slices.Clone(defaultLevels[raw.Type])
	}
	return &Profile{
		Type:         raw.Type,
		Settings:     settings,
		MinRemaining: raw.MinRemaining,
		Levels:       levels,
		Gaps:         gaps,
	}, nil
}

// Route — разобранный композитный маршрут драйверов.
type Route struct {
	Type       string
	Candidates []string
	Scope      router.Scope
}

type rawRoute struct {
	Type       string   `json:"type"`
	Candidates []string `json:"candidates"`
	Scope      string   `json:"scope"`
}

func ParseRoute(data []byte) (*Route, error) {
	if err := validateSchema(routeSchema, data); err != nil {
		return nil, err
	}
	var raw rawRoute
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, &Error{err: fmt.Errorf("не читается как JSON: %w", err)}
	}
	return &Route{
		Type:       raw.Type,
		Candidates: slices.Clone(raw.Candidates),
		Scope:      router.Scope(raw.Scope),
	}, nil
}

// Merge накладывает личный конфиг на конфиг проекта по JSON Merge Patch (RFC 7396),
// но узел `drivers.<имя>` с ключом `type` в local заменяет прежний узел целиком.
func Merge(project, local []byte) ([]byte, error) {
	var baseObj, patchObj map[string]any
	if err := json.Unmarshal(project, &baseObj); err != nil {
		return nil, fmt.Errorf("не читается как JSON: %w", err)
	}
	if err := json.Unmarshal(local, &patchObj); err != nil {
		return nil, fmt.Errorf("не читается как JSON: %w", err)
	}
	baseDrivers, baseOK := baseObj["drivers"].(map[string]any)
	patchDrivers, patchOK := patchObj["drivers"].(map[string]any)
	if baseOK && patchOK {
		replaced := false
		for name, val := range patchDrivers {
			if node, ok := val.(map[string]any); ok {
				if _, hasType := node["type"]; hasType {
					if _, exists := baseDrivers[name]; exists {
						delete(baseDrivers, name)
						replaced = true
					}
				}
			}
		}
		if replaced {
			var err error
			if project, err = json.Marshal(baseObj); err != nil {
				return nil, err
			}
		}
	}
	return jsonpatch.MergePatch(project, local)
}

var nodeName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

type rawConfig struct {
	Version    int                        `json:"version"`
	Driver     string                     `json:"driver"`
	Drivers    map[string]json.RawMessage `json:"drivers"`
	Level      int                        `json:"level"`
	SkillPaths []string                   `json:"skillPaths"`
	Prices     string                     `json:"prices"`
}

func checkVersion(data []byte, file string) error {
	var obj map[string]any
	if err := json.Unmarshal(data, &obj); err != nil {
		return &Error{File: file, err: fmt.Errorf("не читается как JSON: %w", err)}
	}
	raw, ok := obj["version"]
	if !ok {
		return nil
	}
	if v, isNum := raw.(float64); !isNum || v != version {
		return &Error{
			File: file,
			Key:  "version",
			err:  fmt.Errorf("поддерживается версия конфига %d (пришла %v); описание перехода — docs/migration-v4.md", version, raw),
		}
	}
	return nil
}

func readJSON(file string) ([]byte, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, &Error{File: file, err: fmt.Errorf("не читается: %w", err)}
	}
	if !json.Valid(data) {
		var v any
		return nil, &Error{File: file, err: fmt.Errorf("не читается как JSON: %w", json.Unmarshal(data, &v))}
	}
	return data, nil
}

func isRouteType(typ string) bool {
	return typ == router.Fallback || typ == router.Balance
}

// Load — конфиг проекта с наложенным `.llamer.local.json` из того же каталога; проверяется итог.
func Load(file string, factories router.Factories, vars map[string]string) (*Config, error) {
	if _, err := os.Stat(file); err != nil {
		return nil, &Error{File: file, err: errors.New("конфиг не найден: создайте " + File + " в корне проекта или передайте --config")}
	}
	data, err := readJSON(file)
	if err != nil {
		return nil, err
	}
	if err := checkVersion(data, file); err != nil {
		return nil, err
	}
	source := file
	local := filepath.Join(filepath.Dir(file), localFile)
	if _, err := os.Stat(local); err == nil {
		patch, err := readJSON(local)
		if err != nil {
			return nil, err
		}
		if err := checkVersion(patch, local); err != nil {
			return nil, err
		}
		data, err = Merge(data, patch)
		if err != nil {
			return nil, &Error{File: file + " + " + local, err: fmt.Errorf("не накладывается: %w", err)}
		}
		source = file + " + " + local
	}
	if err := validateSchema(rootSchema, data); err != nil {
		return nil, prefixErrors(err, source, "")
	}
	var raw rawConfig
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, &Error{File: source, err: fmt.Errorf("не читается как JSON: %w", err)}
	}
	env := Env{Vars: vars, Dir: filepath.Dir(file)}
	names := slices.Sorted(maps.Keys(raw.Drivers))
	nodes := make([]router.Node, 0, len(names))
	levels := map[string][]Level{}
	leafTypes := map[string]string{}
	var errs []error
	for _, name := range names {
		key := "drivers." + name
		if !nodeName.MatchString(name) {
			errs = append(errs, &Error{File: source, Key: key, err: errors.New("имя узла не подходит под " + nodeName.String())})
			continue
		}
		rawNode := raw.Drivers[name]
		var head struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(rawNode, &head)
		if isRouteType(head.Type) {
			route, err := ParseRoute(rawNode)
			if err != nil {
				errs = append(errs, prefixErrors(err, source, key))
				continue
			}
			nodes = append(nodes, router.Node{
				Name:       name,
				Type:       route.Type,
				Candidates: route.Candidates,
				Scope:      route.Scope,
			})
			continue
		}
		profile, err := ParseProfile(rawNode, factories, env)
		if err != nil {
			errs = append(errs, prefixErrors(err, source, key))
			continue
		}
		nodes = append(nodes, router.Node{
			Name:         name,
			Type:         profile.Type,
			Settings:     profile.Settings,
			MinRemaining: profile.MinRemaining,
			Gaps:         profile.Gaps,
		})
		levels[name] = profile.Levels
		leafTypes[name] = profile.Type
	}
	if _, ok := raw.Drivers[raw.Driver]; !ok {
		errs = append(errs, &Error{File: source, Key: "driver", err: fmt.Errorf("драйвер «%s» не объявлен в drivers", raw.Driver)})
	}
	for _, node := range nodes {
		if !isRouteType(node.Type) {
			continue
		}
		for i, cand := range node.Candidates {
			if _, ok := raw.Drivers[cand]; !ok {
				errs = append(errs, &Error{
					File: source,
					Key:  fmt.Sprintf("drivers.%s.candidates[%d]", node.Name, i),
					err:  fmt.Errorf("кандидат «%s» не объявлен в drivers", cand),
				})
			}
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	graph, err := router.Compile(nodes, factories)
	if err != nil {
		return nil, &Error{File: source, Key: "drivers", err: err}
	}
	skillPaths := make([]string, len(raw.SkillPaths))
	for i, p := range raw.SkillPaths {
		expanded, err := env.Path(p)
		if err != nil {
			return nil, &Error{File: source, Key: fmt.Sprintf("skillPaths[%d]", i), err: err}
		}
		skillPaths[i] = expanded
	}
	priceSource, err := env.Prices(raw.Prices)
	if err != nil {
		return nil, &Error{File: source, Key: "prices", err: err}
	}
	return &Config{
		Source:     source,
		SkillPaths: skillPaths,
		Driver:     raw.Driver,
		Level:      raw.Level,
		Graph:      graph,
		Prices:     priceSource,
		Levels:     levels,
		nodes:      nodes,
		leafTypes:  leafTypes,
		factories:  maps.Clone(factories),
	}, nil
}

func validateSchema(s *jsonschema.Schema, data []byte) error {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return &Error{err: fmt.Errorf("не читается как JSON: %w", err)}
	}
	err = s.Validate(doc)
	if err == nil {
		return nil
	}
	var invalid *jsonschema.ValidationError
	if errors.As(err, &invalid) {
		return errors.Join(schemaErrors(invalid)...)
	}
	return err
}

func joinKey(base, part string) string {
	if base == "" {
		return part
	}
	if part == "" {
		return base
	}
	if strings.HasPrefix(part, "[") {
		return base + part
	}
	return base + "." + part
}

func locationKey(loc []string) string {
	var at strings.Builder
	for _, seg := range loc {
		if _, err := strconv.Atoi(seg); err == nil {
			at.WriteString("[" + seg + "]")
		} else {
			if at.Len() > 0 {
				at.WriteString(".")
			}
			at.WriteString(seg)
		}
	}
	return at.String()
}

// typeNames — типы JSON так, как их называет текст ошибки.
var typeNames = map[string]string{
	"object": "объектом", "array": "списком", "string": "строкой", "integer": "целым числом",
	"number": "числом", "boolean": "true или false", "null": "null",
}

// schemaErrors — нарушения схемы списком *Error с путём к ключу.
func schemaErrors(e *jsonschema.ValidationError) []error {
	base := locationKey(e.InstanceLocation)
	switch k := e.ErrorKind.(type) {
	case *kind.AdditionalProperties:
		out := make([]error, 0, len(k.Properties))
		for _, prop := range k.Properties {
			out = append(out, &Error{Key: joinKey(base, prop), err: fmt.Errorf("неизвестный ключ «%s»", prop)})
		}
		return out
	case *kind.Required:
		out := make([]error, 0, len(k.Missing))
		for _, prop := range k.Missing {
			out = append(out, &Error{Key: joinKey(base, prop), err: fmt.Errorf("обязательный ключ «%s» не задан", prop)})
		}
		return out
	case *kind.Type:
		want := make([]string, len(k.Want))
		for i, w := range k.Want {
			want[i] = typeNames[w]
		}
		return []error{&Error{Key: base, err: errors.New("должен быть " + strings.Join(want, " или "))}}
	case *kind.Const:
		return []error{&Error{Key: base, err: fmt.Errorf("поддерживается %v", k.Want)}}
	case *kind.Enum:
		want := make([]string, len(k.Want))
		for i, w := range k.Want {
			want[i] = fmt.Sprint(w)
		}
		return []error{&Error{Key: base, err: errors.New("одно из " + strings.Join(want, ", "))}}
	case *kind.MinItems:
		return []error{&Error{Key: base, err: fmt.Errorf("в списке не меньше %d", k.Want)}}
	case *kind.MaxItems:
		return []error{&Error{Key: base, err: fmt.Errorf("в списке не больше %d", k.Want)}}
	case *kind.UniqueItems:
		return []error{&Error{Key: base, err: fmt.Errorf("элементы %d и %d повторяются", k.Duplicates[0], k.Duplicates[1])}}
	case *kind.Minimum:
		return []error{&Error{Key: base, err: fmt.Errorf("не меньше %v", k.Want)}}
	case *kind.Maximum:
		return []error{&Error{Key: base, err: fmt.Errorf("не больше %v", k.Want)}}
	case *kind.Pattern:
		msg := "«" + k.Got + "» не подходит"
		if k.Want == `\S` {
			msg = "должен быть непустой строкой"
		}
		return []error{&Error{Key: base, err: errors.New(msg)}}
	default:
		var out []error
		for _, c := range e.Causes {
			out = append(out, schemaErrors(c)...)
		}
		if len(out) > 0 {
			return out
		}
		return []error{&Error{Key: base, err: errors.New(e.Error())}}
	}
}

func prefixErrors(err error, file, prefix string) error {
	if err == nil {
		return nil
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		list := joined.Unwrap()
		out := make([]error, len(list))
		for i, item := range list {
			out[i] = prefixErrors(item, file, prefix)
		}
		return errors.Join(out...)
	}
	var ce *Error
	if errors.As(err, &ce) {
		return &Error{File: file, Key: joinKey(prefix, ce.Key), err: ce.err}
	}
	return &Error{File: file, Key: prefix, err: err}
}
