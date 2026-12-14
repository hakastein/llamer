package report_test

import (
	"bytes"
	"context"
	"encoding/json"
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
	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/cost"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	gl "gitlab.com/gitlab-org/api/client-go"
	"go.yaml.in/yaml/v3"
)

const testToken = "glpat-TestSecretToken123456"

var resultKeys = []string{
	"version", "input", "head", "ok", "base", "assessment", "findings", "summaries",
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

func TestShortfall(t *testing.T) {
	t.Parallel()
	// Срыв экземпляра при отработавшем этапе — notice, не gap, Failed == 0.
	r := &report.Review{
		Journal: &domain.State{
			Assessment: &domain.Assessment{Nature: "behavioral", Risk: "low", Level: 1, Reason: "ok"},
			Failures:   []*domain.StageFailed{{Meta: domain.Meta{Stage: "logic·codex"}, Key: "logic", Reason: "rate_limit"}},
		},
		Done: map[string]bool{"logic": true},
	}
	sf := r.Shortfall(nil)
	assert.Equal(t, 0, sf.Failed)
	assert.Empty(t, sf.Gaps)
	assert.Len(t, sf.Notices, 1)
	assert.Len(t, sf.Author, 1)

	// Срыв единственного экземпляра, Stop, находка без вердикта, нет оценки, битые строки, неопубликованная находка.
	unpub := &domain.Finding{ID: 2, FindingEvent: domain.FindingEvent{File: "src/A.php", Line: 5, LineEnd: 5, Severity: "major", Text: "bug"}}
	r2 := &report.Review{
		Journal: &domain.State{
			Assessment:   nil,
			SkippedLines: 3,
			Stopped:      []*domain.Stop{{Meta: domain.Meta{Stage: "comments"}, Reason: "too large"}},
			Failures:     []*domain.StageFailed{{Meta: domain.Meta{Stage: "quality"}, Key: "quality", Reason: "died"}},
			Findings: []*domain.Finding{
				{ID: 1, FindingEvent: domain.FindingEvent{File: "src/A.php", Line: 1, LineEnd: 1, Severity: "major", Text: "unverified"}},
			},
		},
		Done: map[string]bool{},
	}
	sf2 := r2.Shortfall([]*domain.Finding{unpub})
	assert.Equal(t, 1, sf2.Failed)
	assert.Len(t, sf2.Gaps, 6)
	assert.Len(t, sf2.Author, 1)
	assert.Empty(t, sf2.Notices)
}

func TestStatusRevisionMark(t *testing.T) {
	t.Parallel()
	const head = "abcdef1234567890abcdef1234567890abcdef12"
	clean := func() *report.Review {
		return &report.Review{
			Journal: &domain.State{
				Assessment: &domain.Assessment{Nature: "behavioral", Risk: "low", Level: 1},
			},
			Done:    map[string]bool{"logic": true},
			MarkSha: head,
		}
	}

	assert.Equal(t, []string{head}, gitlab.CollectRevisionMarks([]string{clean().Status(nil)}))

	withFail := clean()
	withFail.Journal.Failures = []*domain.StageFailed{{Meta: domain.Meta{Stage: "quality"}, Key: "quality", Reason: "died"}}
	assert.Empty(t, gitlab.CollectRevisionMarks([]string{withFail.Status(nil)}))

	withStop := clean()
	withStop.Journal.Stopped = []*domain.Stop{{Meta: domain.Meta{Stage: "logic"}, Reason: "stopped"}}
	assert.Empty(t, gitlab.CollectRevisionMarks([]string{withStop.Status(nil)}))

	withUnpub := clean()
	unpub := []*domain.Finding{{ID: 1, FindingEvent: domain.FindingEvent{File: "a.php", Line: 1, LineEnd: 1}}}
	assert.Empty(t, gitlab.CollectRevisionMarks([]string{withUnpub.Status(unpub)}))
}

func TestParallelShortfallAndRevisionMark(t *testing.T) {
	t.Parallel()
	const head = "fedcba9876543210fedcba9876543210fedcba98"

	// Done[logic] == true (require: any, одна ветка отработала) → notice, Failed == 0, метка ставится.
	rAny := &report.Review{
		Journal: &domain.State{
			Assessment: &domain.Assessment{Nature: "behavioral", Risk: "low", Level: 1},
			Failures:   []*domain.StageFailed{{Meta: domain.Meta{Stage: "logic·codex-pool"}, Key: "logic", Reason: "other"}},
		},
		Done:    map[string]bool{"logic": true},
		MarkSha: head,
	}
	sfAny := rAny.Shortfall(nil)
	assert.Len(t, sfAny.Notices, 1)
	assert.Empty(t, sfAny.Gaps)
	assert.Equal(t, 0, sfAny.Failed)
	assert.Equal(t, []string{head}, gitlab.CollectRevisionMarks([]string{rAny.Status(nil)}))

	// Done[logic] == false (require: all, одна ветка сорвалась) → gap, Failed == 1, метки нет.
	rAll := &report.Review{
		Journal: &domain.State{
			Assessment: &domain.Assessment{Nature: "behavioral", Risk: "low", Level: 1},
			Failures:   []*domain.StageFailed{{Meta: domain.Meta{Stage: "logic·codex-pool"}, Key: "logic", Reason: "other"}},
		},
		Done:    map[string]bool{},
		MarkSha: head,
	}
	sfAll := rAll.Shortfall(nil)
	assert.Empty(t, sfAll.Notices)
	assert.Len(t, sfAll.Gaps, 1)
	assert.Equal(t, 1, sfAll.Failed)
	assert.Empty(t, gitlab.CollectRevisionMarks([]string{rAll.Status(nil)}))
}

func TestFindingsDeduplicateExactRepeats(t *testing.T) {
	t.Parallel()
	r := &report.Review{
		Journal: &domain.State{
			Findings: []*domain.Finding{
				{ID: 1, FindingEvent: domain.FindingEvent{Meta: domain.Meta{Stage: "logic"}, File: "a.php", Line: 10, LineEnd: 10, Severity: "major", Text: "same text"}, Verdicted: true},
				{ID: 2, FindingEvent: domain.FindingEvent{Meta: domain.Meta{Stage: "quality"}, File: "a.php", Line: 10, LineEnd: 10, Severity: "major", Text: "same text"}, Verdicted: true},
				{ID: 3, FindingEvent: domain.FindingEvent{Meta: domain.Meta{Stage: "quality"}, File: "a.php", Line: 10, LineEnd: 10, Severity: "minor", Text: "different text"}, Verdicted: true},
			},
		},
	}

	got := r.Findings()
	require.Len(t, got, 2)
	assert.Equal(t, 1, got[0].ID)
	assert.Equal(t, 3, got[1].ID)
	assert.Len(t, r.Repeats(), 1)
}

func TestCollectDropped(t *testing.T) {
	t.Parallel()
	findings := []*domain.Finding{
		{ID: 1, FindingEvent: domain.FindingEvent{File: "a.php", Line: 1, Text: "kept"}, Verdicted: true},
		{ID: 2, FindingEvent: domain.FindingEvent{File: "a.php", Line: 1, Text: "dup"}, DuplicateOf: 1, DuplicateReason: "same"},
		{ID: 3, FindingEvent: domain.FindingEvent{File: "b.php", Line: 2, Text: "false positive"}, Verdicted: true, Refuted: true, RefuteReason: "guarded"},
	}

	lines := report.CollectDropped(findings)
	// Заголовок + строка на дубликат, заголовок + строка на опровергнутую.
	assert.Len(t, lines, 4)
}

func TestReportDeliveryDeliver(t *testing.T) {
	t.Setenv("GITLAB_TOKEN", testToken)
	dir := t.TempDir()
	runArt, err := artifacts.Open(dir, time.Unix(1700000000, 0))
	require.NoError(t, err)

	m := sampleMaterials(t, "diff --git a/src/Fresh.php b/src/Fresh.php\n--- /dev/null\n+++ b/src/Fresh.php\n@@ -0,0 +1,2 @@\n+<?php\n+return 1;\n")
	claudeUSD := 0.12
	r := &report.Review{
		Journal: &domain.State{
			Assessment: &domain.Assessment{Nature: "behavioral", Risk: "medium", Level: 2, Reason: "new file"},
			Findings: []*domain.Finding{
				{
					ID: 1,
					FindingEvent: domain.FindingEvent{
						Meta:           domain.Meta{Stage: "logic", Driver: "claude"},
						File:           "src/Fresh.php",
						Line:           1,
						LineEnd:        1,
						Severity:       "major",
						SeverityReason: "real bug",
						Text:           "Первая строка.\nВторая строка: токен " + testToken,
					},
					Verdicted: true,
				},
			},
			Summaries: []*domain.Summary{{Meta: domain.Meta{Stage: "logic"}, Text: "Всё проверено."}},
			Resolved:  []*domain.Resolve{{ID: "old-thread", Place: "src/Order.php:4", Reason: "исправлено"}},
		},
		Materials: m,
		Stages: []*cost.Stage{
			{
				Name: "logic", Driver: "claude", OK: true,
				Outcome: &agent.Outcome{
					Model: "claude-sonnet-5-5", Effort: "high", Cost: &claudeUSD, Resume: "claude -p --resume s1",
					Limits: &agent.Limits{
						Status:  ptr("allowed"),
						Windows: map[string]agent.Window{"five_hour": {UsedPercent: 15}},
					},
				},
			},
			{
				Name: "quality", Driver: "codex", OK: true,
				Outcome: &agent.Outcome{
					Model: "gpt-6.2-sol", Effort: "high", Cost: nil,
					Limits: &agent.Limits{
						Status:  ptr("allowed"),
						Windows: map[string]agent.Window{"seven_day": {UsedPercent: 40}},
					},
				},
			},
		},
		Done:    map[string]bool{"logic": true, "quality": true},
		MarkSha: "2222222222222222222222222222222222222222",
		Scale:   5,
	}

	var stdout bytes.Buffer
	d := &report.ReportDelivery{
		Request:   fakeRequest{kind: "revisions", head: r.MarkSha, label: "test"},
		Artifacts: runArt,
		Stdout:    &stdout,
	}

	unpub, fails := d.Deliver(r)
	assert.Empty(t, unpub)
	assert.Empty(t, fails)

	out := stdout.String()
	assert.Equal(t, resultKeys, yamlTopKeys(t, out))

	resultBytes, err := os.ReadFile(filepath.Join(runArt.Path, report.ResultFile))
	require.NoError(t, err)
	assert.Equal(t, out, string(resultBytes))

	reportBytes, err := os.ReadFile(filepath.Join(runArt.Path, report.ReportFile))
	require.NoError(t, err)
	assert.NotContains(t, string(reportBytes), testToken)
	assert.NotContains(t, out, testToken)
	assert.Contains(t, out, "***REDACTED***")
	assert.Contains(t, out, "text: |-\n")

	var parsed struct {
		Version         int                      `yaml:"version"`
		OK              bool                     `yaml:"ok"`
		Input           string                   `yaml:"input"`
		Findings        []map[string]any         `yaml:"findings"`
		ResolvedThreads []map[string]any         `yaml:"resolvedThreads"`
		Limits          map[string]*agent.Limits `yaml:"limits"`
		Stages          []struct {
			Name   string   `yaml:"name"`
			OK     bool     `yaml:"ok"`
			USD    *float64 `yaml:"usd"`
			Resume *string  `yaml:"resume"`
		} `yaml:"stages"`
	}
	require.NoError(t, yaml.Unmarshal([]byte(out), &parsed))
	assert.Equal(t, report.Version, parsed.Version)
	assert.True(t, parsed.OK)
	assert.Equal(t, "revisions", parsed.Input)
	require.Len(t, parsed.Findings, 1)
	assert.Equal(t, "src/Fresh.php", parsed.Findings[0]["file"])
	assert.Equal(t, "claude", parsed.Findings[0]["driver"])
	require.Len(t, parsed.ResolvedThreads, 1)
	assert.Equal(t, "old-thread", parsed.ResolvedThreads[0]["id"])
	assert.Equal(t, "src/Order.php:4", parsed.ResolvedThreads[0]["place"])
	assert.Contains(t, parsed.Limits, "claude")
	assert.Contains(t, parsed.Limits, "codex")
	require.Len(t, parsed.Stages, 2)
	require.NotNil(t, parsed.Stages[0].Resume)
	assert.Equal(t, "claude -p --resume s1", *parsed.Stages[0].Resume)
	assert.Nil(t, parsed.Stages[1].USD)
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

func TestGitlabDeliveryPublish(t *testing.T) {
	t.Setenv("GITLAB_TOKEN", testToken)
	const (
		project = "group/demo"
		iid     = "7"
		baseSHA = "1111111111111111111111111111111111111111"
		headSHA = "2222222222222222222222222222222222222222"
	)
	srv := startFakeGitlab(t, project, iid, baseSHA, headSHA)
	mr, err := gitlab.NewMergeRequest(context.Background(), gitlab.Ref{URL: srv.URL, ProjectPath: project, IID: iid}, testToken)
	require.NoError(t, err)

	m := sampleMaterials(t, "diff --git a/src/Fresh.php b/src/Fresh.php\n--- /dev/null\n+++ b/src/Fresh.php\n@@ -0,0 +1,2 @@\n+<?php\n+return 1;\n")
	r := &report.Review{
		Journal: &domain.State{
			Assessment: &domain.Assessment{Nature: "behavioral", Risk: "medium", Level: 2, Reason: "new"},
			Findings: []*domain.Finding{{
				ID: 1,
				FindingEvent: domain.FindingEvent{
					Meta:     domain.Meta{Stage: "logic", Driver: "claude"},
					File:     "src/Fresh.php",
					Line:     1,
					LineEnd:  1,
					Severity: "major",
					Text:     "утечка " + testToken,
				},
				Verdicted: true,
			}},
			Summaries: []*domain.Summary{{Meta: domain.Meta{Stage: "logic"}, Text: "Сводка logic."}},
			Resolved:  []*domain.Resolve{{ID: "old-thread", Place: "src/Order.php:4", Reason: "починено"}},
		},
		Materials: m,
		Done:      map[string]bool{"logic": true},
		MarkSha:   headSHA,
		Scale:     5,
	}

	d := &report.GitlabDelivery{MR: mr, RunPath: t.TempDir()}
	unpub, fails := d.Deliver(r)
	assert.Empty(t, unpub)
	assert.Empty(t, fails)

	writes := srv.writes()
	var notes []string
	var resolveReq, threadReq *recordedReq
	for i := range writes {
		w := &writes[i]
		rawBody, _ := json.Marshal(w.Body)
		assert.NotContains(t, string(rawBody), testToken, "raw token must never leak to GitLab")
		switch {
		case strings.HasSuffix(w.Path, "/notes"):
			notes = append(notes, w.Body["body"].(string))
		case w.Method == http.MethodPut:
			resolveReq = w
		case w.Method == http.MethodPost && strings.HasSuffix(w.Path, "/discussions"):
			threadReq = w
		}
	}

	require.Len(t, notes, 3)
	assert.True(t, strings.HasPrefix(notes[0], report.AssessmentMarker))
	statusBody := notes[len(notes)-1]
	assert.True(t, strings.HasPrefix(statusBody, gitlab.StatusMarker))
	assert.Equal(t, []string{headSHA}, gitlab.CollectRevisionMarks([]string{statusBody}))

	require.NotNil(t, resolveReq)
	assert.True(t, strings.HasSuffix(resolveReq.Path, "/discussions/old-thread"))
	assert.Equal(t, true, resolveReq.Body["resolved"])

	require.NotNil(t, threadReq)
	pos := threadReq.Body["position"].(map[string]any)
	assert.Equal(t, "src/Fresh.php", pos["new_path"])
	assert.Equal(t, headSHA, pos["head_sha"])
	assert.Equal(t, "new", pos["line_range"].(map[string]any)["start"].(map[string]any)["type"])
	body := threadReq.Body["body"].(string)
	assert.Equal(t, []string{headSHA}, gitlab.CollectRevisionMarks([]string{body}))
	assert.Contains(t, body, "***REDACTED***")

	// Неопубликованная находка попадает в unpublished, статус уходит без метки ревизии.
	srv.failDiscussion = true
	d2 := &report.GitlabDelivery{MR: mr, RunPath: t.TempDir()}
	unpub, fails = d2.Deliver(r)
	assert.Len(t, unpub, 1)
	assert.NotEmpty(t, fails)
	allWrites := srv.writes()
	lastStatus := allWrites[len(allWrites)-1].Body["body"].(string)
	assert.Empty(t, gitlab.CollectRevisionMarks([]string{lastStatus}))
}

func TestGitlabDeliveryNothingOwn(t *testing.T) {
	t.Parallel()
	const (
		project = "group/demo"
		iid     = "7"
		baseSHA = "1111111111111111111111111111111111111111"
		headSHA = "2222222222222222222222222222222222222222"
	)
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

func TestProfileNamesAndFailoverAttemptInResultAndCost(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	runArt, err := artifacts.Open(dir, time.Unix(1700000010, 0))
	require.NoError(t, err)

	m := sampleMaterials(t, "diff --git a/src/Fresh.php b/src/Fresh.php\n--- /dev/null\n+++ b/src/Fresh.php\n@@ -0,0 +1,2 @@\n+<?php\n+return 1;\n")
	c1, c2 := 0.05, 0.10
	const head = "3333333333333333333333333333333333333333"
	r := &report.Review{
		Journal: &domain.State{
			Assessment: &domain.Assessment{Nature: "behavioral", Risk: "low", Level: 1, Reason: "ok"},
			Summaries:  []*domain.Summary{{Meta: domain.Meta{Stage: "logic", Driver: "codex-1"}, Text: "ok"}},
		},
		Materials: m,
		Stages: []*cost.Stage{
			{
				Name: "logic", Driver: "claude-2", OK: false, Reason: "rate_limit",
				Outcome: &agent.Outcome{
					Model: "claude-sonnet-5-5", Effort: "medium", Cost: &c1,
					Limits: &agent.Limits{Status: ptr("rejected"), Windows: map[string]agent.Window{}},
				},
			},
			{
				Name: "logic-2", Driver: "codex-1", OK: true,
				Outcome: &agent.Outcome{
					Model: "gpt-6.2-sol", Effort: "medium", Cost: &c2,
					Limits: &agent.Limits{Status: ptr("allowed"), Windows: map[string]agent.Window{"five_hour": {UsedPercent: 20}}},
				},
			},
		},
		Done:    map[string]bool{"logic": true},
		MarkSha: head,
		Scale:   5,
	}

	sf := r.Shortfall(nil)
	assert.Equal(t, 0, sf.Failed)
	assert.Empty(t, sf.Gaps)
	assert.Equal(t, []string{head}, gitlab.CollectRevisionMarks([]string{r.Status(nil)}))

	var stdout bytes.Buffer
	d := &report.ReportDelivery{
		Request:   fakeRequest{kind: "revisions", head: head, label: "failover"},
		Artifacts: runArt,
		Stdout:    &stdout,
	}
	d.Deliver(r)

	var parsed struct {
		OK     bool                     `yaml:"ok"`
		Gaps   []string                 `yaml:"gaps"`
		Limits map[string]*agent.Limits `yaml:"limits"`
		Stages []struct {
			Name   string  `yaml:"name"`
			Driver string  `yaml:"driver"`
			OK     bool    `yaml:"ok"`
			Reason *string `yaml:"reason"`
		} `yaml:"stages"`
	}
	require.NoError(t, yaml.Unmarshal(stdout.Bytes(), &parsed))
	assert.True(t, parsed.OK)
	assert.Empty(t, parsed.Gaps)
	assert.Contains(t, parsed.Limits, "claude-2")
	assert.Contains(t, parsed.Limits, "codex-1")
	require.Len(t, parsed.Stages, 2)
	assert.Equal(t, "logic", parsed.Stages[0].Name)
	assert.Equal(t, "claude-2", parsed.Stages[0].Driver)
	assert.False(t, parsed.Stages[0].OK)
	require.NotNil(t, parsed.Stages[0].Reason)
	assert.Equal(t, "rate_limit", *parsed.Stages[0].Reason)
	assert.Equal(t, "logic-2", parsed.Stages[1].Name)
	assert.Equal(t, "codex-1", parsed.Stages[1].Driver)
	assert.True(t, parsed.Stages[1].OK)
	assert.Nil(t, parsed.Stages[1].Reason)

	report.LogCost(runArt.Path, r.Stages, 2000)
	costData, err := os.ReadFile(filepath.Join(runArt.Path, "cost.json"))
	require.NoError(t, err)
	var costDoc struct {
		Stages []struct {
			Name   string `json:"name"`
			Driver string `json:"driver"`
			OK     bool   `json:"ok"`
			Reason string `json:"reason"`
		} `json:"stages"`
	}
	require.NoError(t, json.Unmarshal(costData, &costDoc))
	require.Len(t, costDoc.Stages, 2)
	assert.Equal(t, "claude-2", costDoc.Stages[0].Driver)
	assert.Equal(t, "rate_limit", costDoc.Stages[0].Reason)
	assert.Equal(t, "codex-1", costDoc.Stages[1].Driver)
}
