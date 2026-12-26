// Package workflow — объявленный процесс ревью и его исполнение: запуски этапов волнами, видимость находок, срывы, итог.
package workflow

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hakastein/llamer/internal/harness"
)

// Workflow — объявленный процесс ревью.
type Workflow struct {
	Stages   []*Stage
	Commands []*harness.DeclaredCommand
	Data     []*Datum
	Level    int // уровень этапов без своего; 0 — не задан
}

// Stage — объявленный этап. Нулевое значение поля — «не задано».
type Stage struct {
	Name                string
	Route               string // маршрут из drivers; пусто — маршрут по умолчанию
	Level               int
	Timeout             time.Duration
	Optional            bool
	ProjectInstructions bool
	Instructions        []Instruction
	Skills              []string // скиллы на выбор агента
	Shell               []string // команды оболочки, доступные агенту: «rg», «git log»
	Commands            []string // пишущие команды review, доступные агенту
	Required            []string // команды review, без вызова которых этап сорван; агенту они доступны
}

// Instruction — часть задания этапа: текст, скилл или файл. Непусто ровно одно поле.
type Instruction struct {
	Text  string
	Skill string // имя скилла, чей текст встаёт в задание
	File  string // полный путь
}

// Datum — именованные данные для промпта. Text пуст, пока их не передали.
type Datum struct{ Name, Description, Text string }

// InvalidError — объявление, с которым ревью не запустить. Field — его место: «stages[1].name».
type InvalidError struct {
	Field string
	msg   string
}

func (e *InvalidError) Error() string { return e.Field + ": " + e.msg }

var (
	validName  = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	validShell = regexp.MustCompile(`^[\w./:@=+-]+( [\w./:@=+-]+)*$`)
)

func invalid(field, format string, args ...any) error {
	return &InvalidError{Field: field, msg: fmt.Sprintf(format, args...)}
}

// Validate проверяет объявления и возвращает первую ошибку, *InvalidError.
func (w *Workflow) Validate() error {
	declared := map[string]bool{}
	for i, cmd := range w.Commands {
		base := fmt.Sprintf("commands[%d]", i)
		if !validName.MatchString(cmd.Name) {
			return invalid(base+".name", "имя команды «%s» не подходит под %s", cmd.Name, validName.String())
		}
		if slices.Contains(harness.WriteCommands, cmd.Name) || slices.Contains(harness.ReadCommands, cmd.Name) {
			return invalid(base+".name", "имя «%s» занято встроенной командой review", cmd.Name)
		}
		if declared[cmd.Name] {
			return invalid(base+".name", "команда «%s» уже объявлена", cmd.Name)
		}
		declared[cmd.Name] = true
		seenOpt := map[string]bool{}
		for j, opt := range cmd.Options {
			ob := fmt.Sprintf("%s.options[%d]", base, j)
			if !validName.MatchString(opt.Name) {
				return invalid(ob+".name", "имя поля «%s» не подходит под %s", opt.Name, validName.String())
			}
			if seenOpt[opt.Name] {
				return invalid(ob+".name", "поле «%s» уже объявлено", opt.Name)
			}
			seenOpt[opt.Name] = true
			switch opt.Type {
			case harness.OptionChoice:
				if len(opt.Choices) == 0 {
					return invalid(ob+".choices", "у поля «%s» типа choice должен быть хотя бы один вариант", opt.Name)
				}
			case harness.OptionInteger:
				if opt.Min > opt.Max {
					return invalid(ob+".min", "у поля «%s» минимум %d больше максимума %d", opt.Name, opt.Min, opt.Max)
				}
			case harness.OptionText:
			default:
				return invalid(ob+".type", "неизвестный тип поля «%s»", opt.Type)
			}
		}
	}

	seenData := map[string]bool{}
	for i, d := range w.Data {
		base := fmt.Sprintf("data[%d]", i)
		if !validName.MatchString(d.Name) {
			return invalid(base+".name", "имя данных «%s» не подходит под %s", d.Name, validName.String())
		}
		if seenData[d.Name] {
			return invalid(base+".name", "данные «%s» уже объявлены", d.Name)
		}
		seenData[d.Name] = true
	}

	checkWritable := func(field, name string) error {
		if slices.Contains(harness.WriteCommands, name) || declared[name] {
			return nil
		}
		if slices.Contains(harness.ReadCommands, name) {
			return invalid(field, "команда «%s» читающая и доступна этапу всегда", name)
		}
		known := append(slices.Clone(harness.WriteCommands), slices.Sorted(func(yield func(string) bool) {
			for k := range declared {
				if !yield(k) {
					return
				}
			}
		})...)
		return invalid(field, "неизвестная пишущая команда «%s» (доступны: %s)", name, strings.Join(known, ", "))
	}

	seenStage := map[string]bool{}
	for i, st := range w.Stages {
		base := fmt.Sprintf("stages[%d]", i)
		if !validName.MatchString(st.Name) {
			return invalid(base+".name", "имя этапа «%s» не подходит под %s", st.Name, validName.String())
		}
		if seenStage[st.Name] {
			return invalid(base+".name", "этап «%s» уже объявлен", st.Name)
		}
		seenStage[st.Name] = true

		for j, inst := range st.Instructions {
			filled := 0
			if inst.Text != "" {
				filled++
			}
			if inst.Skill != "" {
				filled++
			}
			if inst.File != "" {
				filled++
			}
			if filled != 1 {
				return invalid(fmt.Sprintf("%s.instructions[%d]", base, j), "в инструкции должно быть заполнено ровно одно поле: текст, скилл или файл")
			}
		}
		for j, sh := range st.Shell {
			if !validShell.MatchString(sh) {
				return invalid(fmt.Sprintf("%s.shell[%d]", base, j), "команда оболочки «%s» содержит запрещённые символы", sh)
			}
		}
		for j, cmd := range st.Commands {
			if err := checkWritable(fmt.Sprintf("%s.commands[%d]", base, j), cmd); err != nil {
				return err
			}
		}
		for j, cmd := range st.Required {
			if err := checkWritable(fmt.Sprintf("%s.required[%d]", base, j), cmd); err != nil {
				return err
			}
		}
	}
	return nil
}

// LevelOf — уровень этапа: свой, иначе общий; 0 — не задан ни один.
func (w *Workflow) LevelOf(s *Stage) int {
	if s != nil && s.Level > 0 {
		return s.Level
	}
	return w.Level
}

// SetData задаёт текст объявленных данных. Ошибка на необъявленное имя перечисляет объявленные.
func (w *Workflow) SetData(name, text string) error {
	for _, d := range w.Data {
		if d.Name == name {
			d.Text = text
			return nil
		}
	}
	if len(w.Data) == 0 {
		return fmt.Errorf("данные «%s» не объявлены в процессе (объявленных данных нет)", name)
	}
	names := make([]string, len(w.Data))
	for i, d := range w.Data {
		names[i] = d.Name
	}
	return fmt.Errorf("данные «%s» не объявлены в процессе; объявлены: %s", name, strings.Join(names, ", "))
}
