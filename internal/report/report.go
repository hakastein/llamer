// Package report — результат запуска и его доставка: отчёт и YAML-результат
// или публикация в GitLab.
package report

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/hakastein/llamer/internal/domain"
	"github.com/hakastein/llamer/internal/git"
	"github.com/hakastein/llamer/internal/gitlab"
	"github.com/hakastein/llamer/internal/materials"
	"github.com/hakastein/llamer/internal/workflow"
	"github.com/hakastein/smith/cost"
)

// PluralRu — форма русского слова по числу: файл, файла, файлов.
func PluralRu(n int, one, few, many string) string {
	mod10, mod100 := n%10, n%100
	switch {
	case mod100 >= 11 && mod100 <= 14:
		return many
	case mod10 == 1:
		return one
	case mod10 >= 2 && mod10 <= 4:
		return few
	}
	return many
}

// FailureFor — срыв ревью: у *workflow.StageError своя причина, у остального — script.
func FailureFor(err error) Failure {
	var stageErr *workflow.StageError
	if errors.As(err, &stageErr) {
		return Failure{Reason: stageErr.Reason, Detail: err.Error(), ResetsAt: stageErr.ResetsAt}
	}
	return Failure{Reason: "script", Detail: err.Error()}
}

func files(n int) string {
	return fmt.Sprintf("%d %s", n, PluralRu(n, "файл", "файла", "файлов"))
}

// ScopeBlock — сворачиваемый блок «что разбиралось и от чего»: читатель видит,
// почему часть файлов реквеста ревьюер не тронул, и может повторить дифф руками.
func ScopeBlock(task *materials.TaskChanges) string {
	diff := task.Diff
	conflicted := map[string]bool{}
	for _, p := range task.Conflicted {
		conflicted[p] = true
	}
	parts := []string{"<details><summary>Что ревьюилось: " + files(len(diff.Files)) + "</summary>", ""}
	if task.Kind == "explicit" {
		parts = append(parts, "Дифф от базы `"+git.Short(task.Bases[0].Sha)+"`, заданной `--base`.")
	} else {
		revs := make([]string, len(task.Bases))
		for i, b := range task.Bases {
			revs[i] = "`" + b.Rev + "`"
		}
		parts = append(parts, "Изменения задачи: всё, чего ещё нет в "+strings.Join(revs, ", ")+".")
		bases := make([]string, len(task.Bases))
		for i, b := range task.Bases {
			bases[i] = "`" + b.Rev + "@" + git.Short(b.Sha) + "`"
		}
		parts = append(parts, "", "Базы: "+strings.Join(bases, ", ")+".")
	}
	if n := len(conflicted); n > 0 {
		parts = append(parts, "", "Между исключёнными ревизиями "+PluralRu(n, "конфликтует", "конфликтуют", "конфликтуют")+
			" "+files(n)+": по ним разобран дифф реквеста.")
	}
	if len(diff.Files) > 0 {
		parts = append(parts, "")
		for _, f := range diff.Files {
			line := fmt.Sprintf("- `%s` +%d −%d", f, diff.Added.Get(f).Len(), diff.Removed.Get(f).Len())
			if conflicted[f] {
				line += " — по диффу реквеста"
			}
			parts = append(parts, line)
		}
	}
	if len(task.Excluded) > 0 {
		kind := "чужие"
		if task.Since != "" {
			kind = "чужие или уже проверенные прошлым ревью"
		}
		parts = append(parts, "", "Отсеяно как "+kind+" изменения: "+files(len(task.Excluded))+" диффа реквеста.", "",
			"<details><summary>Отсеянные файлы</summary>", "")
		for _, f := range task.Excluded {
			parts = append(parts, "- `"+f+"`")
		}
		parts = append(parts, "", "</details>")
	}
	return strings.Join(append(parts, "", "</details>"), "\n")
}

// NothingOwnText — причина пропуска ревью для человека.
func NothingOwnText(task *materials.TaskChanges) string {
	if task.Since != "" {
		return "После прошлого ревью новых изменений нет. Ревью пропущено."
	}
	return "Изменений нет: голова ничего не добавляет к базе. Ревью пропущено."
}

func nothingOwnNote(task *materials.TaskChanges, markSha string) string {
	return gitlab.WithRevisionMark(gitlab.StatusMarker+"\n_"+NothingOwnText(task)+"_\n\n"+ScopeBlock(task), markSha)
}

// CollectDropped — строки лога о находках, снятых дедупликацией и скептиком.
func CollectDropped(findings []*domain.Finding) []string {
	var lines, duplicates, refuted []string
	for _, f := range findings {
		if f.DuplicateOf != 0 {
			duplicates = append(duplicates, fmt.Sprintf("  %s:%d — повтор #%d // %s", f.File, f.Line, f.DuplicateOf, f.DuplicateReason))
		} else if f.Refuted {
			refuted = append(refuted, fmt.Sprintf("  %s:%d — %s // %s", f.File, f.Line, f.Text, f.RefuteReason))
		}
	}
	if len(duplicates) > 0 {
		lines = append(append(lines, fmt.Sprintf("дедупликация сняла находок: %d", len(duplicates))), duplicates...)
	}
	if len(refuted) > 0 {
		lines = append(append(lines, fmt.Sprintf("скептик опроверг находок: %d", len(refuted))), refuted...)
	}
	return lines
}

type Review struct {
	Outcome   *workflow.Outcome
	Materials *materials.Materials
	Stages    []*cost.Stage
	MarkSha   string
	ElapsedMs int64

	repeats []string
	kept    []*domain.Finding
	split   bool
}

func (r *Review) BaseSha() string { return r.Materials.BaseSha() }

// Findings — дословный повтор не должен стать двумя тредами на одной строке:
// этапы пишут независимо, а повторить запись агент может и сам. Разные
// замечания на одной строке остаются оба.
func (r *Review) Findings() []*domain.Finding {
	r.doSplit()
	return r.kept
}

func (r *Review) Repeats() []string {
	r.doSplit()
	return r.repeats
}

func (r *Review) doSplit() {
	if r.split {
		return
	}
	r.split = true
	seen := map[string]bool{}
	for _, f := range r.Outcome.Findings {
		if seen[f.Key()] {
			r.repeats = append(r.repeats, "находка "+f.At()+": дословный повтор снят")
			continue
		}
		seen[f.Key()] = true
		r.kept = append(r.kept, f)
	}
}

func (r *Review) Gaps(unpublished []*domain.Finding) []string {
	gaps := slices.Clone(r.Outcome.Gaps)
	if gaps == nil {
		gaps = []string{}
	}
	if len(unpublished) > 0 {
		places := make([]string, len(unpublished))
		for i, f := range unpublished {
			places[i] = f.At()
		}
		gaps = append(gaps, fmt.Sprintf("не опубликовано замечаний: %d (%s)", len(unpublished), strings.Join(places, ", ")))
	}
	return gaps
}

func (r *Review) Notices() []string {
	if len(r.Outcome.Notices) == 0 {
		return []string{}
	}
	return slices.Clone(r.Outcome.Notices)
}

func (r *Review) Status(unpublished []*domain.Finding) string {
	parts := []string{gitlab.StatusMarker}
	if n := len(unpublished); n > 0 {
		places := make([]string, n)
		for i, f := range unpublished {
			places[i] = "- `" + f.At() + "`"
		}
		parts = append(parts, fmt.Sprintf("_Ревью выполнено, %d %s опубликовать не удалось:_\n\n%s",
			n, PluralRu(n, "замечание", "замечания", "замечаний"), strings.Join(places, "\n")))
	} else {
		parts = append(parts, "_Ревью выполнено._")
	}
	if r.Materials != nil && r.Materials.Task != nil {
		parts = append(parts, ScopeBlock(r.Materials.Task))
	}
	if len(r.Stages) > 0 {
		parts = append(parts, runStats(r.Stages, r.ElapsedMs))
	}
	// Метка — точка отсчёта `--since-last`: ставится только когда gaps пуст и всё опубликовано.
	mark := ""
	if len(unpublished) == 0 && len(r.Outcome.Gaps) == 0 {
		mark = r.MarkSha
	}
	return gitlab.WithRevisionMark(strings.Join(parts, "\n\n"), mark)
}

func formatDuration(ms int64) string {
	s := (ms + 500) / 1000
	if s < 60 {
		return fmt.Sprintf("%d с", s)
	}
	return fmt.Sprintf("%d мин %d с", s/60, s%60)
}

func runStats(stages []*cost.Stage, elapsedMs int64) string {
	var tokens int64
	approx := ""
	var rows []string
	for _, s := range stages {
		tokens += s.Outcome.Tokens()
		if s.Outcome.UsageApprox {
			approx = "≈"
		}
		r := rowOf(s)
		rows = append(rows, fmt.Sprintf("| %s | %s | %s | %s | %s | %s | %s |", r.Name, r.Model, r.Effort, formatDuration(s.Outcome.DurationMs), r.Turns, r.Tokens, r.Context))
	}
	lines := []string{
		fmt.Sprintf("Время ревью: %s, токенов: %s%s.", formatDuration(elapsedMs), approx, number(tokens)),
		"", "<details><summary>По этапам</summary>", "",
		"| Этап | Модель | Усилие | Время | Ходы | Токены | Размер контекста |",
		"|---|---|---|---|---|---|---|",
	}
	lines = append(append(lines, rows...), "", "</details>")
	return strings.Join(lines, "\n")
}
