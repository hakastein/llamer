// Package config — конфиг проекта `.llamer.json` v3 и личный `.llamer.local.json`.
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
	"time"

	"github.com/bmatcuk/doublestar/v4"
	jsonpatch "github.com/evanphx/json-patch/v5"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/prices"
	"github.com/hakastein/smith/router"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

const (
	File = ".llamer.json"
	// LocalFile — личный конфиг рядом с конфигом проекта: накладывается на него, в репозиторий не идёт.
	LocalFile = ".llamer.local.json"
	// Assessed — уровень этапа «глубина от оценщика».
	Assessed       = 0
	defaultTimeout = 20 * time.Minute
)

// ServiceStages — служебные этапы: идут одним экземпляром.
var ServiceStages = []string{"assess", "dedupe", "skeptic", "threads"}

type builtin struct {
	key    string
	skills []string
	level  int
	title  string
	paths  []string
}

// Встроенные этапы идут всегда. Задание каждого — в его шаблоне; `title`
// встроенного разбирающего этапа — то, как его называют дедупликация и скептик.
// Скиллы — встроенные в бинарник. `paths` — маски по умолчанию.
var builtins = []builtin{
	{key: "assess", skills: []string{"assessing-review-scope"}, level: 1},
	{key: "threads", level: 1},
	{key: "logic", skills: []string{"reviewing-business-logic"}, level: Assessed, title: "the business-logic reviewer"},
	{key: "quality", skills: []string{"reviewing-code-quality"}, level: 2, title: "the code-quality reviewer"},
	{key: "comments", skills: []string{"reviewing-code-comments"}, level: 1, title: "the comments reviewer"},
	{key: "tests", skills: []string{"reviewing-unit-tests"}, level: 1, title: "the test reviewer", paths: []string{"**/tests/**"}},
	{key: "dedupe", level: 1},
	{key: "skeptic", skills: []string{"refuting-review-findings"}, level: Assessed},
}

func builtinOf(key string) *builtin {
	for i := range builtins {
		if builtins[i].key == key {
			return &builtins[i]
		}
	}
	return nil
}

// IsBuiltin — этап встроенный.
func IsBuiltin(key string) bool { return builtinOf(key) != nil }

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

// Skills — скиллы этапа: always — метод, onDemand — по выбору агента.
type Skills struct{ Always, OnDemand []string }

// Prompt — строки задания из конфига проекта; пустая строка — не задано.
type Prompt struct{ Protocol, Plan string }

// Stage — этап конфига.
type Stage struct {
	Key    string
	Title  string // у служебных этапов пусто
	Task   string // у встроенных пусто
	Driver string // имя маршрута в Graph
	Skills Skills
	Paths  []string
	Level  int // номер или Assessed
	Allow  []string
	Prompt Prompt
	// Timeout — предел одной попытки этапа.
	Timeout time.Duration
}

type Config struct {
	Source     string
	SkillPaths []string
	Allow      []string
	Driver     string // маршрут по умолчанию
	Level      int    // уровень этапа без своего уровня; 0 — не задан
	Graph      *router.Graph
	// Prices — адрес http(s) или путь справочника цен LiteLLM.
	Prices string
	Levels map[string][]Level // лестница уровней каждого листового профиля: уровень N — элемент N-1
	Stages []*Stage           // встроенные первыми, свои — в порядке конфига
	// Scale — шкала оценщика, уровни от 1 до Scale: самая короткая лестница среди
	// листьев маршрутов этапов с уровнем от оценщика, чтобы любой вердикт лёг на каждую.
	// Ступени выше шкалы на более длинной лестнице этап берёт только явным `level`.
	Scale int

	nodes     []router.Node
	leafTypes map[string]string
	factories router.Factories
}

// Stage — этап по ключу.
func (c *Config) Stage(key string) *Stage {
	for _, s := range c.Stages {
		if s.Key == key {
			return s
		}
	}
	return nil
}

// Routes — маршруты в работе (корень и этапы), без повторов, для проверки готовности.
func (c *Config) Routes() []string {
	var out []string
	if c.Driver != "" {
		out = append(out, c.Driver)
	}
	for _, s := range c.Stages {
		if !slices.Contains(out, s.Driver) {
			out = append(out, s.Driver)
		}
	}
	return out
}

// NeedsPrices — есть ли среди достижимых листьев маршрутов в работе профили, которым нужен справочник цен.
func (c *Config) NeedsPrices() bool {
	for _, route := range c.Routes() {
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
	Err       error
}

func (e *Error) Error() string { return e.Err.Error() }

func (e *Error) Unwrap() error { return e.Err }

// `allow` в схеме — слова без метасимволов оболочки: разрешение префиксное, `;` и `|` разрешили бы любую цепочку.
//
//go:embed schema.json
var schemaText []byte

var schema = mustCompile("schema.json", schemaText)

// mustCompile — встроенная схема под постоянным адресом: относительное имя
// библиотека считает от текущего каталога и с не-ASCII в его пути не находит добавленную схему.
func mustCompile(name string, text []byte) *jsonschema.Schema {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(text))
	if err != nil {
		panic(err)
	}
	c := jsonschema.NewCompiler()
	url := "file:///llamer/" + name
	if err := c.AddResource(url, doc); err != nil {
		panic(err)
	}
	return c.MustCompile(url)
}

// Проверенный схемой конфиг: nil — ключа нет.
type (
	rawConfig struct {
		SkillPaths []string                  `json:"skillPaths"`
		Allow      []string                  `json:"allow"`
		Prompt     *rawPrompt                `json:"prompt"`
		Driver     string                    `json:"driver"`
		Drivers    map[string]*rawDriverNode `json:"drivers"`
		Prices     string                    `json:"prices"`
		Timeout    string                    `json:"timeout"`
		Stages     map[string]*rawStage      `json:"stages"`
	}
	rawPrompt struct {
		Protocol *string `json:"protocol"`
		Plan     *string `json:"plan"`
	}
	rawDriverNode struct {
		Type         string            `json:"type"`
		Bin          string            `json:"bin"`
		Env          map[string]string `json:"env"`
		Levels       []Level           `json:"levels"`
		MinRemaining float64           `json:"minRemaining"`
		Candidates   []string          `json:"candidates"`
		Scope        string            `json:"scope"`
		Require      string            `json:"require"`
	}
	rawStage struct {
		Task    string     `json:"task"`
		Driver  string     `json:"driver"`
		Skills  *rawSkills `json:"skills"`
		Level   any        `json:"level"` // «assessed» или номер
		Timeout string     `json:"timeout"`
		Paths   *[]string  `json:"paths"`
		Allow   []string   `json:"allow"`
		Prompt  *rawPrompt `json:"prompt"`
	}
	rawSkills struct {
		Always   []string `json:"always"`
		OnDemand []string `json:"onDemand"`
	}
)

type reader struct{ file string }

// caught — ошибка конфига, брошенная reader.fail, становится возвращённой.
func caught(err *error) {
	if p := recover(); p != nil {
		e, ok := p.(*Error)
		if !ok {
			panic(p)
		}
		*err = e
	}
}

// validate — нарушения схемы бросаются ошибкой конфига; иная ошибка проверки возвращается как есть.
func (r reader) validate(s *jsonschema.Schema, doc any) error {
	err := s.Validate(doc)
	var invalid *jsonschema.ValidationError
	if errors.As(err, &invalid) {
		r.fail("", strings.Join(schemaError(invalid), "; "))
	}
	return err
}

func (r reader) fail(path, message string) {
	if path != "" {
		path += ": "
	}
	panic(&Error{Err: errors.New(r.file + ": " + path + message)})
}

// `${VAR}` и `~` раскрываются: каталог скиллов и каталоги входа у CI и у
// разработчика разные, а конфиг один на репозиторий.
var varRef = regexp.MustCompile(`\$\{(\w+)\}`)

func (r reader) expandVars(raw string, env map[string]string, path string) string {
	return varRef.ReplaceAllStringFunc(raw, func(m string) string {
		name := varRef.FindStringSubmatch(m)[1]
		value, ok := env[name]
		if !ok {
			r.fail(path, "переменная "+name+" не задана")
		}
		return value
	})
}

var tilde = regexp.MustCompile(`^~(/|$)`)

func (r reader) resolvePath(expanded string, env map[string]string, base, path string) string {
	if tilde.MatchString(expanded) {
		home := env["HOME"]
		if home == "" {
			r.fail(path, "переменная HOME не задана")
		}
		expanded = home + expanded[1:]
	}
	if filepath.IsAbs(expanded) {
		return filepath.Clean(expanded)
	}
	return filepath.Join(base, expanded)
}

func (r reader) expandPath(raw string, env map[string]string, base, path string) string {
	return r.resolvePath(r.expandVars(raw, env, path), env, base, path)
}

func isCompositeType(typ string) bool {
	return typ == router.Fallback || typ == router.Balance || typ == router.Parallel
}

func (r reader) driverNode(name string, raw *rawDriverNode, factories router.Factories, env map[string]string, base string) router.Node {
	path := "drivers." + name
	if !stageName.MatchString(name) {
		r.fail(path, "имя узла не подходит под "+stageName.String())
	}
	if isCompositeType(raw.Type) {
		return router.Node{
			Name:       name,
			Type:       raw.Type,
			Candidates: slices.Clone(raw.Candidates),
			Scope:      router.Scope(raw.Scope),
			Require:    router.Require(raw.Require),
		}
	}
	factory, ok := factories[raw.Type]
	if !ok {
		r.fail(path+".type", "неизвестный драйвер «"+raw.Type+"»")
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
			if _, ok := env[m[1]]; !ok && !slices.Contains(missing, m[1]) {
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
		val := r.expandVars(text, env, path+".env."+key)
		if slices.Contains(paths, key) {
			if tilde.MatchString(val) && env["HOME"] == "" {
				gaps = append(gaps, drivers.Gap{
					ID:      "config-env",
					Message: fmt.Sprintf("переменная входа %s использует ~, но HOME не задан", key),
				})
				continue
			}
			val = r.resolvePath(val, env, base, path+".env."+key)
		}
		settings.Env = append(settings.Env, [2]string{key, val})
	}
	if raw.Bin != "" {
		settings.Bin = raw.Bin
	}
	return router.Node{
		Name:         name,
		Type:         raw.Type,
		Settings:     settings,
		MinRemaining: raw.MinRemaining,
		Gaps:         gaps,
	}
}

// prompt — `prompt` этапа поверх общего, по ключам.
func prompt(raw *rawPrompt, base Prompt) Prompt {
	if raw != nil && raw.Protocol != nil {
		base.Protocol = *raw.Protocol
	}
	if raw != nil && raw.Plan != nil {
		base.Plan = *raw.Plan
	}
	return base
}

// Этап конфига поверх встроенного: встроенному добавляются скиллы, задаются
// уровень, `allow` и `prompt`, разбирающему — ещё маски; свой этап несёт задачу
// и маски путей. Встроенные скиллы этапа идут в always: убрать их конфигом нельзя.
// stageName — имя своего этапа и узла `drivers`. Не в схеме: jsonschema v6.0.3
// ставит ошибке propertyNames место последнего проверенного ключа корня.
var stageName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// timeout — длительность в записи Go («30m», «1h30m»); пустая — fallback.
func (r reader) timeout(path, text string, fallback time.Duration) time.Duration {
	if text == "" {
		return fallback
	}
	d, err := time.ParseDuration(text)
	if err != nil || d <= 0 {
		r.fail(path, "«"+text+"» не подходит: нужна положительная длительность, например 30m или 1h30m")
	}
	return d
}

func (r reader) stage(key string, raw *rawStage, base Prompt, timeout time.Duration, defaultDriver string, graph *router.Graph, levels map[string][]Level) *Stage {
	path := "stages." + key
	if !stageName.MatchString(key) {
		r.fail(path, "имя этапа не подходит под "+stageName.String())
	}
	if raw == nil {
		raw = &rawStage{}
	}
	driver := raw.Driver
	if driver == "" {
		driver = defaultDriver
	}
	leaves := graph.Leaves(driver)
	if len(leaves) == 0 {
		r.fail(path+".driver", "драйвер «"+driver+"» не объявлен в drivers")
	}
	if slices.Contains(ServiceStages, key) {
		if _, _, ok := graph.Branches(driver); ok {
			if raw.Driver == "" {
				r.fail(path+".driver", "служебный этап не может идти на parallel-маршруте «"+driver+"» из корневого driver, задайте этапу свой driver")
			}
			r.fail(path+".driver", "служебный этап не может идти на parallel-маршруте «"+driver+"»")
		}
	}
	s := &Stage{Key: key, Title: "the " + key + " stage", Task: raw.Task, Driver: driver, Paths: []string{},
		Level: Assessed, Allow: raw.Allow, Prompt: prompt(raw.Prompt, base),
		Timeout: r.timeout(path+".timeout", raw.Timeout, timeout)}
	if s.Allow == nil {
		s.Allow = []string{}
	}
	var skills []string
	if b := builtinOf(key); b != nil {
		s.Title, s.Level, skills = b.title, b.level, b.skills
		if b.paths != nil {
			s.Paths = b.paths
		}
	}
	top := len(levels[leaves[0]])
	for _, leaf := range leaves[1:] {
		top = min(top, len(levels[leaf]))
	}
	switch level := raw.Level.(type) {
	case float64:
		s.Level = int(level)
		if s.Level < 1 || s.Level > top {
			r.fail(path+".level", levelChoices(key, top))
		}
	case string:
		if level != "assessed" || !assessable(key) {
			r.fail(path+".level", levelChoices(key, top))
		}
		s.Level = Assessed
	}
	if s.Level > top {
		r.fail(path+".level", fmt.Sprintf("встроенный уровень %d выше последнего уровня драйвера: %s", s.Level, levelChoices(key, top)))
	}
	if raw.Paths != nil {
		s.Paths = *raw.Paths
	}
	for i, mask := range s.Paths {
		if !doublestar.ValidatePattern(strings.TrimPrefix(mask, "!")) {
			r.fail(fmt.Sprintf("%s.paths[%d]", path, i), "маска «"+mask+"» не разбирается")
		}
	}
	var own rawSkills
	if raw.Skills != nil {
		own = *raw.Skills
	}
	s.Skills = Skills{Always: []string{}, OnDemand: own.OnDemand}
	for _, name := range append(skills, own.Always...) {
		if !slices.Contains(s.Skills.Always, name) {
			s.Skills.Always = append(s.Skills.Always, name)
		}
	}
	var both []string
	for _, name := range s.Skills.Always {
		if slices.Contains(s.Skills.OnDemand, name) {
			both = append(both, name)
		}
	}
	if len(both) > 0 {
		r.fail(path+".skills", "скилл в обоих списках, always и onDemand: "+strings.Join(both, ", "))
	}
	return s
}

// assessable — этап может идти на уровне оценщика: оценка и треды идут до вердикта.
func assessable(key string) bool { return key != "assess" && key != "threads" }

// levelChoices — допустимые уровни этапа: номера до верха самой короткой лестницы листьев его маршрута.
func levelChoices(key string, top int) string {
	numbers := "1"
	if top > 1 {
		numbers = fmt.Sprintf("1–%d", top)
	}
	if assessable(key) {
		return "одно из assessed, " + numbers
	}
	return "одно из " + numbers
}

// scale — шкала оценщика: самая короткая лестница среди листьев маршрутов этапов на
// его уровне; нет таких этапов — среди листьев маршрутов всех этапов.
func scale(stages []*Stage, graph *router.Graph, levels map[string][]Level) int {
	shortest := func(assessedOnly bool) int {
		top := 0
		for _, s := range stages {
			if assessedOnly && s.Level != Assessed {
				continue
			}
			for _, leaf := range graph.Leaves(s.Driver) {
				if top == 0 || len(levels[leaf]) < top {
					top = len(levels[leaf])
				}
			}
		}
		return top
	}
	if top := shortest(true); top > 0 {
		return top
	}
	return shortest(false)
}

// typeNames — типы JSON так, как их называет текст ошибки.
var typeNames = map[string]string{"object": "объектом", "array": "списком", "string": "строкой", "integer": "целым числом",
	"number": "числом", "boolean": "true или false", "null": "null"}

// schemaError — нарушения схемы через «; »: место в записи `stages.docs.driver` и что не так.
// Тексты библиотеки английские и говорят на языке схемы, а читает их тот, кто правит конфиг.
func schemaError(e *jsonschema.ValidationError) []string {
	var at strings.Builder
	for _, seg := range e.InstanceLocation {
		// shortcut: цифровой ключ объекта тоже станет [n] — таких ключей в схеме нет.
		if _, err := strconv.Atoi(seg); err == nil {
			at.WriteString("[" + seg + "]")
		} else {
			if at.Len() > 0 {
				at.WriteString(".")
			}
			at.WriteString(seg)
		}
	}
	path := at.String()
	if path != "" {
		path += ": "
	}
	var message string
	switch k := e.ErrorKind.(type) {
	case *kind.AdditionalProperties:
		message = "неизвестные ключи: " + strings.Join(k.Properties, ", ")
	case *kind.Required:
		message = "нет ключей: " + strings.Join(k.Missing, ", ")
	case *kind.Type:
		want := make([]string, len(k.Want))
		for i, w := range k.Want {
			want[i] = typeNames[w]
		}
		message = "должен быть " + strings.Join(want, " или ")
	case *kind.Const:
		message = fmt.Sprintf("поддерживается %v", k.Want)
	case *kind.Enum:
		want := make([]string, len(k.Want))
		for i, w := range k.Want {
			want[i] = fmt.Sprint(w)
		}
		message = "одно из " + strings.Join(want, ", ")
	case *kind.MinItems:
		message = fmt.Sprintf("в списке не меньше %d", k.Want)
	case *kind.MaxItems:
		message = fmt.Sprintf("в списке не больше %d", k.Want)
	case *kind.UniqueItems:
		message = fmt.Sprintf("элементы %d и %d повторяются", k.Duplicates[0], k.Duplicates[1])
	case *kind.Minimum:
		message = fmt.Sprintf("не меньше %v", k.Want)
	case *kind.Maximum:
		message = fmt.Sprintf("не больше %v", k.Want)
	case *kind.Pattern:
		message = "«" + k.Got + "» не подходит"
		if k.Want == `\S` {
			message = "должен быть непустой строкой"
		}
	default:
		var out []string
		for _, c := range e.Causes {
			out = append(out, schemaError(c)...)
		}
		if len(out) > 0 {
			return out
		}
		message = e.Error()
	}
	return []string{path + message}
}

// Parse — конфиг проекта. Каждый ключ проверяется до запуска, неизвестный ключ — ошибка.
// order — ключи `stages` в порядке файла: свои этапы идут в нём.
func Parse(data []byte, order []string, file string, factories router.Factories, env map[string]string, source string) (config *Config, err error) {
	defer caught(&err)
	r := reader{source}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return nil, &Error{Err: fmt.Errorf("%s: не читается как JSON (%s)", source, err)}
	}
	if err := r.validate(schema, doc); err != nil {
		return nil, err
	}
	var raw rawConfig
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	if _, ok := raw.Drivers[raw.Driver]; !ok {
		r.fail("driver", "драйвер «"+raw.Driver+"» не объявлен в drivers")
	}
	for _, key := range slices.Sorted(maps.Keys(raw.Stages)) {
		st := raw.Stages[key]
		if st != nil && st.Driver != "" {
			if _, ok := raw.Drivers[st.Driver]; !ok {
				r.fail("stages."+key+".driver", "драйвер «"+st.Driver+"» не объявлен в drivers")
			}
		}
	}

	dir := filepath.Dir(file)
	names := slices.Sorted(maps.Keys(raw.Drivers))
	nodes := make([]router.Node, 0, len(names))
	levels := map[string][]Level{}
	leafTypes := map[string]string{}
	for _, name := range names {
		rawNode := raw.Drivers[name]
		node := r.driverNode(name, rawNode, factories, env, dir)
		nodes = append(nodes, node)
		if !isCompositeType(rawNode.Type) {
			leafTypes[name] = rawNode.Type
			levels[name] = defaultLevels[rawNode.Type]
			if rawNode.Levels != nil {
				levels[name] = rawNode.Levels
			}
		}
	}
	graph, err := router.Compile(nodes, factories)
	if err != nil {
		r.fail("drivers", err.Error())
	}

	base := prompt(raw.Prompt, Prompt{})
	timeout := r.timeout("timeout", raw.Timeout, defaultTimeout)
	var keys []string
	for _, b := range builtins {
		keys = append(keys, b.key)
	}
	// Ключи, которых нет в order, — только у объекта не из файла; они идут по алфавиту.
	for _, k := range append(order, slices.Sorted(maps.Keys(raw.Stages))...) {
		if _, ok := raw.Stages[k]; ok && !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	var stages []*Stage
	for _, key := range keys {
		stages = append(stages, r.stage(key, raw.Stages[key], base, timeout, raw.Driver, graph, levels))
	}
	skillPaths := make([]string, len(raw.SkillPaths))
	for i, p := range raw.SkillPaths {
		skillPaths[i] = r.expandPath(p, env, dir, fmt.Sprintf("skillPaths[%d]", i))
	}
	if raw.Allow == nil {
		raw.Allow = []string{}
	}
	priceSource := prices.LiteLLM
	if raw.Prices != "" {
		priceSource = r.expandVars(raw.Prices, env, "prices")
		if !strings.HasPrefix(priceSource, "https://") && !strings.HasPrefix(priceSource, "http://") {
			priceSource = r.expandPath(raw.Prices, env, dir, "prices")
		}
	}
	return &Config{
		Source:     source,
		SkillPaths: skillPaths,
		Allow:      raw.Allow,
		Driver:     raw.Driver,
		Graph:      graph,
		Prices:     priceSource,
		Levels:     levels,
		Stages:     stages,
		Scale:      scale(stages, graph, levels),
		nodes:      nodes,
		leafTypes:  leafTypes,
		factories:  maps.Clone(factories),
	}, nil
}

// stageOrder — ключи объекта `stages` в порядке текста: карта JSON его теряет.
func stageOrder(data []byte) []string {
	var root struct {
		Stages json.RawMessage `json:"stages"`
	}
	if json.Unmarshal(data, &root) != nil || len(root.Stages) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(root.Stages))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil
	}
	var keys []string
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return keys
		}
		keys = append(keys, t.(string))
		var skip json.RawMessage
		if dec.Decode(&skip) != nil {
			return keys
		}
	}
	return keys
}

// ErrVersion — версия конфига не поддерживается.
var ErrVersion = errors.New("версия конфига не поддерживается: переход описан в docs/migration-v4.md")

// UnsetError — значение ссылается на переменную окружения, которой нет.
type UnsetError struct{ Name string }

func (e *UnsetError) Error() string { return "" }

// Env раскрывает значения конфига.
type Env struct {
	Vars map[string]string
	Dir  string // каталог конфига, от него считаются относительные пути
}

// Expand подставляет ${VAR}.
func (e Env) Expand(text string) (string, error) { return "", nil }

// Path раскрывает ${VAR} и ~ и возвращает полный путь.
func (e Env) Path(text string) (string, error) { return "", nil }

// Prices — адрес http(s) или полный путь справочника цен; пусто — справочник LiteLLM.
func (e Env) Prices(source string) (string, error) { return "", nil }

type Profile struct {
	Type         string
	Settings     drivers.Settings
	MinRemaining float64
	Levels       []Level
	Gaps         []drivers.Gap
}

func ParseProfile(data []byte, factories router.Factories, env Env) (*Profile, error) {
	return &Profile{}, nil
}

type Route struct {
	Type       string
	Candidates []string
	Scope      router.Scope
}

func ParseRoute(data []byte) (*Route, error) { return &Route{}, nil }

// Merge накладывает личный конфиг на конфиг проекта.
func Merge(project, local []byte) ([]byte, error) { return nil, nil }

func readJSON(file string) ([]byte, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, &Error{Err: fmt.Errorf("%s: не читается (%s)", file, err)}
	}
	if !json.Valid(data) {
		var v any
		return nil, &Error{Err: fmt.Errorf("%s: не читается как JSON (%s)", file, json.Unmarshal(data, &v))}
	}
	return data, nil
}

// mergeLocal накладывает patch на data по JSON Merge Patch (RFC 7396), но узел
// `drivers.<имя>` с ключом `type` в patch заменяет прежний узел целиком.
func mergeLocal(data, patch []byte) ([]byte, error) {
	var baseObj, patchObj map[string]any
	if json.Unmarshal(data, &baseObj) == nil && json.Unmarshal(patch, &patchObj) == nil {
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
				if data, err = json.Marshal(baseObj); err != nil {
					return nil, err
				}
			}
		}
	}
	return jsonpatch.MergePatch(data, patch)
}

// Load — конфиг проекта с наложенным `.llamer.local.json` из того же каталога; проверяется итог.
func Load(file string, factories router.Factories, env map[string]string) (*Config, error) {
	if _, err := os.Stat(file); err != nil {
		return nil, &Error{Err: errors.New("конфиг " + file + " не найден: создайте " + File + " в корне проекта или передайте --config")}
	}
	local := filepath.Join(filepath.Dir(file), LocalFile)
	data, err := readJSON(file)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(local); err != nil {
		return Parse(data, stageOrder(data), file, factories, env, file)
	}
	patch, err := readJSON(local)
	if err != nil {
		return nil, err
	}
	merged, err := mergeLocal(data, patch)
	if err != nil {
		return nil, &Error{Err: fmt.Errorf("%s + %s: не накладывается (%s)", file, local, err)}
	}
	return Parse(merged, append(stageOrder(data), stageOrder(patch)...), file, factories, env, file+" + "+local)
}

// AnalysisStages — разбирающие этапы: все, кроме служебных, встроенные первыми.
func (c *Config) AnalysisStages() []*Stage {
	var out []*Stage
	for _, s := range c.Stages {
		if !slices.Contains(ServiceStages, s.Key) {
			out = append(out, s)
		}
	}
	return out
}

// InstanceName — имя экземпляра этапа: `<ключ>·<ветка>` на parallel-маршруте, иначе ключ этапа.
func (c *Config) InstanceName(stage *Stage, branch string) string {
	if _, _, ok := c.Graph.Branches(stage.Driver); ok {
		return stage.Key + "·" + branch
	}
	return stage.Key
}

// SkillsInUse — скиллы всех этапов конфига, обоих списков.
func (c *Config) SkillsInUse() []string {
	var out []string
	for _, s := range c.Stages {
		for _, name := range append(slices.Clone(s.Skills.Always), s.Skills.OnDemand...) {
			if !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	return out
}
