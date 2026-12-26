package workflow

import (
	"context"

	"github.com/hakastein/llamer/internal/domain"
	"github.com/hakastein/llamer/internal/materials"
	"github.com/hakastein/smith/cost"
)

// Input — вход ревью. Level — уровень этапов без своего; 0 — не задан.
type Input struct {
	Materials  *materials.Materials
	JournalDir string
	Level      int
}

// Executor выполняет один запуск этапа.
type Executor interface {
	// Execute зовёт responding, когда модель начала отвечать или первая попытка кончилась.
	// Ошибка — сбой LLaMer; срыв этапа — Execution.Failure.
	Execute(ctx context.Context, l Launch, responding func()) (Execution, error)
}

// Execution — итог запуска этапа; Failure nil — этап не сорван.
type Execution struct {
	Attempts []*cost.Stage
	Failure  *Failure
}

// Failure — причина срыва этапа; ResetsAt — сброс лимита, если он известен.
type Failure struct {
	Reason   string
	ResetsAt *int64
}

// StageFailedError — обращение к данным сорванного этапа.
type StageFailedError struct {
	Stage string
	Failure
}

func (e *StageFailedError) Error() string { return "" }

// ExecutorError — сбой LLaMer при запуске этапа.
type ExecutorError struct{ Err error }

func (e *ExecutorError) Error() string { return "" }

func (e *ExecutorError) Unwrap() error { return e.Err }

// Launch — запуск этапа и всё, что ему передано: чего нет здесь, того нет и в промпте.
type Launch struct {
	Stage        *Stage
	Name, Place  string // Place — место запуска в скрипте
	Level        int
	Visible      []string // запуски, чьи находки видит этап
	Diffs        []*materials.Diff
	Threads      []materials.Thread
	Findings     []*domain.Finding
	Data         []*Datum
	Instructions []string
}

func (l *Launch) SetLevel(level int) error { return nil }

func (l *Launch) AddDiff(d *materials.Diff) error { return nil }

func (l *Launch) AddThreads(ids ...string) error { return nil }

func (l *Launch) AddFindings(ids ...int) error { return nil }

func (l *Launch) AddData(name string) error { return nil }

func (l *Launch) AddInstruction(text string) error { return nil }

// Result — данные закончившегося запуска.
type Result struct{ Failed bool }

// Last — поля последнего вызова команды; nil — команду не вызывали.
func (r *Result) Last(command string) (map[string]any, error) { return nil, nil }

// All — поля всех вызовов команды по порядку.
func (r *Result) All(command string) ([]map[string]any, error) { return nil, nil }

// Thread — тред реквеста; Settled — этап закрыл его командой `review resolve`.
type Thread struct {
	materials.Thread
	Settled bool
}

// Comment — заметка; AfterFindings — добавлена после Publish.
type Comment struct {
	Text          string
	AfterFindings bool
}

// Outcome — итог ревью. Failed — сорван обязательный этап.
type Outcome struct {
	Findings      []*domain.Finding
	Comments      []Comment
	Resolved      []*domain.Resolve
	Gaps, Notices []string
	NotLaunched   []string
	Failed        bool
	Attempts      []*cost.Stage
}

// Review — идущее ревью.
type Review struct{}

func (r *Review) NewLaunch(stage *Stage, place string) *Launch { return &Launch{} }

// Run выполняет волну: остальные этапы ждут, пока первый начнёт отвечать или закончится.
func (r *Review) Run(ctx context.Context, launches ...*Launch) ([]*Result, error) { return nil, nil }

func (r *Review) Diff() *materials.Diff { return nil }

// Has — переданы ли объявленные данные.
func (r *Review) Has(data string) (bool, error) { return false, nil }

// Findings — находки закончившихся запусков.
func (r *Review) Findings() []*domain.Finding { return nil }

// Finding — находка в текущем состоянии; nil — такого номера нет.
func (r *Review) Finding(id int) *domain.Finding { return nil }

func (r *Review) Threads() []Thread { return nil }

// Publish выбирает находки для публикации; вызывается один раз.
func (r *Review) Publish(ids ...int) error { return nil }

func (r *Review) CloseThreads(ids ...string) error { return nil }

func (r *Review) Comment(text string) error { return nil }

func (r *Review) AddGap(text string) error { return nil }

// Finish подводит итог; err — чем закончился скрипт. Outcome не nil и при ошибке.
func (r *Review) Finish(err error) (*Outcome, error) { return &Outcome{}, nil }
