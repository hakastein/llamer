// Package review — запуск ревью: проверка окружения, вход, материалы, этапы и доставка результата.
package review

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hakastein/llamer/internal/artifacts"
	"github.com/hakastein/llamer/internal/config"
	"github.com/hakastein/llamer/internal/git"
	"github.com/hakastein/llamer/internal/gitlab"
	"github.com/hakastein/llamer/internal/harness"
	"github.com/hakastein/llamer/internal/logx"
	"github.com/hakastein/llamer/internal/materials"
	"github.com/hakastein/llamer/internal/report"
	reviewartifacts "github.com/hakastein/llamer/internal/reviewartifacts"
	"github.com/hakastein/llamer/internal/runenv"
	"github.com/hakastein/llamer/internal/script"
	"github.com/hakastein/llamer/internal/stages"
	"github.com/hakastein/llamer/internal/workflow"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/prices"
	"github.com/hakastein/smith/router"
	"github.com/hakastein/smith/skills"
	"go.yaml.in/yaml/v3"
)

// Options — разобранные аргументы ревью.
type Options struct {
	Publish, DryRun, SinceLast, Preflight bool
	Input                                 string // gitlab или revisions
	MR, Base, Head, Config                string
	PublishTo                             string
	Exclude                               []string
	Data                                  map[string]string
}

type gap = drivers.Gap

type emptyFS struct{}

func (emptyFS) Open(string) (fs.File, error) { return nil, fs.ErrNotExist }

// ready — итог проверки окружения.
type ready struct {
	root      string
	config    *config.Config
	script    *script.Script
	readiness *router.Readiness
	library   *skills.Library
	gaps      []gap
	notices   []gap
}

func gitlabGaps(o *Options, env map[string]string) []gap {
	var gaps []gap
	if env["GITLAB_TOKEN"] == "" {
		gaps = append(gaps, gap{ID: "gitlab-token", Message: "не задан GITLAB_TOKEN — merge request не прочитать и не опубликовать"})
	}
	if ref, err := gitlab.ParseRef(o.MR, env); err != nil {
		gaps = append(gaps, gap{ID: "mr-ref", Message: err.Error()})
	} else if ref.URL == "" {
		gaps = append(gaps, gap{ID: "gitlab-url", Message: "адрес GitLab неизвестен: передайте полную ссылку на MR или задайте " + strings.Join(gitlab.URLEnv, " или ")})
	}
	return gaps
}

func workflowRoutes(w *workflow.Workflow, cfg *config.Config) []string {
	var routes []string
	for _, st := range w.Stages {
		route := st.Route
		if route == "" {
			route = cfg.Driver
		}
		if len(cfg.Graph.Leaves(route)) > 0 && !slices.Contains(routes, route) {
			routes = append(routes, route)
		}
	}
	return routes
}

func workflowSkills(w *workflow.Workflow) []string {
	var names []string
	for _, st := range w.Stages {
		for _, name := range st.Skills {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names
}

// checkReadiness — пробелы окружения: git, конфиг, скрипт, данные, драйверы, скиллы, файлы промптов, GitLab.
func checkReadiness(ctx context.Context, cwd string, o *Options, factories map[string]drivers.Factory, env map[string]string) (*ready, error) {
	root, err := git.RepoRoot(ctx, cwd)
	if err != nil {
		return &ready{gaps: []gap{{ID: "git", Message: "git не нашёл репозиторий в " + cwd + " (" + git.FirstLine(err) + ")"}}}, nil
	}
	file := filepath.Join(root, config.File)
	if o.Config != "" {
		file = runenv.Resolve(cwd, o.Config)
	}
	cfg, err := config.Load(file, factories, env)
	if err != nil {
		var cfgErr *config.Error
		if !errors.As(err, &cfgErr) {
			return nil, err
		}
		return &ready{root: root, gaps: []gap{{ID: "config", Message: cfgErr.Error()}}}, nil
	}
	loaded, err := script.Load(ctx, filepath.Join(root, artifacts.Dir, "workflows"))
	if err != nil {
		return nil, &runenv.InputError{Message: err.Error()}
	}
	loaded.Workflow.Level = cfg.Level
	for _, name := range slices.Sorted(maps.Keys(o.Data)) {
		if err := loaded.Workflow.SetData(name, o.Data[name]); err != nil {
			loaded.Close()
			return nil, &runenv.InputError{Message: err.Error()}
		}
	}

	skillPaths := slices.Clone(cfg.SkillPaths)
	projectSkills := filepath.Join(root, artifacts.Dir, "skills")
	if info, err := os.Stat(projectSkills); err == nil && info.IsDir() && !slices.Contains(skillPaths, projectSkills) {
		skillPaths = append(skillPaths, projectSkills)
	}
	cfg.SkillPaths = skillPaths

	// Claude Code называет цену сам, остальным драйверам её считает smith по каталогу.
	if !o.Preflight && cfg.NeedsPrices(workflowRoutes(loaded.Workflow, cfg)) {
		graph, err := cfg.WithPrices(loadPrices(ctx, cfg.Prices))
		if err != nil {
			loaded.Close()
			return nil, err
		}
		cfg.Graph = graph
	}

	var gaps []gap
	library, libErr := skills.LoadLibrary(emptyFS{}, skillPaths)
	if libErr != nil {
		gaps = append(gaps, gap{ID: "skills", Message: libErr.Error()})
	}

	stageReady := stages.Check(ctx, loaded.Workflow, cfg, library, env)
	gaps = append(gaps, stageReady.Gaps...)
	notices := slices.Clone(stageReady.Notices)
	if o.Input == "gitlab" {
		gaps = append(gaps, gitlabGaps(o, env)...)
	}
	if gaps == nil {
		gaps = []gap{}
	}
	if notices == nil {
		notices = []gap{}
	}
	return &ready{
		root:      root,
		config:    cfg,
		script:    loaded,
		readiness: stageReady.Profiles,
		library:   library,
		gaps:      gaps,
		notices:   notices,
	}, nil
}

// loadPrices читает справочник цен LiteLLM с адреса http(s) или из файла source; nil — справочник не загружен.
func loadPrices(ctx context.Context, source string) prices.Catalog {
	var catalog prices.Catalog
	var err error
	if strings.HasPrefix(source, "https://") || strings.HasPrefix(source, "http://") {
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		var data []byte
		if data, err = prices.Fetch(ctx, http.DefaultClient, source); err == nil {
			catalog, err = prices.Parse(data)
		}
	} else {
		catalog, err = prices.Load(source)
	}
	if err != nil {
		logx.Log("цены моделей не загружены (" + err.Error() + "), цена этапов неизвестна")
		return nil
	}
	return catalog
}

type run struct {
	ctx       context.Context
	options   *Options
	ready     *ready
	env       *runenv.Env
	artifacts *reviewartifacts.Run
	stdout    io.Writer
}

func (r *run) openRequest() (request, error) {
	o := r.options
	if o.Input == "gitlab" {
		return openGitlab(r.ctx, o.MR, r.env.Vars, r.ready.root, o.Exclude)
	}
	return openRevisions(r.ctx, r.ready.root, o.Base, o.Head, o.Exclude)
}

func (r *run) review() (bool, error) {
	cfg, library, loaded := r.ready.config, r.ready.library, r.ready.script
	req, err := r.openRequest()
	if err != nil {
		return false, err
	}
	var delivery report.Delivery
	if r.options.Publish {
		delivery = &report.GitlabDelivery{MR: req.(*gitlabRequest).mr, RunPath: r.artifacts.Path}
	} else {
		delivery = &report.ReportDelivery{Request: req, Artifacts: r.artifacts, Stdout: r.stdout}
	}
	t, err := openTree(r.ctx, req, r.ready.root)
	if err != nil {
		return false, err
	}
	defer t.close()

	scope, err := materials.PlanReviewScope(r.ctx, req, t.path, r.options.SinceLast)
	// Отмена ctx тоже приходит ошибкой git.
	if r.ctx.Err() != nil {
		return false, r.ctx.Err()
	}
	if err != nil {
		var scopeErr *materials.TaskChangesError
		if !errors.As(err, &scopeErr) {
			return false, err
		}
		// Дифф реквеста вместо изменений задачи — разбор чужого кода, ради отказа
		// от которого они и считаются: без них ревью не идёт вовсе.
		logx.Log("изменения задачи не вычислены: " + scopeErr.Message + " — ревью не запускается")
		delivery.DeliverFailure(report.Failure{Reason: "scope", Detail: scopeErr.Message}, nil)
		return false, nil
	}
	if scope.NothingOwn {
		logx.Log("изменений нет: голова ничего не добавляет к базе, этапы не запускаются")
		delivery.DeliverNothingOwn(scope.Task, req.HeadSha())
		return true, nil
	}

	m, err := materials.Gather(r.ctx, req, t.path, scope, r.artifacts.SaveDiff)
	if err != nil {
		return false, err
	}
	sharedDir := filepath.Join(r.env.Tmp, "shared")
	if err := os.MkdirAll(sharedDir, 0o777); err != nil {
		return false, err
	}
	if err := r.env.Wrapper(harness.Name, harness.Subcommand); err != nil {
		return false, err
	}
	rt, err := r.env.Router(cfg.Graph, r.ready.readiness, library, workflowSkills(loaded.Workflow), r.artifacts.Path)
	if err != nil {
		return false, err
	}
	runner := &stages.Runner{
		Artifacts: r.artifacts,
		Router:    rt,
		Readiness: r.ready.readiness,
		Materials: m,
		Library:   library,
		Config:    cfg,
		Commands:  loaded.Workflow.Commands,
		SharedDir: sharedDir,
	}
	wfReview := workflow.NewReview(loaded.Workflow, runner, r.artifacts.JournalDir())

	runErr := loaded.Run(wfReview, m)
	outcome, outErr := wfReview.Outcome()
	var scriptErr *script.Error
	switch {
	case r.ctx.Err() != nil:
		return false, r.ctx.Err()
	case errors.As(runErr, &scriptErr):
		logx.Log("ревью не выполнено: " + runErr.Error())
		delivery.DeliverFailure(report.FailureFor(runErr), wfReview.Attempts())
		report.LogCost(r.artifacts.Path, wfReview.Attempts(), logx.SinceStart())
		return false, nil
	case runErr != nil:
		return false, runErr
	case outErr != nil:
		logx.Log("ревью не выполнено: " + outErr.Error())
		delivery.DeliverFailure(report.FailureFor(outErr), wfReview.Attempts())
		report.LogCost(r.artifacts.Path, wfReview.Attempts(), logx.SinceStart())
		return false, nil
	}

	rep := &report.Review{
		Outcome:   outcome,
		Materials: m,
		Stages:    wfReview.Attempts(),
		MarkSha:   req.HeadSha(),
		ElapsedMs: logx.SinceStart(),
	}
	unpublished, failures := delivery.Deliver(rep)
	for _, line := range rep.Repeats() {
		logx.Log(line)
	}
	for _, line := range report.CollectDropped(wfReview.State().Findings) {
		logx.Log(line)
	}
	for _, notice := range rep.Notices() {
		logx.Log(notice)
	}
	for _, g := range rep.Gaps(unpublished) {
		logx.Log("ревью неполное: " + g)
	}
	report.LogCost(r.artifacts.Path, wfReview.Attempts(), logx.SinceStart())
	// Сорванный обязательный этап — неполное ревью, даже если отчёт доставлен.
	return len(failures) == 0 && !outcome.Failed, nil
}

// Main — ревью или, с Preflight, только проверка окружения; factories — драйверы, которые может назвать конфиг.
func Main(ctx context.Context, options *Options, factories map[string]drivers.Factory, stdout io.Writer) (bool, error) {
	vars, order := runenv.Environ()
	cwd, err := os.Getwd()
	if err != nil {
		return false, err
	}
	rd, err := checkReadiness(ctx, cwd, options, factories, vars)
	if err != nil {
		return false, err
	}
	if rd.script != nil {
		defer rd.script.Close()
	}
	// Пробел от проверки, сорванной сигналом, — не пробел окружения.
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	ok := len(rd.gaps) == 0
	if options.Preflight {
		gaps, notices := rd.gaps, rd.notices
		if gaps == nil {
			gaps = []gap{}
		}
		if notices == nil {
			notices = []gap{}
		}
		enc := yaml.NewEncoder(stdout)
		enc.SetIndent(2)
		return ok, enc.Encode(struct {
			Version int   `yaml:"version"`
			OK      bool  `yaml:"ok"`
			Gaps    []gap `yaml:"gaps"`
			Notices []gap `yaml:"notices"`
		}{report.Version, ok, gaps, notices})
	}
	if !ok {
		return false, runenv.NotReady(rd.gaps)
	}
	logx.Log("конфиг: " + rd.config.Source)
	runArtifacts, err := reviewartifacts.Open(rd.root, logx.StartedAt)
	if err != nil {
		return false, err
	}
	logx.Log("артефакты запуска: " + runArtifacts.Path)
	env, err := runenv.Open(vars, order)
	if err != nil {
		return false, err
	}
	var once sync.Once
	var cleanErr error
	cleanUp := func() {
		once.Do(func() {
			cleanErr = env.Close()
			if err := runArtifacts.RedactJournals(); err != nil {
				cleanErr = errors.Join(cleanErr, fmt.Errorf("журналы запуска не вымараны: %w", err))
				logx.Logf("журналы запуска не вымараны (%s) — в артефактах могут остаться секреты", err)
			}
			logx.Log("артефакты запуска: " + runArtifacts.Path)
		})
	}
	defer cleanUp()
	ok, err = (&run{ctx: ctx, options: options, ready: rd, env: env, artifacts: runArtifacts, stdout: stdout}).review()
	cleanUp()
	if err == nil && cleanErr != nil {
		return false, cleanErr
	}
	return ok, err
}
