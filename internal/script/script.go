// Package script исполняет скрипт процесса ревью: SDK, перевод вызовов в workflow и ошибок обратно в строки скрипта.
package script

import (
	"context"

	"github.com/hakastein/llamer/internal/materials"
	"github.com/hakastein/llamer/internal/workflow"
)

// Script — загруженный скрипт. Workflow — проверенные объявления.
type Script struct{ Workflow *workflow.Workflow }

// Load исполняет верхний уровень dir/review.js и останавливает скрипт перед exports.review.
// Отмена ctx прерывает скрипт и после Load.
func Load(ctx context.Context, dir string) (*Script, error) {
	return &Script{Workflow: &workflow.Workflow{}}, nil
}

// Run исполняет exports.review и возвращается, когда закончились все этапы.
func (s *Script) Run(review *workflow.Review, m *materials.Materials) error { return nil }

// Close снимает незапущенный скрипт; повторный вызов безвреден.
func (s *Script) Close() {}

// Error — ошибка скрипта или ошибка LLaMer на его вызов. File — путь от каталога скрипта.
type Error struct {
	File string
	Line int
	err  error
}

func (e *Error) Error() string { return "" }

func (e *Error) Unwrap() error { return e.err }
