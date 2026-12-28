// Package stages — проверка этапов до запуска и исполнение одного запуска агентом.
package stages

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/hakastein/llamer/internal/config"
	"github.com/hakastein/llamer/internal/logx"
	"github.com/hakastein/llamer/internal/workflow"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/router"
	"github.com/hakastein/smith/skills"
)

// Readiness — итог проверки до запуска.
type Readiness struct {
	Profiles *router.Readiness
	Gaps     []drivers.Gap // ревью не начать
	Notices  []drivers.Gap // не будет необязательного этапа
}

// Check проверяет маршрут, уровень, скиллы и файлы промптов каждого объявленного этапа.
// ID пробелов — route, level, skills, prompt; у неготового профиля ID назначает драйвер.
func Check(ctx context.Context, w *workflow.Workflow, cfg *config.Config, library *skills.Library, vars map[string]string) *Readiness {
	routeOf := func(st *workflow.Stage) string {
		if st.Route != "" {
			return st.Route
		}
		return cfg.Driver
	}

	var routes []string
	for _, st := range w.Stages {
		route := routeOf(st)
		if len(cfg.Graph.Leaves(route)) > 0 && !slices.Contains(routes, route) {
			routes = append(routes, route)
		}
	}

	profiles := cfg.Graph.Check(ctx, routes, vars)
	ready := &Readiness{Profiles: profiles}
	seenWarn := map[router.LeafGap]bool{}

	for _, st := range w.Stages {
		route := routeOf(st)
		leaves := cfg.Graph.Leaves(route)

		// 1. Маршрут или профиль.
		if len(leaves) == 0 {
			ready.Gaps = append(ready.Gaps, drivers.Gap{
				ID:      "route",
				Message: fmt.Sprintf("этап «%s»: маршрут «%s» не объявлен в drivers", st.Name, route),
			})
		} else {
			routeGaps, routeWarns := profiles.Route(route)
			for _, warn := range routeWarns {
				if !seenWarn[warn] {
					seenWarn[warn] = true
					logx.Logf("профиль «%s» не готов: %s", warn.Leaf, warn.Message)
				}
			}
			for _, g := range routeGaps {
				item := drivers.Gap{
					ID:      g.ID,
					Message: fmt.Sprintf("этап «%s», профиль «%s»: %s", st.Name, g.Leaf, g.Message),
				}
				if st.Optional {
					ready.Notices = append(ready.Notices, item)
				} else {
					ready.Gaps = append(ready.Gaps, item)
				}
			}
		}

		// 2. Уровень.
		level := w.LevelOf(st)
		if level <= 0 {
			ready.Gaps = append(ready.Gaps, drivers.Gap{
				ID:      "level",
				Message: fmt.Sprintf("этап «%s»: уровень не задан (задайте setLevel или level в конфиге)", st.Name),
			})
		} else if len(leaves) > 0 {
			top := len(cfg.Levels[leaves[0]])
			for _, leaf := range leaves[1:] {
				top = min(top, len(cfg.Levels[leaf]))
			}
			if level > top {
				ready.Gaps = append(ready.Gaps, drivers.Gap{
					ID:      "level",
					Message: fmt.Sprintf("этап «%s»: уровень %d выше лестницы маршрута «%s» (доступно 1–%d)", st.Name, level, route, top),
				})
			}
		}

		// 3. Скиллы: и встроенные в инструкции, и на выбор агента.
		var skillNames []string
		for _, inst := range st.Instructions {
			if inst.Skill != "" && !slices.Contains(skillNames, inst.Skill) {
				skillNames = append(skillNames, inst.Skill)
			}
		}
		for _, name := range st.Skills {
			if !slices.Contains(skillNames, name) {
				skillNames = append(skillNames, name)
			}
		}
		if len(skillNames) > 0 {
			var missing []string
			if library == nil {
				missing = skillNames
			} else {
				missing = library.Missing(skillNames)
			}
			if len(missing) > 0 {
				paths := strings.Join(cfg.SkillPaths, ", ")
				if paths == "" {
					paths = "пусто"
				}
				ready.Gaps = append(ready.Gaps, drivers.Gap{
					ID:      "skills",
					Message: fmt.Sprintf("этап «%s»: скиллы не найдены (%s): %s", st.Name, paths, strings.Join(missing, ", ")),
				})
			}
		}

		// 4. Файлы промптов.
		for _, inst := range st.Instructions {
			if inst.File == "" {
				continue
			}
			info, err := os.Stat(inst.File)
			if err != nil || info.IsDir() {
				ready.Gaps = append(ready.Gaps, drivers.Gap{
					ID:      "prompt",
					Message: fmt.Sprintf("этап «%s»: файл инструкции не найден: %s", st.Name, inst.File),
				})
			}
		}
	}

	return ready
}
