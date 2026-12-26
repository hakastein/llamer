package stages

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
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
	"github.com/hakastein/llamer/internal/workflow"
	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/cost"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/router"
	"github.com/hakastein/smith/skills"
)

const defaultTimeout = 20 * time.Minute

// Runner выполняет запуски этапов агентами.
type Runner struct {
	Artifacts *artifacts.Run
	Router    *router.Router
	Readiness *router.Readiness
	Materials *materials.Materials
	Library   *skills.Library
	Config    *config.Config
	Commands  []*harness.DeclaredCommand // объявленные процессом
	SharedDir string                     // файлы общей части контекста

	sharedMu    sync.Mutex
	sharedFiles map[string]string
}

func attemptName(base string, n int) string {
	if n == 1 {
		return base
	}
	return fmt.Sprintf("%s_attempt%d", base, n)
}

func (r *Runner) Execute(ctx context.Context, task workflow.Task, responding func()) (workflow.Execution, error) {
	markResponding := sync.OnceFunc(responding)
	defer markResponding()

	if err := ctx.Err(); err != nil {
		return workflow.Execution{}, err
	}

	route := task.Stage.Route
	if route == "" {
		route = r.Config.Driver
	}

	if r.Readiness != nil {
		if gaps, _ := r.Readiness.Route(route); len(gaps) > 0 {
			ids := make([]string, 0, len(gaps))
			for _, g := range gaps {
				if !slices.Contains(ids, g.ID) {
					ids = append(ids, g.ID)
				}
			}
			detail := fmt.Sprintf("маршрут «%s» не готов (%s)", route, strings.Join(ids, ", "))
			logx.Logf("этап «%s» не запущен: %s", task.Name, detail)
			return workflow.Execution{Failure: &workflow.StageError{Stage: task.Name, Reason: "other", Detail: detail}}, nil
		}
	}

	leaves := r.Config.Graph.Leaves(route)
	if len(leaves) == 0 {
		detail := fmt.Sprintf("маршрут «%s» не найден в конфиге", route)
		logx.Logf("этап «%s» не запущен: %s", task.Name, detail)
		return workflow.Execution{Failure: &workflow.StageError{Stage: task.Name, Reason: "other", Detail: detail}}, nil
	}
	for _, leaf := range leaves {
		ladder := r.Config.Levels[leaf]
		if task.Level < 1 || task.Level > len(ladder) {
			detail := fmt.Sprintf("уровня %d нет у профиля «%s» (доступно 1–%d)", task.Level, leaf, len(ladder))
			logx.Logf("этап «%s» не запущен: %s", task.Name, detail)
			return workflow.Execution{Failure: &workflow.StageError{Stage: task.Name, Reason: "other", Detail: detail}}, nil
		}
	}

	stageWriteCommands := stageWrites(task.Stage)
	briefCommands := append(slices.Clone(harness.ReadCommands), stageWriteCommands...)
	briefDeclared := stageDeclared(r.Commands, stageWriteCommands)
	allow := stageAllow(task.Stage)
	timeout := task.Stage.Timeout
	if timeout == 0 {
		timeout = defaultTimeout
	}

	wholeDiff := r.Materials != nil && r.Materials.Diff != nil && slices.Contains(task.Diffs, r.Materials.Diff)
	allThreads := r.Materials != nil && len(task.Threads) > 0 && sameThreads(task.Threads, r.Materials.Threads)
	sharedFile, err := r.ensureShared(ctx, wholeDiff, allThreads)
	if err != nil {
		return workflow.Execution{}, err
	}

	journal := r.Artifacts.OpenJournal(task.Name)
	rung := func(p router.Profile) config.Level { return r.Config.Levels[p.Name][task.Level-1] }

	var attempts []*cost.Stage
	var ownFailureDetail string
	n := 0
	outcome, err := r.Router.Run(ctx, route,
		func(p router.Profile) string { return rung(p).Model },
		func(p router.Profile) (*agent.Outcome, error) {
			n++
			if n > 1 {
				if err := journal.Append(&domain.Restart{Meta: domain.Meta{Stage: task.Name, Driver: p.Name}}); err != nil {
					return nil, err
				}
			}
			id := attemptName(task.Name, n)
			briefPath, err := r.Artifacts.SaveBrief(id, r.brief(task, p.Name, briefCommands, briefDeclared))
			if err != nil {
				return nil, err
			}
			lvl := rung(p)
			prompt, err := r.buildPrompt(ctx, task, driverQuote(p.Type), wholeDiff, allThreads)
			if err != nil {
				return nil, err
			}
			promptPath := r.Artifacts.SavePrompt(id, prompt)
			logx.Logf("этап «%s» запущен: %s, уровень %d (%s/%s), промпт %d символов → %s",
				id, p.Name, task.Level, lvl.Model, lvl.Effort, utf8.RuneCountInString(prompt), promptPath)

			telemetry := agent.NewTelemetry(id, briefCommands, nil, r.Materials.Cwd, r.Artifacts.OpenStream(id), logx.Logger)
			go func() {
				<-telemetry.Responding()
				markResponding()
			}()

			o, err := p.Driver.Run(ctx, drivers.Args{
				Name:                id,
				Model:               lvl.Model,
				Effort:              lvl.Effort,
				ProjectInstructions: task.Stage.ProjectInstructions,
				Allow:               allow,
				SystemPromptFile:    sharedFile,
				Prompt:              prompt,
				Env:                 []string{harness.BriefEnv + "=" + briefPath},
				Skills:              slices.Clone(task.Stage.Skills),
				Cwd:                 r.Materials.Cwd,
				Timeout:             timeout,
				SessionDir:          r.Artifacts.SessionDir(id),
				// Ревью читает дерево целиком и зовёт команды проекта из allow: строгая песочница его этапам тесна.
				Sandbox: drivers.Sandbox{ReadOnlyCLI: true},
			}, telemetry)
			if err != nil {
				telemetry.Close()
				markResponding()
				return nil, err
			}
			telemetry.Finish(o)
			markResponding()

			stageCost, detail := judgeAttempt(o, id, p.Name, journal, stageWriteCommands, task.Stage.Required)
			ownFailureDetail = detail
			attempts = append(attempts, stageCost)
			return o, nil
		})
	if err != nil {
		return workflow.Execution{Attempts: attempts}, err
	}
	if len(attempts) == 0 {
		attempts = append(attempts, &cost.Stage{Name: task.Name, Driver: route, OK: outcome.OK, Reason: outcome.Reason, Outcome: outcome})
	}
	last := attempts[len(attempts)-1]
	if !last.OK {
		reason := outcome.Reason
		detail := ownFailureDetail
		if detail != "" {
			reason = "other"
		} else if reason == "" {
			reason = "other"
			detail = "этап завершился без причины"
		}
		resetsAt := outcome.ResetsAt
		if resetsAt == nil && last.Outcome != nil {
			resetsAt = last.Outcome.ResetsAt
		}
		return workflow.Execution{
			Attempts: attempts,
			Failure: &workflow.StageError{
				Stage:    task.Name,
				Reason:   reason,
				Detail:   detail,
				ResetsAt: resetsAt,
			},
		}, nil
	}
	return workflow.Execution{Attempts: attempts}, nil
}

func stageWrites(st *workflow.Stage) []string {
	var out []string
	for _, name := range append(slices.Clone(st.Commands), st.Required...) {
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

func stageDeclared(all []*harness.DeclaredCommand, used []string) []*harness.DeclaredCommand {
	var out []*harness.DeclaredCommand
	for _, cmd := range all {
		if slices.Contains(used, cmd.Name) {
			out = append(out, cmd)
		}
	}
	return out
}

func stageAllow(st *workflow.Stage) []string {
	out := []string{harness.Name}
	for _, a := range st.Shell {
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

func sameThreads(a, b []materials.Thread) bool {
	if len(a) != len(b) || len(a) == 0 {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID {
			return false
		}
	}
	return true
}

func (r *Runner) brief(task workflow.Task, driver string, commands []string, declared []*harness.DeclaredCommand) *harness.Brief {
	threads := make([]materials.Thread, len(task.Threads))
	for i, t := range task.Threads {
		if t.At == "" && t.File != "" {
			t.At = fmt.Sprintf("%s:%d", t.File, t.Line)
		}
		threads[i] = t
	}
	var revs []string
	if r.Materials.Diff != nil {
		revs = r.Materials.Diff.Revs
	}
	return &harness.Brief{
		Stage:      task.Name,
		Driver:     driver,
		Name:       task.Name,
		JournalDir: r.Artifacts.JournalDir(),
		BaseSha:    r.Materials.BaseSha(),
		DiffPath:   r.Materials.DiffPath,
		Revs:       revs,
		Commands:   commands,
		Threads:    threads,
		Visible:    task.Visible,
		Declared:   declared,
	}
}

func (r *Runner) ensureShared(ctx context.Context, wholeDiff, allThreads bool) (string, error) {
	if !wholeDiff && !allThreads {
		return "", nil
	}
	key := "threads.md"
	if wholeDiff && allThreads {
		key = "diff-threads.md"
	} else if wholeDiff {
		key = "diff.md"
	}

	r.sharedMu.Lock()
	defer r.sharedMu.Unlock()
	if r.sharedFiles == nil {
		r.sharedFiles = map[string]string{}
	}
	if path, ok := r.sharedFiles[key]; ok {
		return path, nil
	}

	var diffText string
	var folded int
	if wholeDiff {
		fitted, err := materials.WidestFittingDiff(ctx, r.Materials.Diff, materials.PackLimit)
		if err != nil {
			return "", err
		}
		diffText, folded = fitted.Text, fitted.Folded
	}
	var threads []materials.Thread
	if allThreads {
		threads = r.Materials.Threads
	}
	content := materials.RenderShared(diffText, folded, threads)
	path := filepath.Join(r.SharedDir, key)
	if err := os.WriteFile(path, []byte(content), 0o666); err != nil {
		return "", err
	}
	r.sharedFiles[key] = path
	return path, nil
}

func (r *Runner) buildPrompt(ctx context.Context, task workflow.Task, quote string, wholeDiff, allThreads bool) (string, error) {
	var parts []string

	// 1. Инструкции этапа.
	for _, inst := range task.Stage.Instructions {
		switch {
		case inst.Text != "":
			parts = append(parts, strings.TrimSpace(inst.Text))
		case inst.File != "":
			data, err := os.ReadFile(inst.File)
			if err != nil {
				return "", fmt.Errorf("инструкция этапа «%s»: %w", task.Name, err)
			}
			parts = append(parts, strings.TrimSpace(string(data)))
		case inst.Skill != "":
			body, err := readInlineSkill(inst.Skill, r.Config.SkillPaths)
			if err != nil {
				return "", fmt.Errorf("скилл «%s» этапа «%s»: %w", inst.Skill, task.Name, err)
			}
			parts = append(parts, body)
		}
	}

	// 2. Общие правила запуска.
	parts = append(parts, runRules(r.Materials.BaseSha()))
	if len(task.Diffs) > 0 {
		parts = append(parts, diffOrigin(r.Materials.Task))
	}

	// 3. Как вызывать review.
	parts = append(parts, harnessRules(quote))

	// 4. Инструкции запуска.
	for _, inst := range task.Instructions {
		if trimmed := strings.TrimSpace(inst); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}

	// 5. Материалы запуска: ссылка на системный промпт, части диффа, треды, находки и данные.
	if wholeDiff || allThreads {
		parts = append(parts, "The request materials are in your system prompt, inside `<"+materials.PackTag+">`.")
	}
	for _, d := range task.Diffs {
		if d == r.Materials.Diff {
			continue
		}
		fitted, err := materials.WidestFittingDiff(ctx, d, materials.PackLimit)
		if err != nil {
			return "", err
		}
		if fitted.Text != "" {
			parts = append(parts, materials.Tagged("diff", fitted.Text))
		}
	}
	if !allThreads && len(task.Threads) > 0 {
		if text := materials.FormatThreads(task.Threads); text != "" {
			parts = append(parts, materials.Tagged("threads", text))
		}
	}
	if len(task.Findings) > 0 {
		parts = append(parts, materials.Tagged("findings", formatFindings(task.Findings, r.Materials.Cwd)))
	}
	for _, d := range task.Data {
		section := materials.Tagged(d.Name, d.Text)
		if d.Description != "" {
			section = d.Description + "\n" + section
		}
		parts = append(parts, section)
	}

	return strings.Join(parts, "\n\n") + "\n", nil
}

func readInlineSkill(name string, skillPaths []string) (string, error) {
	for _, root := range skillPaths {
		dir := filepath.Join(root, name)
		data, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
		if err != nil {
			continue
		}
		body := stripFrontmatter(string(data))
		if entries, err := os.ReadDir(dir); err == nil {
			for _, e := range entries {
				if e.Name() != "SKILL.md" {
					body += "\n\nAdditional files for this skill are in: " + dir
					break
				}
			}
		}
		return body, nil
	}
	return "", fmt.Errorf("скилл «%s» не найден в %s", name, strings.Join(skillPaths, ", "))
}

func stripFrontmatter(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return strings.TrimSpace(text)
	}
	rest := text[len("---\n"):]
	if end := strings.Index(rest, "\n---\n"); end >= 0 {
		return strings.TrimSpace(rest[end+len("\n---\n"):])
	}
	if strings.HasSuffix(rest, "\n---") {
		return ""
	}
	return strings.TrimSpace(text)
}

func judgeAttempt(o *agent.Outcome, name, driver string, journal *domain.Journal, writeCommands, required []string) (*cost.Stage, string) {
	rec := &cost.Stage{Name: name, Driver: driver, OK: o.OK, Reason: o.Reason, Outcome: o}
	lost := lostWrites(o.Events, writeCommands)
	if lost > 0 {
		logx.Logf("[%s] вызовов %s, не дошедших до журнала: %d", name, harness.Name, lost)
	}
	if !rec.OK {
		return rec, ""
	}
	if lost > 0 {
		reason := fmt.Sprintf("вызовов харнесса не дошло до журнала: %d", lost)
		logx.Logf("этап «%s» сорван: %s", name, reason)
		rec.OK, rec.Reason = false, reason
		return rec, reason
	}
	if missing := missingRequired(journal.State(), required); len(missing) > 0 {
		reason := "обязательная команда не вызвана: " + strings.Join(missing, ", ")
		logx.Logf("этап «%s» сорван: %s", name, reason)
		rec.OK, rec.Reason = false, reason
		return rec, reason
	}
	return rec, ""
}

func missingRequired(state *domain.State, required []string) []string {
	var missing []string
	for _, cmd := range required {
		if !hasRecordedCommand(state, cmd) {
			missing = append(missing, cmd)
		}
	}
	return missing
}

func hasRecordedCommand(state *domain.State, name string) bool {
	switch name {
	case "summary":
		return len(state.Summaries) > 0
	case "finding":
		return len(state.Findings) > 0
	case "resolve":
		return len(state.Resolved) > 0
	default:
		for _, c := range state.Commands {
			if c.Command == name {
				return true
			}
		}
		return false
	}
}
