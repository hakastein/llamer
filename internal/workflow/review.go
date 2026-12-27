package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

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

// StageError — этап сорван.
type StageError struct {
	Stage    string
	Reason   string // код из docs/results.md: rate_limit, timeout, …; срыв по правилам LLaMer — other
	Detail   string // что случилось, когда кода мало: «обязательная команда не вызвана: assess»
	ResetsAt *int64 // сброс лимита, если он известен
}

func (e *StageError) Error() string {
	text := e.Detail
	if text == "" {
		text = e.Reason
	}
	if e.Stage != "" {
		return "этап «" + e.Stage + "» сорвался: " + text
	}
	return text
}

// Review — идущее ревью. Методы можно звать из разных горутин.
type Review struct {
	workflow   *Workflow
	executor   Executor
	journalDir string

	mu        sync.Mutex
	counts    map[string]int
	finished  []string
	state     *domain.State
	attempts  []*cost.Stage
	published bool
	findings  []*domain.Finding
	comments  []Comment
	resolved  []*domain.Resolve
	gaps      []string
	notices   []string
	failed    bool
}

// NewReview начинает ревью по проверенному процессу. journalDir — каталог, куда пишут этапы.
func NewReview(w *Workflow, executor Executor, journalDir string) *Review {
	return &Review{
		workflow:   w,
		executor:   executor,
		journalDir: journalDir,
		counts:     map[string]int{},
		state:      &domain.State{},
	}
}

// Run выполняет запуски одной волной: первый сразу, остальные — когда ему начала отвечать модель.
// Запуски волны не видят находок друг друга. Итоги идут в порядке launches. После отмены ctx — его ошибка.
func (r *Review) Run(ctx context.Context, launches ...Launch) ([]Result, error) {
	if len(launches) == 0 {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	r.mu.Lock()
	visible := slices.Clone(r.finished)
	tasks := make([]Task, len(launches))
	for i, launch := range launches {
		base := launch.Stage.Name
		r.counts[base]++
		name := base
		if r.counts[base] > 1 {
			name = fmt.Sprintf("%s_%d", base, r.counts[base])
		}
		l := launch
		if l.Level == 0 {
			l.Level = r.workflow.LevelOf(launch.Stage)
		}
		tasks[i] = Task{Launch: l, Name: name, Visible: slices.Clone(visible)}
	}
	r.mu.Unlock()

	results := make([]Result, len(launches))
	errs := make([]error, len(launches))

	runOne := func(i int, responding func()) {
		ex, err := r.executor.Execute(ctx, tasks[i], responding)
		r.mu.Lock()
		defer r.mu.Unlock()
		r.attempts = append(r.attempts, ex.Attempts...)
		if err != nil {
			errs[i] = err
			return
		}
		r.finished = append(r.finished, tasks[i].Name)
		r.state = domain.ReadRunState(r.journalDir).Only(r.finished...)
		if ex.Failure != nil {
			results[i] = Result{Failure: ex.Failure}
			if tasks[i].Stage.Optional {
				r.notices = append(r.notices, ex.Failure.Error())
			} else {
				r.failed = true
				r.gaps = append(r.gaps, ex.Failure.Error())
			}
			return
		}
		stageState := r.state.Only(tasks[i].Name)
		records := map[string][]map[string]any{}
		for _, cmd := range stageState.Commands {
			records[cmd.Command] = append(records[cmd.Command], cmd.Values)
		}
		for _, sum := range stageState.Summaries {
			records["summary"] = append(records["summary"], map[string]any{"text": sum.Text})
		}
		for _, st := range stageState.Stopped {
			records["stop"] = append(records["stop"], map[string]any{"reason": st.Reason})
			line := "этап «" + tasks[i].Name + "» прекратил работу: " + st.Reason
			if tasks[i].Stage.Optional {
				r.notices = append(r.notices, line)
			} else {
				r.gaps = append(r.gaps, line)
			}
		}
		results[i] = Result{records: records}
	}

	firstResponded := make(chan struct{})
	markResponded := sync.OnceFunc(func() { close(firstResponded) })

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer markResponded()
		runOne(0, markResponded)
	}()

	select {
	case <-firstResponded:
	case <-ctx.Done():
	}

	if ctx.Err() == nil {
		for i := 1; i < len(tasks); i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				runOne(idx, func() {})
			}(i)
		}
	}

	wg.Wait()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return results, nil
}

// State — журнал закончившихся запусков: находки с вердиктами, закрытые треды. Снимок, дальше не меняется.
func (r *Review) State() *domain.State {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state
}

// Attempts — расход всех попыток, в том числе у ревью, которое не дошло до конца.
func (r *Review) Attempts() []*cost.Stage {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.attempts)
}

// Publish выбирает находки для публикации; второй вызов — ошибка.
func (r *Review) Publish(findings []*domain.Finding) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.published {
		return errors.New("publish уже вызван")
	}
	r.published = true
	r.findings = slices.Clone(findings)
	return nil
}

// CloseThread закрывает тред; тред, который не закрыл ни один этап, — ошибка.
func (r *Review) CloseThread(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var match *domain.Resolve
	for _, res := range r.state.Resolved {
		if res.ID == id {
			match = res
			break
		}
	}
	if match == nil {
		return fmt.Errorf("тред «%s» не закрыт ни одним этапом", id)
	}
	for _, existing := range r.resolved {
		if existing.ID == id {
			return nil
		}
	}
	r.resolved = append(r.resolved, match)
	return nil
}

func (r *Review) Comment(text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.comments = append(r.comments, Comment{Text: text, AfterFindings: r.published})
}

func (r *Review) AddGap(text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gaps = append(r.gaps, text)
}

// Outcome — итог ревью; без Publish — ошибка.
func (r *Review) Outcome() (*Outcome, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.published {
		return nil, errors.New("процесс завершился без вызова publish")
	}
	var notLaunched []string
	for _, st := range r.workflow.Stages {
		if r.counts[st.Name] == 0 {
			notLaunched = append(notLaunched, st.Name)
		}
	}
	gaps := slices.Clone(r.gaps)
	if n := r.state.SkippedLines; n > 0 {
		gaps = append(gaps, fmt.Sprintf("повреждённых строк журнала: %d, эти записи потеряны", n))
	}
	return &Outcome{
		Findings:    slices.Clone(r.findings),
		Comments:    slices.Clone(r.comments),
		Resolved:    slices.Clone(r.resolved),
		Gaps:        gaps,
		Notices:     slices.Clone(r.notices),
		NotLaunched: notLaunched,
		Failed:      r.failed,
	}, nil
}

// Result — итог одного запуска. Failure nil — этап отработал.
type Result struct {
	Failure *StageError
	records map[string][]map[string]any
}

// Records — значения всех вызовов объявленной команды, summary или stop по порядку.
// У сорванного этапа данных нет: ошибка — его Failure.
func (r Result) Records(command string) ([]map[string]any, error) {
	if r.Failure != nil {
		return nil, r.Failure
	}
	return slices.Clone(r.records[command]), nil
}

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
