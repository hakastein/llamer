package workflow

import (
	"context"
	"errors"

	"github.com/hakastein/llamer/internal/domain"
	"github.com/hakastein/llamer/internal/materials"
	"github.com/hakastein/smith/cost"
)

// Launch — запуск этапа и всё, что получит агент сверх объявленного у этапа.
type Launch struct {
	Stage        *Stage
	Level        int // 0 — уровень этапа
	Diffs        []*materials.Diff
	Threads      []materials.Thread
	Findings     []*domain.Finding
	Data         []*Datum
	Instructions []string
}

// Task — запуск, готовый к исполнению: уровень выбран, имя и видимость назначены.
type Task struct {
	Launch
	Name    string   // logic, при повторном запуске logic_2
	Visible []string // запуски, чьи находки видит этап
}

// Executor выполняет один запуск этапа.
type Executor interface {
	// Execute зовёт responding, когда модель начала отвечать или первая попытка кончилась.
	// Сорванный этап — это Execution.Failure, ошибка — сбой самого LLaMer.
	Execute(ctx context.Context, task Task, responding func()) (Execution, error)
}

type Execution struct {
	Attempts []*cost.Stage
	Failure  *StageError
}

// StageError — этап сорван. ResetsAt — сброс лимита, если он известен.
type StageError struct {
	Stage, Reason string
	ResetsAt      *int64
}

func (e *StageError) Error() string { return "" }

var (
	ErrPublished    = errors.New("находки уже опубликованы")
	ErrNotPublished = errors.New("процесс закончился без publish")
	ErrThreadOpen   = errors.New("тред не закрыт ни одним этапом")
)

// Review — идущее ревью. Методы можно звать из разных горутин.
type Review struct{}

// NewReview начинает ревью по проверенному процессу. journalDir — каталог, куда пишут этапы.
func NewReview(w *Workflow, executor Executor, journalDir string) *Review { return &Review{} }

// Run выполняет запуски одной волной: первый сразу, остальные — когда ему начала отвечать модель.
// Запуски волны не видят находок друг друга. Итоги идут в порядке launches.
func (r *Review) Run(ctx context.Context, launches ...Launch) ([]Result, error) {
	return make([]Result, len(launches)), nil
}

// State — журнал закончившихся запусков: находки с вердиктами, закрытые треды. Снимок, дальше не меняется.
func (r *Review) State() *domain.State { return &domain.State{} }

// Attempts — расход всех попыток, в том числе у ревью, которое не дошло до конца.
func (r *Review) Attempts() []*cost.Stage { return nil }

// Publish выбирает находки для публикации; второй вызов — ErrPublished.
func (r *Review) Publish(findings []*domain.Finding) error { return nil }

// CloseThread закрывает тред; если его не закрыл ни один этап — ErrThreadOpen.
func (r *Review) CloseThread(id string) error { return nil }

func (r *Review) Comment(text string) {}

func (r *Review) AddGap(text string) {}

// Outcome — итог ревью; без Publish — ErrNotPublished.
func (r *Review) Outcome() (*Outcome, error) { return &Outcome{}, nil }

// Result — итог одного запуска. Failure nil — этап отработал.
type Result struct{ Failure *StageError }

// Records — значения всех вызовов объявленной команды, summary или stop по порядку.
// У сорванного этапа данных нет: ошибка — его Failure.
func (r Result) Records(command string) ([]map[string]any, error) { return nil, nil }

// Comment — заметка процесса; AfterFindings — записана после Publish.
type Comment struct {
	Text          string
	AfterFindings bool
}

// Outcome — что процесс решил опубликовать и чего ревью не проверило.
type Outcome struct {
	Findings      []*domain.Finding
	Comments      []Comment
	Resolved      []*domain.Resolve
	Gaps, Notices []string
	NotLaunched   []string // объявленные этапы без единого запуска
	Failed        bool     // сорван обязательный этап
}
