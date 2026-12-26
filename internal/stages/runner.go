package stages

import (
	"context"

	"github.com/hakastein/llamer/internal/config"
	"github.com/hakastein/llamer/internal/materials"
	artifacts "github.com/hakastein/llamer/internal/reviewartifacts"
	"github.com/hakastein/llamer/internal/workflow"
	"github.com/hakastein/smith/router"
	"github.com/hakastein/smith/skills"
)

// Runner выполняет запуски этапов агентами.
type Runner struct {
	Artifacts *artifacts.Run
	Router    *router.Router
	Readiness *router.Readiness
	Materials *materials.Materials
	Library   *skills.Library
	Config    *config.Config
	// SharedDir — каталог файлов общей части контекста: по одному на набор из целого диффа и всех тредов.
	SharedDir string
}

// Execute выполняет один запуск этапа. Ошибка — сбой LLaMer; срыв этапа — Execution.Failure.
func (r *Runner) Execute(ctx context.Context, l workflow.Launch, responding func()) (workflow.Execution, error) {
	return workflow.Execution{}, nil
}
