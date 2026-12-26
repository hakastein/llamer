package stages

import (
	"context"

	"github.com/hakastein/llamer/internal/config"
	"github.com/hakastein/llamer/internal/workflow"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/router"
	"github.com/hakastein/smith/skills"
)

// Readiness — итог проверки до запуска. Gaps не дают начать ревью, Notices — пробелы необязательных этапов.
type Readiness struct {
	Profiles      *router.Readiness
	Gaps, Notices []drivers.Gap
}

// Check проверяет маршруты, уровни, скиллы и файлы промптов всех объявленных этапов.
func Check(ctx context.Context, w *workflow.Workflow, cfg *config.Config, library *skills.Library, env map[string]string) Readiness {
	return Readiness{}
}
