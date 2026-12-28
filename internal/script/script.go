// Package script исполняет скрипт процесса ревью: SDK, перевод вызовов в workflow и ошибок обратно в строки скрипта.
package script

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hakastein/cliche"
	"github.com/hakastein/llamer/internal/domain"
	"github.com/hakastein/llamer/internal/harness"
	"github.com/hakastein/llamer/internal/materials"
	"github.com/hakastein/llamer/internal/workflow"
)

const (
	sourceName  = ".llamer/workflows"
	entryFile   = "__entry.js"
	scriptFile  = "review.js"
	loadTimeout = 5 * time.Second
)

//go:embed sdk/*.js
var sdkFiles embed.FS

// Error — ошибка скрипта или ошибка LLaMer на его вызов. File — путь от каталога скрипта; пуст, если место неизвестно.
type Error struct {
	File string
	Line int
	err  error
}

func (e *Error) Error() string {
	place := sourceName
	if e.File != "" {
		place += ":" + e.File
	}
	if e.Line > 0 {
		place += fmt.Sprintf(":%d", e.Line)
	}
	return place + ": " + e.err.Error()
}

func (e *Error) Unwrap() error { return e.err }

// Script — загруженный скрипт. Workflow — проверенные объявления.
type Script struct {
	Workflow *workflow.Workflow

	ctx    context.Context
	cancel context.CancelCauseFunc
	root   *os.Root
	gate   *cliche.Promise
	done   chan struct{}
	runErr error

	mu       sync.Mutex
	review   *workflow.Review
	mat      *materials.Materials
	fatalErr error
	closed   sync.Once
}

type entryFS struct {
	root fs.FS
}

func (e entryFS) Open(name string) (fs.File, error) {
	if name == entryFile {
		return sdkFiles.Open("sdk/entry.js")
	}
	return e.root.Open(name)
}

// handle оборачивает Go-значение в непрозрачный объект cliche.Map, чтобы оно возвращалось из JS тем же значением.
type handle[T any] struct{ value T }

func (*handle[T]) Keys() []string         { return nil }
func (*handle[T]) Get(string) (any, bool) { return nil, false }

type optionSpec struct {
	typ     string
	choices []string
	min     int
	max     int
}

func placedError(file string, line int, err error) *Error {
	file = strings.TrimPrefix(file, sourceName+":")
	switch {
	case file == entryFile && line == 0:
		// Не называем файл, потому что движок помнит место только у объектов Error, а для throw "текст" подставляет модуль входа.
		file = ""
	case file == entryFile:
		file, line = scriptFile, 0
	}
	return &Error{File: file, Line: line, err: err}
}

func wrapPlace(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	var existing *Error
	if errors.As(err, &existing) {
		return err
	}
	file, line, _ := cliche.Place(ctx)
	return placedError(file, line, err)
}

func placed(fn func(ctx context.Context, args ...any) (any, error)) cliche.Func {
	return func(ctx context.Context, args ...any) (any, error) {
		v, err := fn(ctx, args...)
		if err != nil {
			return nil, wrapPlace(ctx, err)
		}
		return v, nil
	}
}

func asString(args []any, i int, label string) (string, error) {
	if i >= len(args) {
		return "", fmt.Errorf("%s: аргумент не передан", label)
	}
	s, ok := args[i].(string)
	if !ok {
		return "", fmt.Errorf("%s: нужна строка", label)
	}
	return s, nil
}

func asInt(args []any, i int, label string) (int, error) {
	if i >= len(args) {
		return 0, fmt.Errorf("%s: аргумент не передан", label)
	}
	n, ok := args[i].(int64)
	if !ok {
		return 0, fmt.Errorf("%s: нужно целое число", label)
	}
	return int(n), nil
}

func asList(args []any, i int, label string) ([]any, error) {
	if i >= len(args) {
		return nil, fmt.Errorf("%s: аргумент не передан", label)
	}
	list, ok := args[i].([]any)
	if !ok {
		return nil, fmt.Errorf("%s: нужен список", label)
	}
	return list, nil
}

func asHandle[T any](args []any, i int, label string) (T, error) {
	var zero T
	if i >= len(args) {
		return zero, fmt.Errorf("%s: аргумент не передан", label)
	}
	h, ok := args[i].(*handle[T])
	if !ok {
		return zero, fmt.Errorf("%s: неверный объект", label)
	}
	return h.value, nil
}

// Load исполняет верхний уровень dir/review.js и останавливает скрипт перед exports.review.
// Отмена ctx прерывает скрипт и после Load.
func Load(ctx context.Context, dir string) (*Script, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	scriptPath := filepath.Join(absDir, scriptFile)
	root, err := os.OpenRoot(absDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("процесс ревью не найден: %s", scriptPath)
		}
		return nil, err
	}
	if _, err := root.Stat(scriptFile); err != nil {
		root.Close()
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("процесс ревью не найден: %s", scriptPath)
		}
		return nil, err
	}

	runCtx, cancel := context.WithCancelCause(ctx)
	s := &Script{
		Workflow: &workflow.Workflow{},
		ctx:      ctx,
		cancel:   cancel,
		root:     root,
		gate:     new(cliche.Promise),
		done:     make(chan struct{}),
	}

	loaded := make(chan struct{})
	loadTimer := time.AfterFunc(loadTimeout, func() {
		cancel(fmt.Errorf("загрузка скрипта превысила %s", loadTimeout))
	})

	host := s.hostModule(root, func() {
		loadTimer.Stop()
		close(loaded)
	})
	sdkFS, err := fs.Sub(sdkFiles, "sdk")
	if err != nil {
		loadTimer.Stop()
		cancel(nil)
		root.Close()
		return nil, err
	}
	env := cliche.Env{
		Modules: map[string]any{
			"__llamer": host,
			"llamer":   cliche.JSFS(sdkFS, "llamer.js"),
		},
	}
	source := cliche.FS(sourceName, entryFS{root: root.FS()})

	go func() {
		defer close(s.done)
		_, s.runErr = cliche.Call(runCtx, source, entryFile, "", env)
	}()

	select {
	case <-loaded:
		return s, nil
	case <-s.done:
		loadTimer.Stop()
		cancel(nil)
		root.Close()
		return nil, s.translateError(s.runErr)
	}
}

func (s *Script) recordFatal(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fatalErr == nil {
		s.fatalErr = err
	}
}

func (s *Script) fatal() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fatalErr
}

func (s *Script) translateError(err error) error {
	if err == nil {
		return nil
	}
	var se *Error
	if errors.As(err, &se) {
		return se
	}
	var ie *cliche.InterruptedError
	if errors.As(err, &ie) {
		return ie.Cause
	}
	var ce *cliche.ScriptError
	if errors.As(err, &ce) {
		return placedError(ce.File, ce.Line, errors.New(ce.Message))
	}
	return err
}

// Run исполняет exports.review и возвращается, когда закончились все этапы.
func (s *Script) Run(review *workflow.Review, m *materials.Materials) error {
	s.mu.Lock()
	s.review = review
	s.mat = m
	s.mu.Unlock()

	s.gate.Settle(s.reviewObject(review, m), nil)
	<-s.done
	s.Close()

	if err := s.fatal(); err != nil {
		return err
	}
	return s.translateError(s.runErr)
}

// Close снимает незапущенный скрипт; повторный вызов безвреден.
func (s *Script) Close() {
	s.closed.Do(func() {
		s.gate.Settle(nil, nil)
		<-s.done
		s.cancel(nil)
		_ = s.root.Close()
	})
}

func object(members map[string]any) *cliche.Object {
	keys := slices.Sorted(maps.Keys(members))
	values := make([]any, len(keys))
	for i, key := range keys {
		values[i] = members[key]
	}
	return cliche.NewObject(keys, values)
}

func (s *Script) hostModule(root *os.Root, onLoaded func()) *cliche.Object {
	members := map[string]any{
		"wait": cliche.Func(func(context.Context, ...any) (any, error) {
			onLoaded()
			return s.gate, nil
		}),
		"fail": placed(func(_ context.Context, args ...any) (any, error) {
			msg, err := asString(args, 0, "сообщение")
			if err != nil {
				return nil, err
			}
			return nil, errors.New(msg)
		}),
	}
	maps.Copy(members, declarationFuncs(s.Workflow))
	maps.Copy(members, valueFuncs(root))
	maps.Copy(members, launchFuncs())
	return object(members)
}

func commandName(arg any) (string, error) {
	if cmd, ok := arg.(*handle[*harness.DeclaredCommand]); ok {
		return cmd.value.Name, nil
	}
	str, ok := arg.(string)
	if !ok {
		return "", errors.New("ожидается команда или строка \"review <имя>\"")
	}
	name, ok := strings.CutPrefix(str, harness.Name+" ")
	if !ok || name == "" {
		return "", fmt.Errorf("команда «%s» должна начинаться с «%s »", str, harness.Name)
	}
	return name, nil
}

func declarationFuncs(w *workflow.Workflow) map[string]any {
	return map[string]any{
		"command": placed(func(_ context.Context, args ...any) (any, error) {
			name, err := asString(args, 0, "имя команды")
			if err != nil {
				return nil, err
			}
			desc, err := asString(args, 1, "описание команды")
			if err != nil {
				return nil, err
			}
			cmd := &harness.DeclaredCommand{Name: name, Description: desc}
			w.Commands = append(w.Commands, cmd)
			if err := w.Validate(); err != nil {
				return nil, err
			}
			return &handle[*harness.DeclaredCommand]{value: cmd}, nil
		}),
		"addOption": placed(func(_ context.Context, args ...any) (any, error) {
			cmd, err := asHandle[*harness.DeclaredCommand](args, 0, "Command")
			if err != nil {
				return nil, err
			}
			name, err := asString(args, 1, "имя поля")
			if err != nil {
				return nil, err
			}
			spec, err := asHandle[optionSpec](args, 2, "тип поля")
			if err != nil {
				return nil, err
			}
			hint, err := asString(args, 3, "подсказка поля")
			if err != nil {
				return nil, err
			}
			cmd.Options = append(cmd.Options, harness.DeclaredOption{
				Name:    name,
				Type:    spec.typ,
				Choices: spec.choices,
				Min:     spec.min,
				Max:     spec.max,
				Hint:    hint,
			})
			return nil, w.Validate()
		}),
		"data": placed(func(_ context.Context, args ...any) (any, error) {
			name, err := asString(args, 0, "имя данных")
			if err != nil {
				return nil, err
			}
			desc, err := asString(args, 1, "описание данных")
			if err != nil {
				return nil, err
			}
			d := &workflow.Datum{Name: name, Description: desc}
			w.Data = append(w.Data, d)
			if err := w.Validate(); err != nil {
				return nil, err
			}
			return &handle[*workflow.Datum]{value: d}, nil
		}),
		"stage": placed(func(_ context.Context, args ...any) (any, error) {
			name, err := asString(args, 0, "имя этапа")
			if err != nil {
				return nil, err
			}
			st := &workflow.Stage{Name: name}
			w.Stages = append(w.Stages, st)
			if err := w.Validate(); err != nil {
				return nil, err
			}
			return &handle[*workflow.Stage]{value: st}, nil
		}),
		"addInstruction": placed(func(_ context.Context, args ...any) (any, error) {
			st, err := asHandle[*workflow.Stage](args, 0, "Stage")
			if err != nil {
				return nil, err
			}
			if len(args) < 2 {
				return nil, errors.New("инструкция не передана")
			}
			switch v := args[1].(type) {
			case string:
				st.Instructions = append(st.Instructions, workflow.Instruction{Text: v})
			case *handle[workflow.Instruction]:
				st.Instructions = append(st.Instructions, v.value)
			default:
				return nil, errors.New("инструкция должна быть строкой, file(...) или skill(...)")
			}
			return nil, w.Validate()
		}),
		"addSkill": placed(func(_ context.Context, args ...any) (any, error) {
			st, err := asHandle[*workflow.Stage](args, 0, "Stage")
			if err != nil {
				return nil, err
			}
			name, err := asString(args, 1, "имя скилла")
			if err != nil {
				return nil, err
			}
			if strings.TrimSpace(name) == "" {
				return nil, errors.New("имя скилла не может быть пустым")
			}
			st.Skills = append(st.Skills, name)
			return nil, w.Validate()
		}),
		"allow": placed(func(_ context.Context, args ...any) (any, error) {
			st, err := asHandle[*workflow.Stage](args, 0, "Stage")
			if err != nil {
				return nil, err
			}
			items, err := asList(args, 1, "allow")
			if err != nil {
				return nil, err
			}
			for _, item := range items {
				if cmd, ok := item.(*handle[*harness.DeclaredCommand]); ok {
					st.Commands = append(st.Commands, cmd.value.Name)
					continue
				}
				str, ok := item.(string)
				if !ok {
					return nil, errors.New("allow принимает строку или Command")
				}
				if name, isReview := strings.CutPrefix(str, harness.Name+" "); isReview {
					st.Commands = append(st.Commands, name)
				} else {
					st.Shell = append(st.Shell, str)
				}
			}
			return nil, w.Validate()
		}),
		"requireCommand": placed(func(_ context.Context, args ...any) (any, error) {
			st, err := asHandle[*workflow.Stage](args, 0, "Stage")
			if err != nil {
				return nil, err
			}
			if len(args) < 2 {
				return nil, errors.New("команда не передана")
			}
			name, err := commandName(args[1])
			if err != nil {
				return nil, err
			}
			st.Required = append(st.Required, name)
			return nil, w.Validate()
		}),
		"useProjectInstructions": placed(func(_ context.Context, args ...any) (any, error) {
			st, err := asHandle[*workflow.Stage](args, 0, "Stage")
			if err != nil {
				return nil, err
			}
			st.ProjectInstructions = true
			return nil, nil
		}),
		"setDriver": placed(func(_ context.Context, args ...any) (any, error) {
			st, err := asHandle[*workflow.Stage](args, 0, "Stage")
			if err != nil {
				return nil, err
			}
			route, err := asString(args, 1, "драйвер")
			if err != nil {
				return nil, err
			}
			if strings.TrimSpace(route) == "" {
				return nil, errors.New("имя драйвера не может быть пустым")
			}
			st.Route = route
			return nil, nil
		}),
		"setLevel": placed(func(_ context.Context, args ...any) (any, error) {
			st, err := asHandle[*workflow.Stage](args, 0, "Stage")
			if err != nil {
				return nil, err
			}
			level, err := asInt(args, 1, "уровень")
			if err != nil {
				return nil, err
			}
			if level < 1 {
				return nil, fmt.Errorf("уровень должен быть не меньше 1; пришло %d", level)
			}
			st.Level = level
			return nil, nil
		}),
		"setTimeout": placed(func(_ context.Context, args ...any) (any, error) {
			st, err := asHandle[*workflow.Stage](args, 0, "Stage")
			if err != nil {
				return nil, err
			}
			raw, err := asString(args, 1, "таймаут")
			if err != nil {
				return nil, err
			}
			d, err := time.ParseDuration(raw)
			if err != nil || d <= 0 {
				return nil, fmt.Errorf("таймаут «%s» не подходит: нужна положительная длительность, например 30m", raw)
			}
			st.Timeout = d
			return nil, nil
		}),
		"setOptional": placed(func(_ context.Context, args ...any) (any, error) {
			st, err := asHandle[*workflow.Stage](args, 0, "Stage")
			if err != nil {
				return nil, err
			}
			st.Optional = true
			return nil, nil
		}),
	}
}

func valueFuncs(root *os.Root) map[string]any {
	return map[string]any{
		"file": placed(func(_ context.Context, args ...any) (any, error) {
			rel, err := asString(args, 0, "путь файла")
			if err != nil {
				return nil, err
			}
			// Сокращаем путь до проверки, потому что читать файл будем по сокращённому: Join убирает из него «..».
			rel = filepath.Clean(rel)
			// Отсутствующий файл пропускаем, потому что его вместе с остальными пробелами покажет --preflight.
			if _, err := root.Stat(rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, fmt.Errorf("файл промпта «%s» не открыть в каталоге скрипта: %w", rel, err)
			}
			return &handle[workflow.Instruction]{value: workflow.Instruction{File: filepath.Join(root.Name(), rel)}}, nil
		}),
		"skill": placed(func(_ context.Context, args ...any) (any, error) {
			name, err := asString(args, 0, "имя скилла")
			if err != nil {
				return nil, err
			}
			if strings.TrimSpace(name) == "" {
				return nil, errors.New("имя скилла не может быть пустым")
			}
			return &handle[workflow.Instruction]{value: workflow.Instruction{Skill: name}}, nil
		}),
		"choice": placed(func(_ context.Context, args ...any) (any, error) {
			rawList, err := asList(args, 0, "choice")
			if err != nil {
				return nil, err
			}
			choices := make([]string, len(rawList))
			for i, item := range rawList {
				str, ok := item.(string)
				if !ok {
					return nil, errors.New("варианты choice должны быть строками")
				}
				choices[i] = str
			}
			return &handle[optionSpec]{value: optionSpec{typ: harness.OptionChoice, choices: choices}}, nil
		}),
		"integer": placed(func(_ context.Context, args ...any) (any, error) {
			minVal, err := asInt(args, 0, "минимум")
			if err != nil {
				return nil, err
			}
			maxVal, err := asInt(args, 1, "максимум")
			if err != nil {
				return nil, err
			}
			return &handle[optionSpec]{value: optionSpec{typ: harness.OptionInteger, min: minVal, max: maxVal}}, nil
		}),
		"text": placed(func(context.Context, ...any) (any, error) {
			return &handle[optionSpec]{value: optionSpec{typ: harness.OptionText}}, nil
		}),
	}
}

func launchFuncs() map[string]any {
	return map[string]any{
		"newLaunch": placed(func(_ context.Context, args ...any) (any, error) {
			st, err := asHandle[*workflow.Stage](args, 0, "Stage")
			if err != nil {
				return nil, err
			}
			return &handle[*workflow.Launch]{value: &workflow.Launch{Stage: st}}, nil
		}),
		"launchAddDiff": placed(func(_ context.Context, args ...any) (any, error) {
			launch, err := asHandle[*workflow.Launch](args, 0, "Launch")
			if err != nil {
				return nil, err
			}
			if len(args) < 2 {
				return nil, errors.New("дифф не передан")
			}
			dh, ok := args[1].(*diffHandle)
			if !ok {
				return nil, errors.New("addDiff принимает объект диффа")
			}
			if !slices.Contains(launch.Diffs, dh.diff) {
				launch.Diffs = append(launch.Diffs, dh.diff)
			}
			return nil, nil
		}),
		"launchAddThreads": placed(func(_ context.Context, args ...any) (any, error) {
			launch, err := asHandle[*workflow.Launch](args, 0, "Launch")
			if err != nil {
				return nil, err
			}
			items, err := asList(args, 1, "треды")
			if err != nil {
				return nil, err
			}
			for _, item := range items {
				th, ok := item.(*threadHandle)
				if !ok {
					return nil, errors.New("addThreads принимает список тредов из review.threads()")
				}
				if !slices.ContainsFunc(launch.Threads, func(t materials.Thread) bool { return t.ID == th.thread.ID }) {
					launch.Threads = append(launch.Threads, th.thread)
				}
			}
			return nil, nil
		}),
		"launchAddFindings": placed(func(_ context.Context, args ...any) (any, error) {
			launch, err := asHandle[*workflow.Launch](args, 0, "Launch")
			if err != nil {
				return nil, err
			}
			items, err := asList(args, 1, "находки")
			if err != nil {
				return nil, err
			}
			for _, item := range items {
				fh, ok := item.(*findingHandle)
				if !ok {
					return nil, errors.New("addFindings принимает список находок из review.findings()")
				}
				if !slices.ContainsFunc(launch.Findings, func(f *domain.Finding) bool { return f.ID == fh.id }) {
					launch.Findings = append(launch.Findings, fh.current())
				}
			}
			return nil, nil
		}),
		"launchAddData": placed(func(_ context.Context, args ...any) (any, error) {
			launch, err := asHandle[*workflow.Launch](args, 0, "Launch")
			if err != nil {
				return nil, err
			}
			d, err := asHandle[*workflow.Datum](args, 1, "Data")
			if err != nil {
				return nil, err
			}
			if d.Text == "" {
				return nil, fmt.Errorf("данные «%s» не переданы (нет --data %s=<файл>)", d.Name, d.Name)
			}
			if !slices.Contains(launch.Data, d) {
				launch.Data = append(launch.Data, d)
			}
			return nil, nil
		}),
		"launchAddInstruction": placed(func(_ context.Context, args ...any) (any, error) {
			launch, err := asHandle[*workflow.Launch](args, 0, "Launch")
			if err != nil {
				return nil, err
			}
			text, err := asString(args, 1, "инструкция")
			if err != nil {
				return nil, err
			}
			launch.Instructions = append(launch.Instructions, text)
			return nil, nil
		}),
		"launchSetLevel": placed(func(_ context.Context, args ...any) (any, error) {
			launch, err := asHandle[*workflow.Launch](args, 0, "Launch")
			if err != nil {
				return nil, err
			}
			level, err := asInt(args, 1, "уровень")
			if err != nil {
				return nil, err
			}
			if level < 1 {
				return nil, fmt.Errorf("уровень должен быть не меньше 1; пришло %d", level)
			}
			launch.Level = level
			return nil, nil
		}),
	}
}

func (s *Script) reviewObject(review *workflow.Review, m *materials.Materials) *cliche.Object {
	var diffVal any
	if m != nil && m.Diff != nil {
		diffVal = &diffHandle{diff: m.Diff}
	}
	var threads []materials.Thread
	if m != nil {
		threads = m.Threads
	}

	return object(map[string]any{
		"diff": diffVal,
		"threads": placed(func(context.Context, ...any) (any, error) {
			out := make([]any, len(threads))
			for i, t := range threads {
				out[i] = &threadHandle{review: review, thread: t}
			}
			return out, nil
		}),
		"findings": placed(func(context.Context, ...any) (any, error) {
			findings := review.State().Findings
			out := make([]any, len(findings))
			for i, f := range findings {
				out[i] = &findingHandle{review: review, id: f.ID, fallback: f}
			}
			return out, nil
		}),
		"has": placed(func(_ context.Context, args ...any) (any, error) {
			d, err := asHandle[*workflow.Datum](args, 0, "Data")
			if err != nil {
				return nil, err
			}
			return d.Text != "", nil
		}),
		"runAll": cliche.Async(func(ctx context.Context, args ...any) (any, error) {
			rawLaunches, err := asList(args, 0, "запуски")
			if err != nil {
				return nil, wrapPlace(ctx, err)
			}
			launches := make([]workflow.Launch, len(rawLaunches))
			for i, item := range rawLaunches {
				lh, ok := item.(*handle[*workflow.Launch])
				if !ok {
					return nil, wrapPlace(ctx, errors.New("неверный объект запуска"))
				}
				launches[i] = *lh.value
			}
			results, err := review.Run(ctx, launches...)
			if err != nil {
				// Отмена при ошибке самого скрипта не является сбоем LLaMer.
				if !(errors.Is(err, context.Canceled) && s.ctx.Err() == nil) {
					s.recordFatal(err)
				}
				return nil, err
			}
			out := make([]any, len(results))
			for i, res := range results {
				out[i] = s.resultObject(res)
			}
			return out, nil
		}),
		"comment": placed(func(_ context.Context, args ...any) (any, error) {
			text, err := asString(args, 0, "заметка")
			if err != nil {
				return nil, err
			}
			review.Comment(text)
			return nil, nil
		}),
		"addGap": placed(func(_ context.Context, args ...any) (any, error) {
			text, err := asString(args, 0, "пробел")
			if err != nil {
				return nil, err
			}
			review.AddGap(text)
			return nil, nil
		}),
		"closeThreads": placed(func(_ context.Context, args ...any) (any, error) {
			items, err := asList(args, 0, "треды")
			if err != nil {
				return nil, err
			}
			for _, item := range items {
				th, ok := item.(*threadHandle)
				if !ok {
					return nil, errors.New("closeThreads принимает список тредов из review.threads()")
				}
				if err := review.CloseThread(th.thread.ID); err != nil {
					return nil, err
				}
			}
			return nil, nil
		}),
		"publish": placed(func(_ context.Context, args ...any) (any, error) {
			items, err := asList(args, 0, "находки")
			if err != nil {
				return nil, err
			}
			findings := make([]*domain.Finding, len(items))
			for i, item := range items {
				fh, ok := item.(*findingHandle)
				if !ok {
					return nil, errors.New("publish принимает список находок из review.findings()")
				}
				findings[i] = fh.current()
			}
			return nil, review.Publish(findings)
		}),
	})
}

func (s *Script) resultObject(res workflow.Result) *cliche.Object {
	recordCommand := func(arg any) (string, error) {
		if cmd, ok := arg.(*handle[*harness.DeclaredCommand]); ok {
			return cmd.value.Name, nil
		}
		str, ok := arg.(string)
		if !ok {
			return "", errors.New("ожидается объявленная команда, \"review summary\" или \"review stop\"")
		}
		name, ok := strings.CutPrefix(str, harness.Name+" ")
		if !ok || (name != "summary" && name != "stop") {
			return "", fmt.Errorf("чтение записей команды «%s» не поддерживается", str)
		}
		return name, nil
	}
	recordsOf := func(args []any) ([]any, error) {
		if len(args) < 1 {
			return nil, errors.New("команда не передана")
		}
		name, err := recordCommand(args[0])
		if err != nil {
			return nil, err
		}
		recs, err := res.Records(name)
		if err != nil {
			return nil, err
		}
		out := make([]any, len(recs))
		for i, rec := range recs {
			out[i] = toBridgeValue(rec)
		}
		return out, nil
	}
	return object(map[string]any{
		"failed": res.Failure != nil,
		"all": placed(func(_ context.Context, args ...any) (any, error) {
			return recordsOf(args)
		}),
		"last": placed(func(_ context.Context, args ...any) (any, error) {
			recs, err := recordsOf(args)
			if err != nil {
				return nil, err
			}
			if len(recs) == 0 {
				return cliche.Undefined{}, nil
			}
			return recs[len(recs)-1], nil
		}),
	})
}

func toBridgeValue(v any) any {
	switch x := v.(type) {
	case nil, bool, string, float64, int64:
		return x
	case int:
		return int64(x)
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = toBridgeValue(item)
		}
		return out
	case map[string]any:
		members := make(map[string]any, len(x))
		for key, value := range x {
			members[key] = toBridgeValue(value)
		}
		return object(members)
	default:
		return fmt.Sprint(x)
	}
}

type diffHandle struct {
	diff *materials.Diff
}

var diffKeys = []string{"files", "changedLines", "repeatedShare", "touches", "only", "comments"}

func (d *diffHandle) Keys() []string { return diffKeys }

func (d *diffHandle) Get(key string) (any, bool) {
	switch key {
	case "files":
		return diffFileList{diff: d.diff}, true
	case "changedLines":
		return int64(d.diff.ChangedLineCount()), true
	case "repeatedShare":
		return cliche.Getter(func(ctx context.Context) (any, error) {
			share, err := d.diff.RepeatedShare(ctx)
			if err != nil {
				return nil, wrapPlace(ctx, err)
			}
			return share, nil
		}), true
	case "touches":
		return placed(func(_ context.Context, args ...any) (any, error) {
			masks, err := stringArgs(args, "touches")
			if err != nil {
				return nil, err
			}
			return d.diff.MatchesAny(masks...)
		}), true
	case "only":
		return placed(func(_ context.Context, args ...any) (any, error) {
			masks, err := stringArgs(args, "only")
			if err != nil {
				return nil, err
			}
			sub, err := d.diff.Only(masks...)
			if err != nil {
				return nil, err
			}
			return &diffHandle{diff: sub}, nil
		}), true
	case "comments":
		return placed(func(context.Context, ...any) (any, error) {
			return &diffHandle{diff: d.diff.Comments()}, nil
		}), true
	default:
		return nil, false
	}
}

func stringArgs(args []any, label string) ([]string, error) {
	out := make([]string, len(args))
	for i, arg := range args {
		s, ok := arg.(string)
		if !ok {
			return nil, fmt.Errorf("%s: маски должны быть строками", label)
		}
		out[i] = s
	}
	return out, nil
}

type diffFileList struct {
	diff *materials.Diff
}

func (l diffFileList) Len() int { return len(l.diff.Files) }

func (l diffFileList) Index(i int) any {
	file := l.diff.Files[i]
	oldPath := l.diff.OldPathOf(file)
	return cliche.NewObject(
		[]string{"path", "oldPath", "status", "addedLines", "removedLines"},
		[]any{
			file,
			oldPath,
			string(l.diff.Status(file)),
			diffLineList{lines: l.diff.Added.Get(file)},
			diffLineList{lines: l.diff.Removed.Get(oldPath)},
		},
	)
}

type diffLineList struct {
	lines *materials.Lines
}

func (l diffLineList) Len() int { return l.lines.Len() }

func (l diffLineList) Index(i int) any {
	n := l.lines.Order[i]
	return cliche.NewObject([]string{"number", "text"}, []any{int64(n), l.lines.ByNum[n].Text})
}

type findingHandle struct {
	review   *workflow.Review
	id       int
	fallback *domain.Finding
}

func (h *findingHandle) current() *domain.Finding {
	if f := h.review.State().FindingByID(h.id); f != nil {
		return f
	}
	return h.fallback
}

var findingKeys = []string{
	"id", "stage", "file", "line", "lineEnd", "deleted",
	"text", "severity", "severityReason", "verdicted", "refuted", "duplicateOf",
}

func (h *findingHandle) Keys() []string { return findingKeys }

func (h *findingHandle) Get(key string) (any, bool) {
	switch key {
	case "id":
		return int64(h.id), true
	case "stage":
		return h.fallback.Stage, true
	case "file":
		return h.fallback.File, true
	case "line":
		return int64(h.fallback.Line), true
	case "lineEnd":
		return int64(h.fallback.LineEnd), true
	case "deleted":
		return h.fallback.Deleted, true
	case "text":
		return cliche.Getter(func(context.Context) (any, error) { return h.current().Text, nil }), true
	case "severity":
		return cliche.Getter(func(context.Context) (any, error) { return h.current().Severity, nil }), true
	case "severityReason":
		return cliche.Getter(func(context.Context) (any, error) { return h.current().SeverityReason, nil }), true
	case "verdicted":
		return cliche.Getter(func(context.Context) (any, error) { return h.current().Verdicted, nil }), true
	case "refuted":
		return cliche.Getter(func(context.Context) (any, error) { return h.current().Refuted, nil }), true
	case "duplicateOf":
		return cliche.Getter(func(context.Context) (any, error) { return int64(h.current().DuplicateOf), nil }), true
	default:
		return nil, false
	}
}

type threadHandle struct {
	review *workflow.Review
	thread materials.Thread
}

var threadKeys = []string{"id", "ours", "resolved", "file", "line", "text", "settled"}

func (h *threadHandle) Keys() []string { return threadKeys }

func (h *threadHandle) Get(key string) (any, bool) {
	switch key {
	case "id":
		return h.thread.ID, true
	case "ours":
		return h.thread.Ours, true
	case "resolved":
		return h.thread.Resolved, true
	case "file":
		return h.thread.File, true
	case "line":
		return int64(h.thread.Line), true
	case "text":
		return h.thread.Text, true
	case "settled":
		return cliche.Getter(func(context.Context) (any, error) {
			for _, res := range h.review.State().Resolved {
				if res.ID == h.thread.ID {
					return true, nil
				}
			}
			return false, nil
		}), true
	default:
		return nil, false
	}
}
