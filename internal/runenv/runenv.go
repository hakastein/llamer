// Package runenv — переменные окружения, временный каталог и драйверы этапов.
package runenv

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/hakastein/llamer/internal/logx"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/router"
	"github.com/hakastein/smith/skills"
)

// InputError — ошибка входных данных: пользователь видит только Message.
type InputError struct{ Message string }

func (e *InputError) Error() string { return e.Message }

// Environ — окружение процесса: значения и порядок имён.
func Environ() (map[string]string, []string) {
	env := map[string]string{}
	var order []string
	for _, entry := range os.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		if _, seen := env[name]; !seen {
			order = append(order, name)
		}
		env[name] = value
	}
	return env, order
}

// Resolve — путь из аргумента относительно cwd.
func Resolve(cwd, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(cwd, path)
}

func NotReady(gaps []drivers.Gap) error {
	lines := make([]string, len(gaps))
	for i, g := range gaps {
		lines[i] = "- " + g.Message
	}
	return &InputError{"ревью не запущено, окружение не готово:\n" + strings.Join(lines, "\n")}
}

// Env владеет временным каталогом Tmp. В нём лежат копии учётных данных: Close обязателен.
type Env struct {
	Vars  map[string]string
	Order []string
	Tmp   string
	// Bin — каталог команд этапа, первым в PATH этапа: пустой, но не пустая
	// строка — та значила бы текущий каталог.
	Bin string
}

// Open создаёт временный каталог с пустым каталогом команд этапа.
func Open(vars map[string]string, order []string) (*Env, error) {
	tmp, err := os.MkdirTemp("", "llamer-run-")
	if err != nil {
		return nil, err
	}
	e := &Env{Vars: vars, Order: order, Tmp: tmp, Bin: filepath.Join(tmp, "bin")}
	if err := os.MkdirAll(e.Bin, 0o777); err != nil {
		return nil, errors.Join(err, e.Close())
	}
	return e, nil
}

// Close — удаляет временный каталог; неудача — ошибка: в нём копии учётных данных.
func (e *Env) Close() error {
	if err := os.RemoveAll(e.Tmp); err != nil {
		err = fmt.Errorf("временный каталог с копиями учётных данных не удалён: %w", err)
		logx.Log(err.Error())
		return err
	}
	return nil
}

// Wrapper пишет в каталог команд этапа скрипт name, который вызывает текущий бинарник с аргументами args.
func (e *Env) Wrapper(name string, args ...string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	script := "#!/bin/sh\nexec " + shellescape.Quote(exe)
	for _, arg := range args {
		script += " " + shellescape.Quote(arg)
	}
	script += " \"$@\"\n"
	path := filepath.Join(e.Bin, name)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		return err
	}
	return os.Chmod(path, 0o755)
}

// Router создаёт роутер по графу graph и проверке готовности ready; скиллы skillNames из
// library копируются в <runPath>/stage-plugin.
func (e *Env) Router(graph *router.Graph, ready *router.Readiness, library *skills.Library, skillNames []string, runPath string) (*router.Router, error) {
	setup := drivers.Setup{Env: e.Vars, EnvOrder: e.Order, StageBin: e.Bin, Tmp: e.Tmp, Logger: logx.Logger}
	if len(skillNames) > 0 {
		var err error
		if setup.RunSkills, err = library.Materialize(filepath.Join(runPath, "stage-plugin"), skillNames); err != nil {
			return nil, err
		}
	}
	return router.New(graph, ready, setup, time.Now)
}
