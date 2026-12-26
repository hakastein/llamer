package stages

import (
	"context"

	"github.com/hakastein/llamer/internal/config"
	"github.com/hakastein/llamer/internal/harness"
	"github.com/hakastein/llamer/internal/materials"
	artifacts "github.com/hakastein/llamer/internal/reviewartifacts"
	"github.com/hakastein/llamer/internal/workflow"
	"github.com/hakastein/smith/router"
	"github.com/hakastein/smith/skills"
)

// Причины срыва, которые назначает LLaMer; остальные приходят от драйвера.
const (
	ReasonNotReady   = "профиль не готов"
	ReasonNoLevel    = "у профиля маршрута нет такого уровня"
	ReasonLostWrites = "запись не дошла до журнала"
	ReasonNoCommand  = "обязательная команда не вызвана"
)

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
}

func (r *Runner) Execute(ctx context.Context, task workflow.Task, responding func()) (workflow.Execution, error) {
	return workflow.Execution{}, nil
}
