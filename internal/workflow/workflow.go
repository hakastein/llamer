// Package workflow — объявленный процесс ревью и его исполнение: запуски этапов волнами, видимость находок, срывы, итог.
package workflow

import (
	"errors"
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

var ErrUnknownData = errors.New("данные не объявлены")

// InvalidError — объявление, с которым ревью не запустить. Field — его место: «stages[1].name».
type InvalidError struct{ Field, Reason string }

func (e *InvalidError) Error() string { return "" }

// Validate проверяет объявления и возвращает первую ошибку, *InvalidError.
func (w *Workflow) Validate() error { return nil }

// LevelOf — уровень этапа: свой, иначе общий; 0 — не задан ни один.
func (w *Workflow) LevelOf(s *Stage) int { return 0 }

// SetData задаёт текст объявленных данных; необъявленное имя — ErrUnknownData.
func (w *Workflow) SetData(name, text string) error { return nil }
