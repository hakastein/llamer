package workflow

import (
	"context"
	"time"

	"github.com/hakastein/llamer/internal/domain"
	"github.com/hakastein/llamer/internal/harness"
	"github.com/hakastein/llamer/internal/materials"
	"github.com/hakastein/smith/cost"
)

const File = "review.js"

// Workflow — загруженный скрипт: объявления и снимок исходников, который исполняет Run.
type Workflow struct {
	Stages []*Stage
	Data   []Datum // объявленные данные, Text пуст
}

// Stage — объявленный этап.
type Stage struct {
	Name                string
	Driver              string // имя маршрута; пусто — маршрут по умолчанию
	Level               int    // 0 — не задан
	Timeout             time.Duration
	Optional            bool
	ProjectInstructions bool
	Instructions        []Instruction
	Skills              []string
	Allow               []string // команды проекта, доступные агенту
	Commands            []string // команды `review`, доступные агенту, вместе с объявленными
	Required            []string // команды `review`, без вызова которых этап сорван
	Declared            []harness.DeclaredCommand
}

// Instruction — часть задания этапа: текст или имя скилла, чей текст встаёт на её место.
type Instruction struct{ Text, Skill string }

// Datum — именованные данные для промпта.
type Datum struct{ Name, Description, Text string }

// Input — вход запуска процесса.
type Input struct {
	Materials  *materials.Materials
	JournalDir string
	Level      int               // `level` конфига; 0 — не задан
	Data       map[string]string // имя и текст
}

// Executor выполняет один запуск этапа.
type Executor interface {
	// Execute зовёт responding, когда модель начала отвечать. Ошибка — сбой LLaMer; срыв этапа — Execution.Failure.
	Execute(ctx context.Context, l Launch, responding func()) (Execution, error)
}

// Launch — запуск этапа и всё, что ему передал скрипт.
type Launch struct {
	Stage        *Stage
	Name         string // имя этапа; у повторного запуска — с номером: logic_2
	Level        int
	Visible      []string // запуски, чьи находки видит этап
	Diffs        []DiffPart
	Threads      ThreadPart
	Findings     []*domain.Finding
	Data         []Datum
	Instructions []string
}

// DiffPart — переданный этапу дифф: целый или текст его части.
type DiffPart struct {
	Whole bool
	Text  string
}

// ThreadPart — переданные этапу треды: все треды реквеста или список.
type ThreadPart struct {
	Whole bool
	List  []materials.Thread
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

// StageFailedError — скрипт обратился к данным сорванного этапа.
type StageFailedError struct {
	Stage string
	Failure
	Place string // «файл:строка» обращения
}

func (e *StageFailedError) Error() string { return "" }

// Comment — заметка скрипта; AfterFindings — записана после publish.
type Comment struct {
	Text          string
	AfterFindings bool
}

// Outcome — итог процесса.
type Outcome struct {
	Findings      []*domain.Finding
	Comments      []Comment
	Resolved      []*domain.Resolve
	Gaps, Notices []string
	NotLaunched   []string
	Failed        bool
	Attempts      []*cost.Stage
}

// Load исполняет верхний уровень dir/review.js и возвращает объявления вместе со снимком исходников.
func Load(ctx context.Context, dir string) (*Workflow, error) { return nil, nil }

// Run исполняет exports.review. Outcome не nil и при ошибке: в нём расход уже прошедших этапов.
func (w *Workflow) Run(ctx context.Context, in Input, exec Executor) (*Outcome, error) {
	return nil, nil
}
