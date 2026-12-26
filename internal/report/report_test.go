package report_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hakastein/llamer/internal/domain"
	"github.com/hakastein/llamer/internal/gitlab"
	"github.com/hakastein/llamer/internal/materials"
	"github.com/hakastein/llamer/internal/report"
	artifacts "github.com/hakastein/llamer/internal/reviewartifacts"
	"github.com/hakastein/llamer/internal/workflow"
	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/cost"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	gl "gitlab.com/gitlab-org/api/client-go"
	"go.yaml.in/yaml/v3"
)

const testToken = "glpat-TestSecretToken123456"

var resultKeys = []string{
	"version", "input", "head", "ok", "base", "findings", "comments",
	"resolvedThreads", "gaps", "notices", "cost", "limits", "stages", "report", "result", "artifacts",
}

type fakeRequest struct {
	kind, head, label string
}

func (r fakeRequest) Kind() string    { return r.kind }
func (r fakeRequest) HeadSha() string { return r.head }
func (r fakeRequest) Label() string   { return r.label }

func ptr[T any](v T) *T { return &v }

func sampleMaterials(t *testing.T, diffText string) *materials.Materials {
	t.Helper()
	diff, err := materials.FromText(diffText, "1111111111111111111111111111111111111111", nil)
	require.NoError(t, err)
	return &materials.Materials{
		Diff:        diff,
		RequestDiff: diff,
		TaskAnchors: diff,
		Task: &materials.TaskChanges{
			Kind:    "explicit",
			Bases:   []materials.Base{{Rev: "--base", Sha: "1111111111111111111111111111111111111111"}},
			BaseSha: "1111111111111111111111111111111111111111",
			Diff:    diff,
		},
	}
}

func yamlTopKeys(t *testing.T, text string) []string {
	t.Helper()
	var doc yaml.Node
	require.NoError(t, yaml.Unmarshal([]byte(text), &doc))
	require.NotEmpty(t, doc.Content)
	var keys []string
	for i := 0; i < len(doc.Content[0].Content); i += 2 {
		keys = append(keys, doc.Content[0].Content[i].Value)
	}
	return keys
}

const (
	baseSHA    = "1111111111111111111111111111111111111111"
	headSHA    = "2222222222222222222222222222222222222222"
	sampleDiff = "diff --git a/src/Fresh.php b/src/Fresh.php\n--- /dev/null\n+++ b/src/Fresh.php\n@@ -0,0 +1,2 @@\n+<?php\n+return 1;\n"
)

func finding(id, line int, text string) *domain.Finding {
	return &domain.Finding{ID: id, FindingEvent: domain.FindingEvent{Meta: domain.Meta{Stage: "logic", Driver: "claude-2"},
		File: "src/Fresh.php", Line: line, LineEnd: line, Severity: "major", Text: text}}
}

func TestReportDeliveryDeliver(t *testing.T) {
	t.Setenv("GITLAB_TOKEN", testToken)
	runArt, err := artifacts.Open(t.TempDir(), time.Unix(1700000000, 0))
	require.NoError(t, err)
	var stdout bytes.Buffer
	d := &report.ReportDelivery{Request: fakeRequest{kind: "revisions", head: headSHA, label: "test"}, Artifacts: runArt, Stdout: &stdout}

	d.Deliver(&report.Review{
		Materials: sampleMaterials(t, sampleDiff),
		Stages: []*cost.Stage{
			{Name: "logic", Driver: "claude-2", Reason: "rate_limit", Outcome: &agent.Outcome{
				Model: "claude-sonnet-5-5", Effort: "high", Cost: ptr(0.12), Resume: "claude -p --resume s1",
				Limits: &agent.Limits{Status: ptr("rejected")},
			}},
			{Name: "logic_attempt2", Driver: "codex-1", OK: true, Outcome: &agent.Outcome{
				Model: "gpt-6.2-sol", Effort: "high",
				Limits: &agent.Limits{Status: ptr("allowed"), Windows: map[string]agent.Window{"five_hour": {UsedPercent: 20}}},
			}},
		},
		Outcome: &workflow.Outcome{
			Findings: []*domain.Finding{
				finding(1, 1, "Первая строка.\nВторая строка: токен "+testToken),
				finding(4, 1, "Первая строка.\nВторая строка: токен "+testToken),
				finding(5, 1, "Другое замечание."),
			},
			Comments:    []workflow.Comment{{Text: "Риск высокий."}, {Text: "Всё проверено.", AfterFindings: true}},
			Resolved:    []*domain.Resolve{{ID: "old-thread", Place: "src/Order.php:4", Reason: "исправлено"}},
			Gaps:        []string{"не проверено"},
			Notices:     []string{"необязательный этап сорвался"},
			NotLaunched: []string{"tests"},
		},
	})

	out := stdout.String()
	assert.Equal(t, resultKeys, yamlTopKeys(t, out))
	resultFile, err := os.ReadFile(filepath.Join(runArt.Path, report.ResultFile))
	require.NoError(t, err)
	assert.Equal(t, out, string(resultFile))
	reportFile, err := os.ReadFile(filepath.Join(runArt.Path, report.ReportFile))
	require.NoError(t, err)
	assert.NotContains(t, string(reportFile), testToken)
	assert.Contains(t, string(reportFile), "Риск высокий.")
	assert.NotContains(t, out, testToken)
	assert.Contains(t, out, "text: |-\n")

	var got struct {
		Version         int                      `yaml:"version"`
		OK              bool                     `yaml:"ok"`
		Findings        []struct{ ID int }       `yaml:"findings"`
		Comments        []string                 `yaml:"comments"`
		ResolvedThreads []map[string]string      `yaml:"resolvedThreads"`
		Gaps            []string                 `yaml:"gaps"`
		Notices         []string                 `yaml:"notices"`
		Limits          map[string]*agent.Limits `yaml:"limits"`
		Stages          []map[string]any         `yaml:"stages"`
	}
	require.NoError(t, yaml.Unmarshal([]byte(out), &got))
	assert.Equal(t, 4, got.Version)
	assert.True(t, got.OK)
	assert.Equal(t, []struct{ ID int }{{1}, {5}}, got.Findings)
	assert.Equal(t, []string{"Риск высокий.", "Всё проверено."}, got.Comments)
	assert.Equal(t, []map[string]string{{"id": "old-thread", "place": "src/Order.php:4", "reason": "исправлено"}}, got.ResolvedThreads)
	assert.Equal(t, []string{"не проверено"}, got.Gaps)
	assert.Equal(t, []string{"необязательный этап сорвался"}, got.Notices)
	assert.Contains(t, got.Limits, "claude-2")
	assert.Contains(t, got.Limits, "codex-1")

	require.Len(t, got.Stages, 3)
	for key, want := range map[string]any{"name": "logic", "launched": true, "driver": "claude-2", "ok": false, "reason": "rate_limit", "usd": 0.12, "resume": "claude -p --resume s1"} {
		assert.Equal(t, want, got.Stages[0][key], key)
	}
	assert.Equal(t, []any{"logic_attempt2", true, true}, []any{got.Stages[1]["name"], got.Stages[1]["launched"], got.Stages[1]["ok"]})
	assert.Nil(t, got.Stages[1]["usd"])
	for key, value := range got.Stages[2] {
		switch key {
		case "name":
			assert.Equal(t, "tests", value)
		case "launched":
			assert.Equal(t, false, value)
		default:
			assert.Nil(t, value, key)
		}
	}
	assert.Contains(t, got.Stages[2], "driver")
}

func TestCollectDropped(t *testing.T) {
	t.Parallel()
	findings := []*domain.Finding{
		{ID: 1, FindingEvent: domain.FindingEvent{File: "a.php", Line: 1, Text: "kept"}, Verdicted: true},
		{ID: 2, FindingEvent: domain.FindingEvent{File: "a.php", Line: 1, Text: "dup"}, DuplicateOf: 1, DuplicateReason: "same"},
		{ID: 3, FindingEvent: domain.FindingEvent{File: "b.php", Line: 2, Text: "false positive"}, Verdicted: true, Refuted: true, RefuteReason: "guarded"},
	}

	lines := report.CollectDropped(findings)
	assert.Len(t, lines, 4)
}

func TestReportDeliveryFailureAndNothingOwn(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	runArt, err := artifacts.Open(dir, time.Unix(1700000001, 0))
	require.NoError(t, err)

	var stdout bytes.Buffer
	d := &report.ReportDelivery{
		Request:   fakeRequest{kind: "revisions", head: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", label: "fail"},
		Artifacts: runArt,
		Stdout:    &stdout,
	}
	d.DeliverFailure(report.Failure{Reason: "rate_limit", Detail: "quota"}, []*cost.Stage{{
		Name: "assess", Driver: "claude", OK: false, Reason: "rate_limit",
		Outcome: &agent.Outcome{Limits: &agent.Limits{Status: ptr("rejected")}},
	}})

	var failDoc struct {
		OK      bool `yaml:"ok"`
		Failure struct {
			Reason string  `yaml:"reason"`
			Detail *string `yaml:"detail"`
		} `yaml:"failure"`
		Limits map[string]*agent.Limits `yaml:"limits"`
	}
	require.NoError(t, yaml.Unmarshal(stdout.Bytes(), &failDoc))
	assert.False(t, failDoc.OK)
	assert.Equal(t, "rate_limit", failDoc.Failure.Reason)
	require.NotNil(t, failDoc.Failure.Detail)
	assert.Equal(t, "quota", *failDoc.Failure.Detail)
	assert.Contains(t, failDoc.Limits, "claude")

	// DeliverNothingOwn сохраняет полный набор ключей результата.
	stdout.Reset()
	m := sampleMaterials(t, "")
	d.DeliverNothingOwn(m.Task, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	assert.Equal(t, resultKeys, yamlTopKeys(t, stdout.String()))
}

func TestFailureForStage(t *testing.T) {
	t.Parallel()
	err := fmt.Errorf("данные этапа: %w", &workflow.StageError{Stage: "logic", Reason: "rate_limit", ResetsAt: ptr(int64(1700000000))})
	assert.Equal(t, report.Failure{Reason: "rate_limit", Detail: err.Error(), ResetsAt: ptr(int64(1700000000))}, report.FailureFor(err))
}

func TestFailureForScript(t *testing.T) {
	t.Parallel()
	assert.Equal(t, report.Failure{Reason: "script", Detail: "boom"}, report.FailureFor(errors.New("boom")))
}

func TestLogCost(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	known := 0.25
	report.LogCost(dir, []*cost.Stage{
		{Name: "assess", Driver: "claude", OK: true, Outcome: &agent.Outcome{Model: "claude-sonnet-5-5", Effort: "medium", Cost: &known, Turns: 2, ContextTokens: 5000}},
		{Name: "logic", Driver: "codex", OK: true, Outcome: &agent.Outcome{Model: "gpt-unknown", Effort: "high", Cost: nil, Turns: 3, ContextTokens: 300000}},
	}, 1500)

	data, err := os.ReadFile(filepath.Join(dir, "cost.json"))
	require.NoError(t, err)
	var parsed struct {
		Stages []struct {
			Name          string   `json:"name"`
			Cost          *float64 `json:"cost"`
			ContextTokens int64    `json:"contextTokens"`
			OK            bool     `json:"ok"`
		} `json:"stages"`
		Total struct {
			USD float64 `json:"usd"`
		} `json:"total"`
	}
	require.NoError(t, json.Unmarshal(data, &parsed))
	require.Len(t, parsed.Stages, 2)
	require.NotNil(t, parsed.Stages[0].Cost)
	assert.InDelta(t, 0.25, *parsed.Stages[0].Cost, 1e-9)
	assert.Nil(t, parsed.Stages[1].Cost)
	assert.Equal(t, int64(300000), parsed.Stages[1].ContextTokens)
	assert.InDelta(t, 0.25, parsed.Total.USD, 1e-9)
}

type recordedReq struct {
	Method string
	Path   string
	Token  string
	Body   map[string]any
}

type fakeGitlab struct {
	*httptest.Server
	mu             sync.Mutex
	requests       []recordedReq
	failDiscussion bool
}

func (g *fakeGitlab) writes() []recordedReq {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []recordedReq
	for _, r := range g.requests {
		if r.Method != http.MethodGet {
			out = append(out, r)
		}
	}
	return out
}

func startFakeGitlab(t *testing.T, project, iid, baseSHA, headSHA string) *fakeGitlab {
	t.Helper()
	g := &fakeGitlab{}
	prefix := "/api/v4/projects/" + url.PathEscape(project) + "/merge_requests/" + iid
	created := 0
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &body)
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		p := r.URL.EscapedPath()
		g.requests = append(g.requests, recordedReq{r.Method, p, r.Header.Get("PRIVATE-TOKEN"), body})
		reply := func(status int, data any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			if data != nil {
				_ = json.NewEncoder(w).Encode(data)
			}
		}
		if r.Header.Get("PRIVATE-TOKEN") != testToken {
			reply(401, map[string]any{"message": "401 Unauthorized"})
			return
		}
		sub, ok := strings.CutPrefix(p, prefix)
		switch {
		case !ok:
			reply(404, map[string]any{"message": "not found"})
		case r.Method == http.MethodGet && sub == "/versions":
			reply(200, []map[string]any{{"head_commit_sha": headSHA, "base_commit_sha": baseSHA, "start_commit_sha": baseSHA}})
		case r.Method == http.MethodPost && sub == "/discussions":
			if g.failDiscussion {
				reply(422, map[string]any{"message": "unprocessable"})
				return
			}
			created++
			kind, pos := "DiscussionNote", body["position"]
			if pos != nil {
				kind = "DiffNote"
			}
			reply(201, map[string]any{"id": fmt.Sprintf("new-%d", created), "notes": []map[string]any{{"id": created, "type": kind, "position": pos}}})
		case r.Method == http.MethodPost && sub == "/notes":
			reply(201, map[string]any{"id": 100 + len(g.requests)})
		case r.Method == http.MethodPut && strings.HasPrefix(sub, "/discussions/"):
			reply(200, map[string]any{"resolved": true})
		case r.Method == http.MethodDelete && strings.HasPrefix(sub, "/notes/"):
			reply(204, nil)
		default:
			reply(404, map[string]any{"message": "not found"})
		}
	}))
	t.Cleanup(g.Close)
	return g
}

func TestGitlabDeliveryPublishesInOrder(t *testing.T) {
	t.Setenv("GITLAB_TOKEN", testToken)
	srv := startFakeGitlab(t, "group/demo", "7", baseSHA, headSHA)
	mr, err := gitlab.NewMergeRequest(t.Context(), gitlab.Ref{URL: srv.URL, ProjectPath: "group/demo", IID: "7"}, testToken)
	require.NoError(t, err)

	d := &report.GitlabDelivery{MR: mr, RunPath: t.TempDir()}
	unpublished, failures := d.Deliver(&report.Review{
		Materials: sampleMaterials(t, sampleDiff), MarkSha: headSHA,
		Outcome: &workflow.Outcome{
			Findings: []*domain.Finding{finding(1, 1, "утечка "+testToken)},
			Comments: []workflow.Comment{{Text: gitlab.StatusMarker + "\nРиск."}, {Text: "Сводка " + testToken, AfterFindings: true}},
			Resolved: []*domain.Resolve{{ID: "old-thread", Place: "src/Order.php:4", Reason: "починено"}},
		},
	})
	assert.Empty(t, unpublished)
	assert.Empty(t, failures)

	writes := srv.writes()
	require.Len(t, writes, 5)
	text := func(i int) string { body, _ := writes[i].Body["body"].(string); return body }
	assert.True(t, strings.HasPrefix(text(0), gitlab.CommentMarker), text(0))
	assert.Contains(t, text(0), "Риск.")
	assert.True(t, strings.HasSuffix(writes[1].Path, "/discussions/old-thread"), writes[1].Path)
	assert.Equal(t, true, writes[1].Body["resolved"])
	assert.True(t, strings.HasSuffix(writes[2].Path, "/discussions"), writes[2].Path)
	assert.Contains(t, text(2), "утечка")
	assert.True(t, strings.HasPrefix(text(3), gitlab.CommentMarker), text(3))
	assert.Contains(t, text(3), "Сводка")
	assert.True(t, strings.HasPrefix(text(4), gitlab.StatusMarker), text(4))
	assert.Contains(t, text(4), "src/Fresh.php")
	for i := range writes {
		assert.NotContains(t, text(i), testToken)
	}

	position, ok := writes[2].Body["position"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "src/Fresh.php", position["new_path"])
	assert.Equal(t, headSHA, position["head_sha"])
	assert.Equal(t, "new", position["line_range"].(map[string]any)["start"].(map[string]any)["type"])
}

func TestRevisionMarkOnlyForCompleteReview(t *testing.T) {
	t.Setenv("GITLAB_TOKEN", testToken)
	for name, c := range map[string]struct {
		outcome     workflow.Outcome
		unpublished bool
		marks       []string
	}{
		"complete":            {outcome: workflow.Outcome{}, marks: []string{headSHA}},
		"notices":             {outcome: workflow.Outcome{Notices: []string{"необязательный этап сорвался"}}, marks: []string{headSHA}},
		"gaps":                {outcome: workflow.Outcome{Gaps: []string{"не проверено"}}},
		"unpublished finding": {outcome: workflow.Outcome{Findings: []*domain.Finding{finding(1, 1, "замечание")}}, unpublished: true},
	} {
		t.Run(name, func(t *testing.T) {
			srv := startFakeGitlab(t, "group/demo", "7", baseSHA, headSHA)
			srv.failDiscussion = c.unpublished
			mr, err := gitlab.NewMergeRequest(t.Context(), gitlab.Ref{URL: srv.URL, ProjectPath: "group/demo", IID: "7"}, testToken)
			require.NoError(t, err)
			d := &report.GitlabDelivery{MR: mr, RunPath: t.TempDir()}
			unpublished, _ := d.Deliver(&report.Review{Materials: sampleMaterials(t, sampleDiff), MarkSha: headSHA, Outcome: &c.outcome})
			assert.Equal(t, c.unpublished, len(unpublished) > 0)

			writes := srv.writes()
			require.NotEmpty(t, writes)
			status, _ := writes[len(writes)-1].Body["body"].(string)
			require.True(t, strings.HasPrefix(status, gitlab.StatusMarker), status)
			assert.Equal(t, c.marks, gitlab.CollectRevisionMarks([]string{status}))
			for _, f := range unpublished {
				assert.Contains(t, status, f.At())
			}
		})
	}
}

func TestGitlabDeliveryNothingOwn(t *testing.T) {
	t.Parallel()
	const project, iid = "group/demo", "7"
	srv := startFakeGitlab(t, project, iid, baseSHA, headSHA)
	mr, err := gitlab.NewMergeRequest(context.Background(), gitlab.Ref{URL: srv.URL, ProjectPath: project, IID: iid}, testToken)
	require.NoError(t, err)

	// Без --since-last — публикуется одна заметка-статус с меткой ревизии.
	m := sampleMaterials(t, "")
	d := &report.GitlabDelivery{MR: mr, RunPath: t.TempDir()}
	assert.Empty(t, d.DeliverNothingOwn(m.Task, headSHA))
	writes := srv.writes()
	require.Len(t, writes, 1)
	body := writes[0].Body["body"].(string)
	assert.True(t, strings.HasPrefix(body, gitlab.StatusMarker))
	assert.Equal(t, []string{headSHA}, gitlab.CollectRevisionMarks([]string{body}))

	// С --since-last — в MR ничего нового не пишется.
	m.Task.Since = headSHA
	before := len(srv.writes())
	assert.Empty(t, d.DeliverNothingOwn(m.Task, headSHA))
	assert.Len(t, srv.writes(), before)
}

func TestThreadPositionRenamedFile(t *testing.T) {
	t.Parallel()
	diff, err := materials.FromMergeDiff([]*gl.MergeRequestDiff{{
		OldPath:     "src/Old.php",
		NewPath:     "src/New.php",
		RenamedFile: true,
		Diff:        "@@ -18,3 +18,4 @@\n 18\n 19\n 20\n+21\n",
	}}, "1111111111111111111111111111111111111111", t.TempDir())
	require.NoError(t, err)

	version := &gl.MergeRequestDiffVersion{
		BaseCommitSHA:  "1111111111111111111111111111111111111111",
		StartCommitSHA: "1111111111111111111111111111111111111111",
		HeadCommitSHA:  "2222222222222222222222222222222222222222",
	}
	pos, err := report.ThreadPosition("src/New.php", 21, 21, false, diff, version)
	require.NoError(t, err)
	assert.Equal(t, "src/New.php", *pos.NewPath)
	assert.Equal(t, "src/Old.php", *pos.OldPath)
	require.NotNil(t, pos.NewLine)
	assert.Equal(t, int64(21), *pos.NewLine)
}
