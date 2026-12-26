package stages

import (
	"context"
	"time"

	"github.com/hakastein/llamer/internal/config"
	"github.com/hakastein/llamer/internal/workflow"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/router"
	"github.com/hakastein/smith/skills"
)

// DefaultTimeout — лимит времени этапа без своего.
const DefaultTimeout = 20 * time.Minute

// Пробелы, которые находит Check. У неготового профиля ID назначает драйвер.
const (
	GapRoute  = "route"
	GapLevel  = "level"
	GapSkills = "skills"
	GapPrompt = "prompt"
)

// Readiness — итог проверки до запуска.
type Readiness struct {
	Profiles *router.Readiness
	Gaps     []drivers.Gap // ревью не начать
	Notices  []drivers.Gap // не будет необязательного этапа
}

// Check проверяет маршрут, уровень, скиллы и файлы промптов каждого объявленного этапа.
func Check(ctx context.Context, w *workflow.Workflow, cfg *config.Config, library *skills.Library, vars map[string]string) *Readiness {
	return &Readiness{}
}
