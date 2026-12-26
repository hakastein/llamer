// Package workflow — правила ревью: объявления этапов, запуск волнами, видимость находок, срывы и итог.
package workflow

import (
	"time"

	"github.com/hakastein/llamer/internal/harness"
)

// Workflow — объявления процесса в порядке, в котором они сделаны.
type Workflow struct {
	Stages []*Stage
	Data   []*Datum
}

// Datum — именованные данные для промпта; Text пуст, пока их не передали.
type Datum struct{ Name, Description, Text string }

// Command — объявленная команда `review`.
type Command struct{}

// Stage — объявленный этап. Поля меняют только методы: они проверяют значения.
type Stage struct {
	Name, Driver        string // пустой Driver — маршрут по умолчанию
	Level               int    // 0 — не задан
	Timeout             time.Duration
	Optional            bool
	ProjectInstructions bool
	Instructions        []Instruction
	Skills, Allow       []string // Allow — команды оболочки
	Commands, Required  []string // команды `review`
	Declared            []*harness.DeclaredCommand
}

// Instruction — ровно одно поле непусто. MissingFile — полный путь файла промпта, которого нет.
type Instruction struct{ Text, Skill, MissingFile string }

func New() *Workflow { return &Workflow{} }

func (w *Workflow) AddStage(name string) (*Stage, error) { return &Stage{}, nil }

func (w *Workflow) AddCommand(name, description string) (*Command, error) { return &Command{}, nil }

func (w *Workflow) AddData(name, description string) error { return nil }

// SetData задаёт текст объявленных данных.
func (w *Workflow) SetData(name, text string) error { return nil }

// Start начинает ревью и закрывает объявления: дальше их методы возвращают ошибку.
func (w *Workflow) Start(in Input, exec Executor) *Review { return &Review{} }

// Line — как команда пишется в вызове: «review assess».
func (c *Command) Line() string { return "" }

func (c *Command) AddOption(o harness.DeclaredOption) error { return nil }

func (s *Stage) SetDriver(route string) error { return nil }

func (s *Stage) SetLevel(level int) error { return nil }

func (s *Stage) SetTimeout(duration string) error { return nil }

func (s *Stage) SetOptional() error { return nil }

func (s *Stage) UseProjectInstructions() error { return nil }

func (s *Stage) AddInstruction(i Instruction) error { return nil }

func (s *Stage) AddSkill(name string) error { return nil }

// AllowCommand разрешает агенту команду: «rg», «review finding».
func (s *Stage) AllowCommand(command string) error { return nil }

// RequireCommand разрешает команду `review`, без вызова которой этап сорван.
func (s *Stage) RequireCommand(command string) error { return nil }

// LevelOr — уровень этапа, а если он не задан — fallback.
func (s *Stage) LevelOr(fallback int) int { return 0 }
