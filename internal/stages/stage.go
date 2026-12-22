package stages

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/hakastein/llamer/internal/config"
	"github.com/hakastein/llamer/internal/domain"
	"github.com/hakastein/llamer/internal/harness"
	"github.com/hakastein/llamer/internal/logx"
	"github.com/hakastein/llamer/internal/materials"
	artifacts "github.com/hakastein/llamer/internal/reviewartifacts"
	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/cost"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/router"
	"github.com/hakastein/smith/skills"
)

// Toolkit — то, чем этапы прогона пользуются сообща.
type Toolkit struct {
	Context   context.Context
	Artifacts *artifacts.Run
	Router    *router.Router
	Readiness *router.Readiness
	Materials *materials.Materials
	Library   *skills.Library
	Config    *config.Config
	Shared    string // файл общей части пакета
	protocol  protocol
}

// findingCommands — пять команд записи находок нужны одинаково всем, кто их пишет.
var findingCommands = []string{"finding", "amend", "batch", "list", "blame"}

// Stage — экземпляр этапа прогона на маршруте: свой промпт, уровень на
// лестнице выбранного профиля и набор команд харнесса. Общаются этапы только
// журналом прогона.
type Stage struct {
	tk              *Toolkit
	settings        *config.Stage
	route           string
	name            string
	templateKey     string
	projectMemory   bool
	relatedRequired bool
	commands        []string
	applies         func(m *materials.Materials, journal *domain.State) bool
	skipReason      string
	values          func(m *materials.Materials, journal *domain.State) map[string]string
	threads         bool // в задании — открытые треды

	journal       *domain.Journal
	records       []*cost.Stage
	tmpl          *template
	responding    chan struct{}
	markResponded sync.Once
}

func newStage(tk *Toolkit, settings *config.Stage, route string) *Stage {
	return &Stage{tk: tk, settings: settings, route: route, templateKey: settings.Key, relatedRequired: true,
		applies: func(*materials.Materials, *domain.State) bool { return true }, responding: make(chan struct{})}
}

// ID — имя экземпляра этапа.
func (s *Stage) ID() string { return s.tk.Config.InstanceName(s.settings, s.route) }

// Name — имя этапа в логе и артефактах.
func (s *Stage) Name() string {
	if s.name != "" {
		return s.name
	}
	return s.ID()
}

// Journal — журнал открывается по первому обращению.
func (s *Stage) Journal() *domain.Journal {
	if s.journal == nil {
		s.journal = s.tk.Artifacts.OpenJournal(s.ID())
	}
	return s.journal
}

// Records — записи попыток отработавшего этапа; пусто у не поднимавшегося.
func (s *Stage) Records() []*cost.Stage { return s.records }

func (s *Stage) State() *domain.State { return s.Journal().State() }

// Responding — закрывается, когда модель начала отвечать этапу — с этого
// момента его промпт лежит в кэше, — или когда этап закончился, не дойдя до
// ответа: ждущий не должен висеть.
func (s *Stage) Responding() <-chan struct{} { return s.responding }

func (s *Stage) markResponding() { s.markResponded.Do(func() { close(s.responding) }) }

func (s *Stage) allow() []string {
	out := []string{harness.Name}
	for _, a := range append(slices.Clone(s.tk.Config.Allow), s.settings.Allow...) {
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

func (s *Stage) template() *template {
	if s.tmpl == nil {
		s.tmpl = loadTemplate(s.templateKey)
	}
	return s.tmpl
}

// style — как задание этапа пишется под CLI его драйвера: как этап берёт скиллы
// метода, как скилл назван в задании и как пишется одинарная кавычка внутри
// текста в вызове.
type style struct {
	skillsHow string
	skillRef  func(name string) string
	quote     string
}

var styles = map[string]style{
	// Скиллы этапа claude получает плагином `stage`: имя плагина — пространство имён скиллов в Skill.
	"claude": {
		skillsHow: "Load each of these with the Skill tool before you start.",
		skillRef:  func(name string) string { return "stage:" + name },
		quote:     `'\''`,
	},
	// Скиллы этапа codex находит сам в `$HOME/.agents/skills`, а упоминание `$имя` в
	// задании подключает скилл целиком ещё до первого хода. Кавычка — не '\'': правило
	// codex не признаёт слово с обратной косой чертой, и вызов ушёл бы в песочницу без записи.
	"codex": {
		skillsHow: "Each of these is attached by its mention below — its text is already with you, follow it from the start.",
		skillRef:  func(name string) string { return "$" + name },
		quote:     `'"'"'`,
	},
	// agy перечисляет скиллы этапа по имени, а текст скилла агент получает, только прочитав его SKILL.md.
	"antigravity": {
		skillsHow: "Read each of these skills' SKILL.md before you start.",
		skillRef:  func(name string) string { return name },
		quote:     `'\''`,
	},
}

func (s *Stage) skillsBlock(d style) (string, error) {
	skills := s.settings.Skills
	if err := s.tk.Library.AssertPresent(append(slices.Clone(skills.Always), skills.OnDemand...)); err != nil {
		return "", err
	}
	// Скиллы onDemand в задании не перечисляются: драйверы сами видят
	// скиллы этапа с описаниями из frontmatter и берут подходящие к реквесту.
	if len(skills.Always) == 0 {
		return "", nil
	}
	refs := make([]string, len(skills.Always))
	for i, name := range skills.Always {
		refs[i] = d.skillRef(name)
	}
	return "## Your Method\n\n" + d.skillsHow + " They are your method,\n" +
		"they are not optional, and nothing below repeats what is in them.\n\n" + bullets(refs), nil
}

func (s *Stage) prompt(d style, journal *domain.State) (string, error) {
	t := s.template()
	p := s.tk.protocol
	skills, err := s.skillsBlock(d)
	if err != nil {
		return "", err
	}
	values := map[string]string{
		"PROTOCOL": p.protocol(s.settings.Prompt.Protocol),
		"HARNESS":  p.harness(d.quote),
		"COMMANDS": "The recording command is `" + harness.Name + "`; its commands and their formats are in `" + harness.Name + " --help`.",
		"SKILLS":   skills,
	}
	order := []string{"PROTOCOL", "HARNESS", "COMMANDS", "SKILLS"}
	if t.has("DIFF_ORIGIN") {
		values["DIFF_ORIGIN"] = p.diffOrigin()
		order = append(order, "DIFF_ORIGIN")
	}
	if t.has("PLAN") {
		values["PLAN"] = p.plan(s.settings.Prompt.Plan)
		order = append(order, "PLAN")
	}
	for k, v := range s.values(s.tk.Materials, journal) {
		if _, ok := values[k]; !ok {
			order = append(order, k)
		}
		values[k] = v
	}
	return t.render(values, order)
}

// sharesPack — общая часть пакета идёт этапу, чей шаблон берёт пакет: этапу
// без него она добавила бы чтение пакета на каждом ходу.
func (s *Stage) sharesPack() bool { return s.template().has("PACK") }

func attemptName(base string, n int) string {
	if n == 1 {
		return base
	}
	return fmt.Sprintf("%s-%d", base, n)
}

// Run — этап; assessed — глубина от оценщика, journal — свёртка предыдущих этапов.
func (s *Stage) Run(assessed int, journal *domain.State) (err error) {
	defer s.markResponding()
	if err := s.tk.Context.Err(); err != nil {
		return err
	}
	defer func() {
		if p := recover(); p != nil {
			if e, ok := p.(error); ok {
				err = e
			} else {
				err = fmt.Errorf("%v", p)
			}
		}
	}()
	m := s.tk.Materials
	if !s.applies(m, journal) {
		logx.Logf("этап «%s» не поднимается: %s", s.Name(), s.skipReason)
		return nil
	}
	if s.tk.Readiness != nil {
		if gaps, _ := s.tk.Readiness.Route(s.route); len(gaps) > 0 {
			ids := make([]string, 0, len(gaps))
			for _, g := range gaps {
				if !slices.Contains(ids, g.ID) {
					ids = append(ids, g.ID)
				}
			}
			reason := "ветка не готова (" + strings.Join(ids, ", ") + ")"
			logx.Logf("этап «%s» не запущен: %s", s.Name(), reason)
			return s.Journal().RecordFailure(s.ID(), s.settings.Key, reason, nil)
		}
	}
	level := s.settings.Level
	if level == config.Assessed {
		level = assessed
	}
	shared := ""
	if s.sharesPack() {
		shared = s.tk.Shared
	}
	rung := func(p router.Profile) config.Level { return s.tk.Config.Levels[p.Name][level-1] }
	n := 0
	outcome, err := s.tk.Router.Run(s.tk.Context, s.route,
		func(p router.Profile) string { return rung(p).Model },
		func(p router.Profile) (*agent.Outcome, error) {
			n++
			if n > 1 {
				if err := s.tk.Artifacts.ArchiveJournal(s.ID(), n-1); err != nil {
					return nil, err
				}
			}
			id := attemptName(s.ID(), n)
			display := attemptName(s.Name(), n)
			briefPath, err := s.tk.Artifacts.SaveBrief(id, s.brief(p.Name))
			if err != nil {
				return nil, err
			}
			lvl := rung(p)
			prompt, err := s.prompt(styles[p.Type], journal)
			if err != nil {
				return nil, err
			}
			promptPath := s.tk.Artifacts.SavePrompt(display, prompt)
			logx.Logf("этап «%s» пошёл: %s, уровень %d (%s/%s), промпт %d символов → %s", display, p.Name, level, lvl.Model, lvl.Effort, utf8.RuneCountInString(prompt), promptPath)
			telemetry := agent.NewTelemetry(display, s.commands, s.settings.Skills.Always, m.Cwd, s.tk.Artifacts.OpenStream(display), logx.Logger)
			go func() {
				<-telemetry.Responding()
				s.markResponding()
			}()
			o, err := p.Driver.Run(s.tk.Context, drivers.Args{
				Name: id, Model: lvl.Model, Effort: lvl.Effort, ProjectInstructions: s.projectMemory, Allow: s.allow(),
				SystemPromptFile: shared, Prompt: prompt,
				Env: []string{harness.BriefEnv + "=" + briefPath}, Skills: append(slices.Clone(s.settings.Skills.Always), s.settings.Skills.OnDemand...),
				Cwd: m.Cwd, Timeout: 20 * time.Minute, SessionDir: s.tk.Artifacts.SessionDir(id),
				// Ревью читает дерево целиком и зовёт команды проекта из allow: строгая песочница его этапам тесна.
				Sandbox: drivers.Sandbox{ReadOnlyCLI: true},
			}, telemetry)
			if err != nil {
				telemetry.Close()
				s.markResponding()
				return nil, err
			}
			telemetry.Finish(o)
			s.markResponding()
			s.records = append(s.records, s.judged(o, display, p.Name))
			return o, nil
		})
	if err != nil {
		return err
	}
	if len(s.records) == 0 {
		s.records = append(s.records, &cost.Stage{Name: s.Name(), Driver: s.route, OK: outcome.OK, Reason: outcome.Reason, Outcome: outcome})
	}
	last := s.records[len(s.records)-1]
	if !last.OK {
		if outcome != nil && outcome.ResetsAt != nil && last.Outcome.ResetsAt == nil {
			last.Outcome.ResetsAt = outcome.ResetsAt
		}
		return s.Journal().RecordFailure(s.ID(), s.settings.Key, last.Reason, last.Outcome.RateLimit)
	}
	return nil
}

// judged — запись попытки этапа. Процесс этапа мог выйти чисто, потеряв работу: вызов харнесса не
// дошёл до журнала или разбор не закрыт сводкой. Такой этап — сорванный, как упавший.
func (s *Stage) judged(o *agent.Outcome, name, driver string) *cost.Stage {
	r := &cost.Stage{Name: name, Driver: driver, OK: o.OK, Reason: o.Reason, Outcome: o}
	lost := lostWrites(o.Events)
	if lost > 0 {
		logx.Logf("[%s] вызовов %s, не дошедших до журнала: %d", name, harness.Name, lost)
	}
	if !r.OK {
		return r
	}
	state := s.State()
	reason := ""
	if lost > 0 {
		reason = fmt.Sprintf("вызовов харнесса не дошло до журнала: %d", lost)
	} else if slices.Contains(s.commands, "summary") && len(state.Summaries) == 0 && len(state.Stopped) == 0 {
		reason = "сводка не записана"
	}
	if reason == "" {
		return r
	}
	logx.Logf("этап «%s» сорван: %s", name, reason)
	r.OK, r.Reason = false, reason
	return r
}

// brief — задание харнесса. diffPath — изменения задачи: находка на чужой
// строке отбивается сразу.
func (s *Stage) brief(driver string) *harness.Brief {
	m := s.tk.Materials
	siblings := []string{}
	if branches, _, ok := s.tk.Config.Graph.Branches(s.settings.Driver); ok {
		for _, branch := range branches {
			if branch != s.route {
				siblings = append(siblings, s.tk.Config.InstanceName(s.settings, branch))
			}
		}
	}
	b := &harness.Brief{Stage: s.ID(), Driver: driver, Name: s.Name(), Siblings: siblings, JournalDir: s.Journal().Dir,
		BaseSha: m.BaseSha(), DiffPath: m.DiffPath, Revs: m.Diff.Revs, RelatedRequired: s.relatedRequired, Commands: s.commands,
		Scale: s.tk.Config.Scale}
	if s.threads {
		b.Threads = m.OpenThreads()
	}
	return b
}

func withBase(commands ...string) []string { return append(commands, "diff", "stop") }

// NewAssess — оценщик: природа правки, риск и уровень, на котором пойдёт разбор.
func NewAssess(tk *Toolkit) *Stage {
	settings := tk.Config.Stage("assess")
	s := newStage(tk, settings, settings.Driver)
	s.name = "оценщик"
	s.commands = withBase("assess")
	s.values = func(m *materials.Materials, _ *domain.State) map[string]string {
		return map[string]string{"SIGNALS": m.Signals.Summary(), "FILES": bullets(m.Files()), "PACK": m.RenderPack(true)}
	}
	return s
}

// NewThreads — треды: сверяет наши открытые треды прошлых прогонов с текущим кодом.
func NewThreads(tk *Toolkit) *Stage {
	settings := tk.Config.Stage("threads")
	s := newStage(tk, settings, settings.Driver)
	s.name = "треды"
	s.commands = withBase("resolve", "thread", "list", "batch", "blame")
	s.threads = true
	s.applies = func(m *materials.Materials, _ *domain.State) bool { return len(m.OpenThreads()) > 0 }
	s.skipReason = "наших открытых тредов нет"
	s.values = func(m *materials.Materials, _ *domain.State) map[string]string {
		var items []string
		for _, t := range m.OpenThreads() {
			item := "- id " + t.ID + " — " + t.At + "\n  " + t.Text
			if t.Reply != nil {
				item += "\n  author's reply: " + *t.Reply
			}
			items = append(items, item)
		}
		return map[string]string{"THREADS": strings.Join(items, "\n"), "PACK": m.RenderPack(true)}
	}
	return s
}

// Чем встроенные разбирающие этапы отличаются друг от друга, кроме шаблона:
// вывод по реквесту (`summary`) пишет только бизнес-логика, память проекта
// нужна логике и качеству, текст задачи качеству кода не нужен. Свой этап
// конфига устроен как бизнес-логика.
type traits struct{ summary, projectMemory, withTask bool }

var analysisTraits = map[string]traits{
	"logic":    {true, true, true},
	"quality":  {false, true, false},
	"comments": {false, false, true},
	"tests":    {false, false, true},
}

// NewAnalysis — разбирающий этап, встроенный или свой из конфига. У встроенного
// свой шаблон, у своего — общий `analysis` с задачей из конфига.
func NewAnalysis(tk *Toolkit, settings *config.Stage, route string) *Stage {
	s := newStage(tk, settings, route)
	t, ok := analysisTraits[settings.Key]
	if !ok {
		t = analysisTraits["logic"]
	}
	if !config.IsBuiltin(settings.Key) {
		s.templateKey = "analysis"
	}
	s.projectMemory = t.projectMemory
	// Комментарий сам и есть место находки: о декларации этап скажет в --related, когда она есть.
	s.relatedRequired = settings.Key != "comments"
	s.commands = slices.Clone(findingCommands)
	if t.summary {
		s.commands = append(s.commands, "summary")
	}
	s.commands = withBase(s.commands...)
	s.applies = func(m *materials.Materials, _ *domain.State) bool { return len(m.FilesMatching(settings.Paths)) > 0 }
	s.skipReason = "в изменениях нет файлов под маски " + strings.Join(settings.Paths, ", ")
	s.values = func(m *materials.Materials, _ *domain.State) map[string]string {
		tmpl := s.template()
		v := map[string]string{}
		if tmpl.has("FILES") {
			v["FILES"] = bullets(m.FilesMatching(settings.Paths))
		}
		if tmpl.has("PACK") {
			v["PACK"] = m.RenderPack(t.withTask)
		}
		if tmpl.has("COMMENTS") {
			comments := materials.CommentsContext(m.Diff, m.Cwd)
			if comments == "" {
				comments = "(no added comments)"
			}
			v["COMMENTS"] = materials.Tagged("added_comments", comments)
		}
		if tmpl.has("TASK") {
			v["TASK"] = strings.TrimSpace(settings.Task)
		}
		if tmpl.has("TASK_NOTE") {
			v["TASK_NOTE"] = ""
			if m.Issue != "" {
				v["TASK_NOTE"] = "The task is in the pack below — check the implementation against what was asked for."
			}
		}
		return v
	}
	return s
}

// NewDedupe — дедупликация: помечает находки разных этапов про одно место и одну причину.
func NewDedupe(tk *Toolkit) *Stage {
	settings := tk.Config.Stage("dedupe")
	s := newStage(tk, settings, settings.Driver)
	s.name = "дедупликация"
	s.commands = withBase("dupe", "list", "batch", "blame")
	s.applies = func(_ *materials.Materials, j *domain.State) bool { return len(j.Findings) > 1 }
	s.skipReason = "находок меньше двух — дублировать нечему"
	s.values = func(_ *materials.Materials, j *domain.State) map[string]string {
		return map[string]string{"STAGES": FormatStages(tk.Config), "FINDINGS": formatFindings(plain(j.Findings))}
	}
	return s
}

// NewSkeptic — скептик: вердикт по каждой уцелевшей находке, вес в обе стороны.
func NewSkeptic(tk *Toolkit) *Stage {
	settings := tk.Config.Stage("skeptic")
	s := newStage(tk, settings, settings.Driver)
	s.name = "скептик"
	s.projectMemory = true
	s.commands = withBase("verdict", "list", "blame", "batch")
	s.applies = func(_ *materials.Materials, j *domain.State) bool { return len(j.Kept()) > 0 }
	s.skipReason = "после дедупликации находок не осталось"
	s.values = func(m *materials.Materials, j *domain.State) map[string]string {
		return map[string]string{"STAGES": FormatStages(tk.Config), "FINDINGS": formatFindings(findingContexts(j.Kept(), m.Cwd)),
			"PACK": m.RenderPack(true)}
	}
	return s
}
