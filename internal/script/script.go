package script

import (
	"context"

	"github.com/hakastein/llamer/internal/workflow"
)

const File = "review.js"

type Script struct{ Workflow *workflow.Workflow }

// Load исполняет верхний уровень dir/review.js и останавливает скрипт перед exports.review.
func Load(ctx context.Context, dir string) (*Script, error) { return nil, nil }

// Run исполняет exports.review и возвращается, когда закончились все этапы.
func (s *Script) Run(review *workflow.Review) error { return nil }

// Close снимает незапущенный скрипт; повторный вызов безвреден.
func (s *Script) Close() {}
