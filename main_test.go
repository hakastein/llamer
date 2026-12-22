package main_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

const token = "glpat-...leak"

var llamerBin, noopBins string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "llamer-test-")
	if err != nil {
		panic(err)
	}
	llamerBin = filepath.Join(dir, "llamer")
	noopBins = filepath.Join(dir, "bin")
	if err := os.MkdirAll(noopBins, 0o755); err != nil {
		panic(err)
	}
	// LLAMER_BUILD_FLAGS — флаги сборки llamer, например -race.
	flags := strings.Fields(os.Getenv("LLAMER_BUILD_FLAGS"))
	if out, err := exec.Command("go", append(append([]string{"build"}, flags...), "-o", llamerBin, ".")...).CombinedOutput(); err != nil {
		panic(string(out))
	}
	for _, name := range []string{"claude", "codex"} {
		p := filepath.Join(noopBins, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			panic(err)
		}
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"HOME="+t.TempDir(),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=dev",
		"GIT_AUTHOR_EMAIL=dev@example.com",
		"GIT_COMMITTER_NAME=dev",
		"GIT_COMMITTER_EMAIL=dev@example.com",
	)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v:\n%s", args, out)
	return strings.TrimSpace(string(out))
}

func writeFile(t *testing.T, root, rel, text string) {
	t.Helper()
	full := filepath.Join(root, rel)
	require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
	require.NoError(t, os.WriteFile(full, []byte(text), 0o600))
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}

type obj = map[string]any

var worktreeArgs = []string{"--exclude", "main", "--head", "worktree"}

var resultKeys = []string{
	"version", "input", "head", "ok", "base", "assessment", "findings", "summaries",
	"resolvedThreads", "gaps", "notices", "cost", "limits", "stages", "report", "result", "artifacts",
}

func baseConfig() obj {
	return obj{
		"version":    3,
		"driver":     "claude",
		"drivers":    obj{"claude": obj{"type": "claude"}},
		"skillPaths": []string{"skills"},
		"allow":      []string{"rg"},
		"stages": obj{
			"logic":   obj{"skills": obj{"always": []string{"reviewing"}, "onDemand": []string{"backend"}}, "allow": []string{"git log"}},
			"skeptic": obj{"skills": obj{"always": []string{"refuting"}}},
			"docs":    obj{"task": "Документация.", "paths": []string{"docs/**"}},
		},
	}
}

func withKeys(c obj, kv ...any) obj {
	out := maps.Clone(c)
	for i := 0; i < len(kv); i += 2 {
		out[kv[i].(string)] = kv[i+1]
	}
	return out
}

func makeRepo(t *testing.T, cfg obj) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	runGit(t, root, "init", "-q", "-b", "main")
	data, err := json.MarshalIndent(cfg, "", "  ")
	require.NoError(t, err)
	writeFile(t, root, ".llamer.json", string(data))
	writeFile(t, root, "skills/reviewing/SKILL.md", "---\nname: reviewing\n---\nМетод разбора.\n")
	writeFile(t, root, "skills/refuting/SKILL.md", "---\nname: refuting\n---\nМетод скептика.\n")
	writeFile(t, root, "skills/backend/SKILL.md", "---\nname: backend\ndescription: \"Use when the request touches PHP\"\n---\nСоглашения бэкенда.\n")
	writeFile(t, root, "src/Order.php", "<?php\n\nfunction total() {\n    return 1;\n}\n")
	runGit(t, root, "add", "-A")
	runGit(t, root, "commit", "-q", "-m", "init")

	runGit(t, root, "checkout", "-q", "-b", "feature/dev-7-orders")
	writeFile(t, root, "src/Order.php", "<?php\n\nfunction total() {\n    return 2;\n}\n")
	runGit(t, root, "commit", "-q", "-am", "feature")

	runGit(t, root, "checkout", "-q", "main")
	writeFile(t, root, "src/Foreign.php", "<?php\n\nfunction foreign() {}\n")
	runGit(t, root, "add", "-A")
	runGit(t, root, "commit", "-q", "-m", "main moved on")
	runGit(t, root, "checkout", "-q", "feature/dev-7-orders")

	writeFile(t, root, "src/Order.php", "<?php\n\nfunction total() {\n    return 3;\n}\n")
	writeFile(t, root, "src/Fresh.php", "<?php\n\nfunction fresh() {\n    return 4;\n}\n")
	return root
}

type runResult struct {
	status         int
	stdout, stderr string
	answer         obj
}

func (r *runResult) list(key string) []any {
	l, _ := r.answer[key].([]any)
	return l
}

func gapIDs(r *runResult) []string {
	var ids []string
	for _, g := range r.list("gaps") {
		ids = append(ids, g.(obj)["id"].(string))
	}
	slices.Sort(ids)
	return ids
}

func yamlTopKeys(t *testing.T, stdout string) []string {
	t.Helper()
	var doc yaml.Node
	require.NoError(t, yaml.Unmarshal([]byte(stdout), &doc))
	require.NotEmpty(t, doc.Content)
	var keys []string
	for i := 0; i < len(doc.Content[0].Content); i += 2 {
		keys = append(keys, doc.Content[0].Content[i].Value)
	}
	return keys
}

var started sync.Map

func runLlamer(t *testing.T, root string, args []string, extra map[string]string) *runResult {
	t.Helper()
	if last, ok := started.Load(root); ok && !slices.Contains(args, "--preflight") {
		if wait := time.Until(last.(time.Time).Truncate(time.Second).Add(time.Second)); wait > 0 {
			time.Sleep(wait)
		}
	}
	started.Store(root, time.Now())
	home := t.TempDir()
	codexHome := filepath.Join(home, ".codex")
	writeFile(t, codexHome, "auth.json", `{"auth_mode":"test"}`)
	env := map[string]string{}
	for _, kv := range os.Environ() {
		name, value, _ := strings.Cut(kv, "=")
		env[name] = value
	}
	for _, name := range []string{"CLAUDE_CONFIG_DIR", "GITLAB_URL", "CI_SERVER_URL", "ANTHROPIC_API_KEY", "OPENAI_API_KEY", "CODEX_API_KEY"} {
		delete(env, name)
	}
	maps.Copy(env, map[string]string{
		"HOME":                    home,
		"PATH":                    noopBins + ":" + os.Getenv("PATH"),
		"CLAUDE_CODE_OAUTH_TOKEN": "test-oauth-token-value",
		"CODEX_HOME":              codexHome,
		"TMPDIR":                  home,
		"GITLAB_TOKEN":            token,
		"GIT_CONFIG_NOSYSTEM":     "1",
	})
	maps.Copy(env, extra)
	cmd := exec.Command(llamerBin, args...)
	cmd.Dir = root
	for name, value := range env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	r := &runResult{stdout: stdout.String(), stderr: stderr.String()}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		r.status = exit.ExitCode()
	case err != nil:
		t.Fatal(err)
	}
	if strings.HasPrefix(r.stdout, "version:") {
		require.NoError(t, yaml.Unmarshal([]byte(r.stdout), &r.answer), "stdout:\n%s", r.stdout)
	}
	return r
}

type glRequest struct {
	Method, Path string
	Body         obj
}

type fakeGitlab struct {
	*httptest.Server
	mu       sync.Mutex
	requests []glRequest
}

func (g *fakeGitlab) writes() []glRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []glRequest
	for _, r := range g.requests {
		if r.Method != http.MethodGet {
			out = append(out, r)
		}
	}
	return out
}

func (g *fakeGitlab) all() []glRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests)
}

func startGitlab(t *testing.T, project, iid string, mr obj, changes []obj, versions []obj, discussions []any) *fakeGitlab {
	t.Helper()
	g := &fakeGitlab{}
	prefix := "/api/v4/projects/" + url.PathEscape(project) + "/merge_requests/" + iid
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body obj
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &body)
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		p := r.URL.EscapedPath()
		g.requests = append(g.requests, glRequest{r.Method, p, body})
		reply := func(status int, data any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			if data != nil {
				_ = json.NewEncoder(w).Encode(data)
			}
		}
		if r.Header.Get("PRIVATE-TOKEN") != token {
			reply(401, obj{"message": "401 Unauthorized"})
			return
		}
		sub, ok := strings.CutPrefix(p, prefix)
		switch {
		case !ok:
			reply(404, obj{"message": "404 Not Found"})
		case r.Method == http.MethodGet && sub == "":
			reply(200, mr)
		case r.Method == http.MethodGet && sub == "/changes":
			reply(200, obj{"changes": changes})
		case r.Method == http.MethodGet && sub == "/versions":
			reply(200, versions)
		case r.Method == http.MethodGet && sub == "/discussions":
			if r.URL.Query().Get("page") == "1" {
				reply(200, discussions)
			} else {
				reply(200, []any{})
			}
		default:
			reply(404, obj{"message": "404 Not Found"})
		}
	}))
	t.Cleanup(g.Close)
	return g
}
