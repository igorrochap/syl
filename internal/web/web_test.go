package web_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/configedit"
	"github.com/igorrochap/syl/internal/readmodel"
	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/sylhome"
	"github.com/igorrochap/syl/internal/testutil"
	"github.com/igorrochap/syl/internal/usage"
	"github.com/igorrochap/syl/internal/web"
)

const (
	testAlivePID = 12345
	testDeadPID  = 999999
)

func testProcessAlive(pid int) bool {
	return pid == testAlivePID
}

func TestHandlerProtectsConfigSaveWithTokenAndOrigin(t *testing.T) {
	sylHome := t.TempDir()
	project := t.TempDir()
	if _, err := config.Init(project); err != nil {
		t.Fatal(err)
	}
	writeWebRegistry(t, sylHome, sylhome.RegisteredProject{Path: project})
	server, err := newServer(t, sylHome)
	if err != nil {
		t.Fatal(err)
	}
	page := serveProject(t, server.Handler(), project, "/projects/config")
	if !strings.Contains(page, `name="roles.plan.sandbox"`) ||
		!strings.Contains(page, `name="roles.implement.sandbox"`) ||
		!strings.Contains(page, `name="roles.review.sandbox"`) {
		t.Fatalf("config page is missing a Role sandbox field: %q", page)
	}
	token := tokenFromPage(t, page)
	form := configForm(t, project, token)
	form.Del("token")
	if response := postMutation(t, server.Handler(), configSaveRoute(project), form, ""); response.Code != http.StatusForbidden {
		t.Fatalf("missing token status = %d, want forbidden", response.Code)
	}
	form.Set("token", token)
	if response := postMutation(t, server.Handler(), configSaveRoute(project), form, "http://evil.example:7777"); response.Code != http.StatusForbidden {
		t.Fatalf("foreign origin status = %d, want forbidden", response.Code)
	}
}

func TestConfigEditorShowsAndSavesPublishLanguage(t *testing.T) {
	sylHome := t.TempDir()
	project := t.TempDir()
	if _, err := config.Init(project); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(project)
	if err != nil {
		t.Fatal(err)
	}
	loaded.Publish.Language = "pt_br"
	if _, err := config.Write(project, loaded, config.OverwriteExisting); err != nil {
		t.Fatal(err)
	}
	writeWebRegistry(t, sylHome, sylhome.RegisteredProject{Path: project})
	server, err := newServer(t, sylHome)
	if err != nil {
		t.Fatal(err)
	}

	page := serveProject(t, server.Handler(), project, "/projects/config")
	if !strings.Contains(page, `name="publish.language" value="pt_br"`) {
		t.Fatalf("config page is missing the publish language value: %q", page)
	}
	form := configForm(t, project, tokenFromPage(t, page))
	response := postMutation(t, server.Handler(), configSaveRoute(project), form, "http://localhost:7777")
	if response.Code != http.StatusSeeOther {
		t.Fatalf("config save status = %d, want redirect; body = %q", response.Code, response.Body.String())
	}
	after, err := config.Load(project)
	if err != nil {
		t.Fatal(err)
	}
	if after.Publish.Language != "pt_br" {
		t.Fatalf("saved publish language = %q, want pt_br", after.Publish.Language)
	}
}

func TestConfigSaveKeepsSandboxWhenOlderFormOmitsIt(t *testing.T) {
	sylHome := t.TempDir()
	project := t.TempDir()
	if _, err := config.Init(project); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(project)
	if err != nil {
		t.Fatal(err)
	}
	loaded.Roles.Review.SandboxMode = config.SandboxModeWorkspaceWrite
	if _, err := config.Write(project, loaded, config.OverwriteExisting); err != nil {
		t.Fatal(err)
	}
	writeWebRegistry(t, sylHome, sylhome.RegisteredProject{Path: project})
	server, err := newServer(t, sylHome)
	if err != nil {
		t.Fatal(err)
	}

	page := serveProject(t, server.Handler(), project, "/projects/config")
	form := configForm(t, project, tokenFromPage(t, page))
	form.Del("roles.plan.sandbox")
	form.Del("roles.implement.sandbox")
	form.Del("roles.review.sandbox")
	response := postMutation(t, server.Handler(), configSaveRoute(project), form, "http://localhost:7777")
	if response.Code != http.StatusSeeOther {
		t.Fatalf("config save status = %d, want redirect", response.Code)
	}

	after, err := config.Load(project)
	if err != nil {
		t.Fatal(err)
	}
	if after.Roles.Review.SandboxMode != config.SandboxModeWorkspaceWrite {
		t.Fatalf("saved review sandbox = %q, want workspace-write", after.Roles.Review.SandboxMode)
	}
}

func TestConfigSandboxControlsFollowHarnessAndSaveValues(t *testing.T) {
	sylHome := t.TempDir()
	project := t.TempDir()
	if _, err := config.Init(project); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(project)
	if err != nil {
		t.Fatal(err)
	}
	loaded.Roles.Plan.Harness = config.HarnessCodex
	loaded.Roles.Plan.SandboxMode = config.SandboxModeFullAccess
	loaded.Roles.Implement.Harness = config.HarnessClaude
	loaded.Roles.Implement.Model = "claude-sonnet-5"
	loaded.Roles.Implement.SandboxMode = config.SandboxModeReadOnly
	loaded.Roles.Review.Harness = config.HarnessCodex
	loaded.Roles.Review.SandboxMode = config.SandboxModeWorkspaceWrite
	if _, err := config.Write(project, loaded, config.OverwriteExisting); err != nil {
		t.Fatal(err)
	}
	writeWebRegistry(t, sylHome, sylhome.RegisteredProject{Path: project})
	server, err := newServer(t, sylHome)
	if err != nil {
		t.Fatal(err)
	}

	page := serveProject(t, server.Handler(), project, "/projects/config")
	for _, role := range []struct {
		name, mode string
	}{
		{name: "plan", mode: "full-access"},
		{name: "implement", mode: "read-only"},
		{name: "review", mode: "workspace-write"},
	} {
		control := sandboxControlMarkup(t, page, role.name)
		if !strings.Contains(control, `name="roles.`+role.name+`.sandbox" value="`+role.mode+`"`) {
			t.Errorf("%s sandbox hidden input does not preserve %q: %q", role.name, role.mode, control)
		}
		if !strings.Contains(control, `value="`+role.mode+`" selected`) {
			t.Errorf("%s sandbox control does not select %q: %q", role.name, role.mode, control)
		}
		if !strings.Contains(page, `data-sandbox-harness="`+role.name+`"`) {
			t.Errorf("%s Harness select is not wired to its sandbox control", role.name)
		}
	}
	implementControl := sandboxControlMarkup(t, page, "implement")
	if !strings.Contains(implementControl, `data-sandbox-select disabled`) ||
		!strings.Contains(implementControl, `(Claude ignores this)`) {
		t.Fatalf("Claude sandbox control is not disabled with its explanation: %q", implementControl)
	}
	planControl := sandboxControlMarkup(t, page, "plan")
	if strings.Contains(planControl, `data-sandbox-select disabled`) ||
		!strings.Contains(planControl, `data-sandbox-ignored hidden`) {
		t.Fatalf("Codex sandbox control should be enabled without an ignored label: %q", planControl)
	}

	token := tokenFromPage(t, page)
	form := configForm(t, project, token)
	form.Set("roles.plan.sandbox", "workspace-write")
	response := postMutation(t, server.Handler(), configSaveRoute(project), form, "http://localhost:7777")
	if response.Code != http.StatusSeeOther {
		t.Fatalf("config save status = %d, want redirect; body = %q", response.Code, response.Body.String())
	}
	after, err := config.Load(project)
	if err != nil {
		t.Fatal(err)
	}
	if after.Roles.Plan.SandboxMode != config.SandboxModeWorkspaceWrite {
		t.Fatalf("saved plan sandbox = %q, want workspace-write", after.Roles.Plan.SandboxMode)
	}
	if after.Roles.Implement.SandboxMode != config.SandboxModeReadOnly {
		t.Fatalf("saved Claude sandbox = %q, want stored read-only", after.Roles.Implement.SandboxMode)
	}

	page = serveProject(t, server.Handler(), project, "/projects/config")
	form = configForm(t, project, tokenFromPage(t, page))
	form.Set("roles.review.sandbox", "none")
	invalid := rawMutation(t, server.Handler(), http.MethodPost, configSaveRoute(project), form.Encode(), tokenFromPage(t, page), true)
	if invalid.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid sandbox save status = %d, want unprocessable entity", invalid.Code)
	}
	reviewControl := sandboxControlMarkup(t, invalid.Body.String(), "review")
	if !strings.Contains(reviewControl, `data-config-error-for="roles.review.sandbox"`) ||
		!strings.Contains(reviewControl, `invalid value`) || !strings.Contains(reviewControl, `none`) {
		t.Fatalf("review sandbox error is not shown next to the control: %q", reviewControl)
	}
}

func sandboxControlMarkup(t *testing.T, page, role string) string {
	t.Helper()
	start := strings.Index(page, `<div class="config-sandbox-control" data-sandbox-role="`+role+`">`)
	if start < 0 {
		t.Fatalf("config page is missing the %s sandbox control", role)
	}
	end := strings.Index(page[start:], `</div>`)
	if end < 0 {
		t.Fatalf("%s sandbox control has no closing div", role)
	}
	return page[start : start+end+len(`</div>`)]
}

func TestHandlerConfigRoutesCoverContentFeedbackAndBadRequests(t *testing.T) {
	sylHome := t.TempDir()
	project := t.TempDir()
	missingProject := filepath.Join(t.TempDir(), "missing-project")
	if _, err := config.Init(project); err != nil {
		t.Fatal(err)
	}
	writeWebRegistry(t, sylHome,
		sylhome.RegisteredProject{Path: project},
		sylhome.RegisteredProject{Path: missingProject},
	)
	server, err := newServer(t, sylHome)
	if err != nil {
		t.Fatal(err)
	}
	handler := server.Handler()

	missingPath := httptest.NewRecorder()
	handler.ServeHTTP(missingPath, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7777/projects/config", nil))
	if missingPath.Code != http.StatusBadRequest {
		t.Fatalf("config page without path status = %d, want bad request", missingPath.Code)
	}

	unknownProject := httptest.NewRecorder()
	handler.ServeHTTP(unknownProject, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7777/projects/config?path="+url.QueryEscape(filepath.Join(t.TempDir(), "unknown")), nil))
	if unknownProject.Code != http.StatusNotFound {
		t.Fatalf("unknown config project status = %d, want not found", unknownProject.Code)
	}
	missingDirectory := serveProjectResponse(t, handler, missingProject, "/projects/config")
	if missingDirectory.Code != http.StatusNotFound {
		t.Fatalf("missing config Project status = %d, want not found", missingDirectory.Code)
	}

	content := serveProjectResponse(t, handler, project, "/projects/config/content")
	if content.Code != http.StatusOK {
		t.Fatalf("config fragment status = %d, want OK", content.Code)
	}

	page := serveProject(t, handler, project, "/projects/config")
	if !strings.Contains(page, `name="loop.nit_budget"`) {
		t.Fatal("missing Nit budget field")
	}
	if !regexp.MustCompile(`<option value="off"\s+selected>`).MatchString(page) ||
		regexp.MustCompile(`<option value="iteration-boundary"\s+selected>`).MatchString(page) {
		t.Fatal("missing Rollover field showing the current value off")
	}
	token := tokenFromPage(t, page)
	form := configForm(t, project, token)
	form.Set("loop.nit_budget", "2")
	form.Set("loop.max_iterations", "6")
	form.Set("loop.rollover", "iteration-boundary")
	redirect := postMutation(t, handler, configSaveRoute(project), form, "http://localhost:7777")
	if redirect.Code != http.StatusSeeOther || redirect.Header().Get("Location") != "/projects/config?path="+url.QueryEscape(project) {
		t.Fatalf("non-HTMX save = %d/%q, want redirect to Config tab", redirect.Code, redirect.Header().Get("Location"))
	}

	loaded, err := config.Load(project)
	if err != nil || loaded.Loop.NitBudget != 2 {
		t.Fatalf("saved Nit budget: %#v, %v", loaded.Loop, err)
	}
	if loaded.Loop.Rollover != config.RolloverIterationBoundary {
		t.Fatalf("saved Rollover = %q, want iteration-boundary", loaded.Loop.Rollover)
	}
	page = serveProject(t, handler, project, "/projects/config")
	token = tokenFromPage(t, page)
	form = configForm(t, project, token)
	validHX := rawMutation(t, handler, http.MethodPost, configSaveRoute(project), form.Encode(), token, true)
	if validHX.Code != http.StatusOK {
		t.Fatalf("HTMX config save status = %d, want OK", validHX.Code)
	}

	form = configForm(t, project, token)
	form.Set("loop.max_iterations", "0")
	invalidHX := rawMutation(t, handler, http.MethodPost, configSaveRoute(project), form.Encode(), token, true)
	if invalidHX.Code != http.StatusUnprocessableEntity {
		t.Fatalf("HTMX validation status = %d, want unprocessable entity", invalidHX.Code)
	}

	form = configForm(t, project, token)
	form.Set("loop.rollover", "sometimes")
	invalidRollover := rawMutation(t, handler, http.MethodPost, configSaveRoute(project), form.Encode(), token, true)
	if invalidRollover.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid Rollover save status = %d, want unprocessable entity", invalidRollover.Code)
	}
	rolloverError := regexp.MustCompile(`<span class="config-error" id="rollover-error" data-config-error-for="loop.rollover">([^<]*)</span>`).FindStringSubmatch(invalidRollover.Body.String())
	if rolloverError == nil || !strings.Contains(rolloverError[1], "loop.rollover") ||
		!strings.Contains(rolloverError[1], "off") || !strings.Contains(rolloverError[1], "iteration-boundary") {
		t.Fatalf("invalid Rollover error is not shown next to the control: %q", rolloverError)
	}
	if !strings.Contains(invalidRollover.Body.String(), `aria-describedby="rollover-error"`) {
		t.Fatal("Rollover select is not marked invalid")
	}

	form = configForm(t, project, token)
	current, err := os.ReadFile(config.Path(project))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.Path(project), append(current, []byte("\n# changed during request\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	conflictHX := rawMutation(t, handler, http.MethodPost, configSaveRoute(project), form.Encode(), token, true)
	if conflictHX.Code != http.StatusConflict {
		t.Fatalf("HTMX conflict status = %d, want conflict", conflictHX.Code)
	}

	missingSavePath := rawMutation(t, handler, http.MethodPost, "/projects/config/save", "", token, false)
	if missingSavePath.Code != http.StatusBadRequest {
		t.Fatalf("config save without path status = %d, want bad request", missingSavePath.Code)
	}
	malformedForm := rawMutation(t, handler, http.MethodPost, configSaveRoute(project), "%zz", token, false)
	if malformedForm.Code != http.StatusBadRequest {
		t.Fatalf("malformed config form status = %d, want bad request", malformedForm.Code)
	}
	unknownSave := rawMutation(t, handler, http.MethodPost, configSaveRoute(filepath.Join(t.TempDir(), "unknown")), "", token, false)
	if unknownSave.Code != http.StatusNotFound {
		t.Fatalf("unknown config save status = %d, want not found", unknownSave.Code)
	}
}

func TestHandlerServesConfigRouteStatusesForInvalidAndFixedConfig(t *testing.T) {
	sylHome := t.TempDir()
	project := filepath.Join(t.TempDir(), "invalid")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Init(project); err != nil {
		t.Fatal(err)
	}
	valid, err := os.ReadFile(config.Path(project))
	if err != nil {
		t.Fatal(err)
	}
	invalid := []byte(strings.Replace(string(valid), `effort = "xhigh"`, `effort = "<script>"`, 1))
	if err := os.WriteFile(config.Path(project), invalid, 0o644); err != nil {
		t.Fatal(err)
	}
	writeWebRegistry(t, sylHome, sylhome.RegisteredProject{Path: project})
	server, err := newServer(t, sylHome)
	if err != nil {
		t.Fatal(err)
	}

	for _, route := range []string{"/projects/config", "/projects/config/content"} {
		response := serveProjectResponse(t, server.Handler(), project, route)
		if response.Code != http.StatusOK {
			t.Fatalf("invalid config route %s status = %d, want OK", route, response.Code)
		}
	}

	if err := os.WriteFile(config.Path(project), valid, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{"/projects/config", "/projects/config/content"} {
		response := serveProjectResponse(t, server.Handler(), project, route)
		if response.Code != http.StatusOK {
			t.Fatalf("fixed config route %s status = %d, want OK", route, response.Code)
		}
	}
}

func TestHandlerDoesNotPollEndedRunAndServesRawArtifacts(t *testing.T) {
	project := t.TempDir()
	runDir := filepath.Join(project, ".syl", "runs", "20260920T195033.518469000Z-173")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ended := time.Date(2026, time.September, 20, 20, 31, 0, 0, time.UTC)
	if err := runrecord.Write(runrecord.Path(runDir), runrecord.State{
		Status: runrecord.Approved, Iteration: 1, MaxIterations: 3,
		StartedAt: time.Date(2026, time.September, 20, 19, 50, 0, 0, time.UTC), EndedAt: &ended,
		Kind: runrecord.Implement, TicketRef: "#173",
	}); err != nil {
		t.Fatal(err)
	}
	writeWebArtifact(t, runDir, "metadata.txt", "Branch: feat/implementer-context-rollover\nBranch point: 30de5905ca30\nWork root: /worktree\nImplementer harness: codex\nReviewer harness: claude\n")
	writeWebArtifact(t, runDir, "sessions.txt", "iteration 1 implement: implement-session\niteration 1 review: review-session\n")
	writeWebArtifact(t, runDir, "summary.txt", "Iterations: 1\nFinal verdict: approve\nSummary: Ready for review\nDiff stat:\n file.go | 2 ++\n")
	writeWebArtifact(t, runDir, "iteration-01-implement.feed", "feed is plain text")
	writeWebArtifact(t, runDir, "iteration-01-verdict.txt", "VERDICT: approve\nSUMMARY: Ready for review\nFINDINGS:\n- [nit] file.go:1 — Consider a helper\n- [blocking] file.go:2 — Fix this\n")
	if err := usage.WriteArtifact(filepath.Join(runDir, "usage.json"), usage.Artifact{Entries: []usage.Entry{
		{Iteration: 1, Role: "implement", Harness: "codex", Model: "gpt-5.6", Tracked: true, Metrics: &usage.Metrics{InputTokens: 2000, OutputTokens: 80, TotalTokens: 2080}},
		{Iteration: 1, Role: "review", Harness: "claude", Model: "claude-sonnet", Tracked: true, Metrics: &usage.Metrics{InputTokens: 100, OutputTokens: 30, TotalTokens: 130}},
	}}); err != nil {
		t.Fatal(err)
	}

	server, err := newServer(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	body := serveRun(t, server.Handler(), runDir, "/runs")
	if strings.Contains(body, "hx-trigger=\"every 3s") {
		t.Fatal("ended Run page contains a polling trigger")
	}

	request := httptest.NewRequest(http.MethodGet, "/runs/artifact?path="+url.QueryEscape(runDir)+"&artifact=iteration-01-implement.feed", nil)
	request.Host = "127.0.0.1:7777"
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || recorder.Header().Get("Content-Type") != "text/plain; charset=utf-8" || recorder.Body.String() != "feed is plain text" {
		t.Fatalf("artifact response = %d/%q/%q", recorder.Code, recorder.Header().Get("Content-Type"), recorder.Body.String())
	}
}

func TestRunPageShowsPublicationOutcomes(t *testing.T) {
	project := t.TempDir()
	started := time.Date(2026, time.November, 10, 20, 0, 0, 0, time.UTC)
	ended := started.Add(time.Minute)
	tests := []struct {
		name    string
		summary string
		want    []string
	}{
		{
			name:    "not requested",
			summary: "Iterations: 1\nFinal verdict: approve\nSummary: Ready\nPublication: not requested\nDiff stat:\n",
			want:    []string{"Outcome: not requested"},
		},
		{
			name:    "skipped",
			summary: "Iterations: 1\nFinal verdict: approve\nSummary: Ready\nPublication: skipped\nDiff stat:\n",
			want:    []string{"Outcome: skipped"},
		},
		{
			name:    "published",
			summary: "Iterations: 1\nFinal verdict: approve\nSummary: Ready\nPublication: published\nPull request: https://github.com/example/project/pull/23\nDiff stat:\n",
			want:    []string{"Outcome: published", "https://github.com/example/project/pull/23"},
		},
		{
			name:    "failed",
			summary: "Iterations: 1\nFinal verdict: approve\nSummary: Ready\nPublication: failed\nPublication step: push\nPublication error:\n  remote denied\nDiff stat:\n",
			want:    []string{"Outcome: failed", "Failed at: push", "Error: remote denied"},
		},
	}
	for index, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runDir := filepath.Join(project, ".syl", "runs", fmt.Sprintf("20261110T200000.%09dZ-%d", index, 240+index))
			if err := os.MkdirAll(runDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := runrecord.Write(runrecord.Path(runDir), runrecord.State{
				Status: runrecord.Approved, Iteration: 1, MaxIterations: 1, StartedAt: started, EndedAt: &ended,
				Kind: runrecord.Implement, TicketRef: "#240",
			}); err != nil {
				t.Fatal(err)
			}
			writeWebArtifact(t, runDir, "metadata.txt", "Branch: feat/pr-on-approve-failure-report\nPublish on approve: true\n")
			writeWebArtifact(t, runDir, "summary.txt", test.summary)

			server, err := newServer(t, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			body := serveRun(t, server.Handler(), runDir, "/runs")
			for _, want := range test.want {
				if !strings.Contains(body, want) {
					t.Errorf("Run page = %q, want publication text %q", body, want)
				}
			}
		})
	}
}

func TestRunPageShowsPendingQuestionAnswerFormAndAcceptsWebAnswer(t *testing.T) {
	runDir := createQuestionRun(t, runrecord.AwaitingAnswer, "span-000001")
	server, err := newServer(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	page := serveRun(t, server.Handler(), runDir, "/runs")
	for _, required := range []string{
		"Which option should I use?",
		`name="question_id" value="span-000001"`,
		`name="answer"`,
		`hx-post="/runs/answer?path=`,
		`id="answer-panel" hx-get="/runs/answer/content?path=`,
		`id="run-answer-span-000001" name="answer"`,
		`hx-preserve`,
		`hx-target="#answer-feedback-span-000001"`,
		`event.detail.shouldSwap=true;event.detail.isError=false;`,
		`window.sylAnswerConflictListener=true`,
	} {
		if !strings.Contains(page, required) {
			t.Errorf("pending Run page is missing %q", required)
		}
	}
	answerPanelPosition := strings.Index(page, `id="answer-panel"`)
	runContentPosition := strings.Index(page, `id="run-content"`)
	if answerPanelPosition < 0 || runContentPosition < 0 || answerPanelPosition > runContentPosition {
		t.Fatal("answer panel is nested in the auto-refreshing Run content")
	}
	panel := serveRun(t, server.Handler(), runDir, "/runs/answer/content")
	if !strings.Contains(panel, `id="run-answer-span-000001" name="answer"`) ||
		!strings.Contains(panel, `id="answer-feedback-span-000001"`) {
		t.Fatalf("answer panel refresh = %q, want same question input and feedback targets", panel)
	}

	form := url.Values{"question_id": {"span-000001"}, "answer": {"Use option A."}}
	response := rawMutation(
		t, server.Handler(), http.MethodPost,
		"/runs/answer?path="+url.QueryEscape(runDir), form.Encode(), tokenFromPage(t, page), true,
	)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "Answer submitted") {
		t.Fatalf("web answer response = %d/%q, want submitted confirmation", response.Code, response.Body.String())
	}
	answer, found, err := runrecord.ReadQuestionAnswer(runDir, "span-000001")
	if err != nil || !found || answer.Answer != "Use option A." || answer.Source != runrecord.QuestionAnswerWeb {
		t.Fatalf("mailbox answer = %#v, found=%v, error=%v", answer, found, err)
	}
}

func TestRunPageInstallsAnswerConflictListenerBeforeQuestionAppears(t *testing.T) {
	runDir := createQuestionRun(t, runrecord.Implementing, "")
	server, err := newServer(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	page := serveRun(t, server.Handler(), runDir, "/runs")
	if !strings.Contains(page, `window.sylAnswerConflictListener=true`) ||
		!strings.Contains(page, `target.hasAttribute('data-answer-feedback')`) {
		t.Fatalf("non-pending Run page is missing the global answer conflict listener: %q", page)
	}
}

func TestAnswerRejectsMalformedAndIncompleteRequests(t *testing.T) {
	runDir := createQuestionRun(t, runrecord.AwaitingAnswer, "span-000006")
	server, err := newServer(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	page := serveRun(t, server.Handler(), runDir, "/runs")
	token := tokenFromPage(t, page)
	route := "/runs/answer?path=" + url.QueryEscape(runDir)

	malformed := rawMutation(t, server.Handler(), http.MethodPost, route, "answer=%", token, true)
	if malformed.Code != http.StatusBadRequest {
		t.Fatalf("malformed answer form status = %d, want bad request", malformed.Code)
	}

	incomplete := rawMutation(t, server.Handler(), http.MethodPost, route, "", token, true)
	if incomplete.Code != http.StatusBadRequest {
		t.Fatalf("incomplete answer form status = %d, want bad request", incomplete.Code)
	}

	invalidQuestion := url.Values{"question_id": {"../outside"}, "answer": {"Answer"}}
	invalid := rawMutation(t, server.Handler(), http.MethodPost, route, invalidQuestion.Encode(), token, true)
	if invalid.Code != http.StatusBadRequest {
		t.Fatalf("invalid question ID status = %d, want bad request", invalid.Code)
	}

	valid := url.Values{"question_id": {"span-000006"}, "answer": {"Use option B."}}
	redirect := rawMutation(t, server.Handler(), http.MethodPost, route, valid.Encode(), token, false)
	if redirect.Code != http.StatusSeeOther || !strings.Contains(redirect.Header().Get("Location"), "answer=sent") {
		t.Fatalf("answer redirect = %d/%q, want sent confirmation redirect", redirect.Code, redirect.Header().Get("Location"))
	}
}

func TestAnswerRejectsTerminalWinnerAndRunsNotAwaitingAnswer(t *testing.T) {
	runDir := createQuestionRun(t, runrecord.AwaitingAnswer, "span-000002")
	server, err := newServer(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	page := serveRun(t, server.Handler(), runDir, "/runs")
	if err := runrecord.SubmitQuestionAnswer(runDir, runrecord.QuestionAnswer{
		QuestionID: "span-000002", Answer: "Terminal answer", Source: runrecord.QuestionAnswerTerminal,
	}); err != nil {
		t.Fatalf("submit terminal answer: %v", err)
	}
	form := url.Values{"question_id": {"span-000002"}, "answer": {"Later web answer"}}
	response := rawMutation(t, server.Handler(), http.MethodPost,
		"/runs/answer?path="+url.QueryEscape(runDir), form.Encode(), tokenFromPage(t, page), true)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "This question is already answered") {
		t.Fatalf("late web answer response = %d/%q, want already answered", response.Code, response.Body.String())
	}

	notAwaitingDir := createQuestionRun(t, runrecord.Implementing, "")
	notAwaitingPage := serveRun(t, server.Handler(), notAwaitingDir, "/runs")
	form.Set("question_id", "span-000003")
	response = rawMutation(t, server.Handler(), http.MethodPost,
		"/runs/answer?path="+url.QueryEscape(notAwaitingDir), form.Encode(), tokenFromPage(t, notAwaitingPage), true)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "This Run is not awaiting an answer") {
		t.Fatalf("non-pending Run answer response = %d/%q, want not-awaiting conflict", response.Code, response.Body.String())
	}
}

func TestAnswerRequiresExistingMutationTokenAndSameOrigin(t *testing.T) {
	runDir := createQuestionRun(t, runrecord.AwaitingAnswer, "span-000004")
	server, err := newServer(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	page := serveRun(t, server.Handler(), runDir, "/runs")
	form := url.Values{"question_id": {"span-000004"}, "answer": {"Use option A."}}
	route := "/runs/answer?path=" + url.QueryEscape(runDir)
	if response := postMutation(t, server.Handler(), route, form, ""); response.Code != http.StatusForbidden {
		t.Fatalf("answer without token status = %d, want forbidden", response.Code)
	}
	form.Set("token", tokenFromPage(t, page))
	if response := postMutation(t, server.Handler(), route, form, "http://evil.example:7777"); response.Code != http.StatusForbidden {
		t.Fatalf("foreign-origin answer status = %d, want forbidden", response.Code)
	}
}

func TestInterruptedRunDoesNotOfferOrAcceptAnAnswer(t *testing.T) {
	runDir := createQuestionRun(t, runrecord.AwaitingAnswer, "span-000005")
	state, err := runrecord.Read(runrecord.Path(runDir))
	if err != nil {
		t.Fatal(err)
	}
	state.PID = testDeadPID
	if err := runrecord.Write(runrecord.Path(runDir), state); err != nil {
		t.Fatal(err)
	}
	server, err := newServer(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	page := serveRun(t, server.Handler(), runDir, "/runs")
	if strings.Contains(page, `name="answer"`) {
		t.Fatal("interrupted Run page offers an answer input")
	}
	form := url.Values{"question_id": {"span-000005"}, "answer": {"Late answer"}}
	response := rawMutation(t, server.Handler(), http.MethodPost,
		"/runs/answer?path="+url.QueryEscape(runDir), form.Encode(), tokenFromPage(t, page), true)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "This Run is not awaiting an answer") {
		t.Fatalf("interrupted Run answer response = %d/%q, want not-awaiting conflict", response.Code, response.Body.String())
	}
}

func createQuestionRun(t *testing.T, activity runrecord.Activity, questionID string) string {
	t.Helper()
	project := t.TempDir()
	runDir := filepath.Join(project, ".syl", "runs", "20261207T130000.000000000Z-306")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	question := ""
	if activity == runrecord.AwaitingAnswer {
		question = "Which option should I use?"
	}
	if err := runrecord.Write(runrecord.Path(runDir), runrecord.State{
		Status: runrecord.Running, Activity: activity, Iteration: 1, MaxIterations: 1,
		Question: question, QuestionID: questionID, PID: testAlivePID, Hostname: testHostname(t),
		StartedAt: time.Now().UTC(), Kind: runrecord.Implement, TicketRef: "#306",
	}); err != nil {
		t.Fatal(err)
	}
	writeWebArtifact(t, runDir, "metadata.txt", "Branch: feat/web-question-answer\n")
	return runDir
}

func TestRunPageShowsActivitySpansInTheirSections(t *testing.T) {
	project := t.TempDir()
	runDir := filepath.Join(project, ".syl", "runs", "20260920T195033.518469000Z-173")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	startedAt := time.Date(2026, time.September, 20, 19, 50, 0, 0, time.UTC)
	endedAt := startedAt.Add(time.Minute)
	if err := runrecord.Write(runrecord.Path(runDir), runrecord.State{
		Status: runrecord.Approved, Iteration: 1, MaxIterations: 1,
		StartedAt: startedAt, EndedAt: &endedAt, Kind: runrecord.Implement, TicketRef: "#173",
	}); err != nil {
		t.Fatal(err)
	}
	writeWebArtifact(t, runDir, "metadata.txt", "Branch: feat/activity-spans\nPublish on approve: true\n")
	writeWebArtifact(t, runDir, "sessions.txt", "iteration 1 implement: implement-session\niteration 1 review: review-session\n")
	writeWebArtifact(t, runDir, "summary.txt", "Iterations: 1\nFinal verdict: approve\nSummary: Ready\nPublication: published\nPull request: https://example.com/pull/173\nDiff stat:\n")
	writeWebArtifact(t, runDir, "iteration-01-verdict.txt", "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n- [blocking] file.go:1 — Fix this\n")
	writeWebArtifact(t, runDir, "activities.jsonl", strings.TrimSpace(`
{"type":"start","span_id":"span-setup","activity":"preparing","iteration":"","label":"preparing worktree","started_at":"2026-09-20T19:50:00Z"}
{"type":"end","span_id":"span-setup","ended_at":"2026-09-20T19:50:02Z","outcome":"completed"}
{"type":"start","span_id":"span-implement","activity":"implementing","iteration":"1","label":"implementing","started_at":"2026-09-20T19:50:03Z"}
{"type":"end","span_id":"span-implement","ended_at":"2026-09-20T19:50:13Z","outcome":"completed"}
{"type":"start","span_id":"span-gates","parent_span_id":"span-implement","activity":"gating","iteration":"1","label":"running Gates","started_at":"2026-09-20T19:50:05Z"}
{"type":"end","span_id":"span-gates","ended_at":"2026-09-20T19:50:07Z","outcome":"green"}
{"type":"start","span_id":"span-review","activity":"reviewing","iteration":"1","label":"reviewing","started_at":"2026-09-20T19:50:14Z"}
{"type":"end","span_id":"span-review","ended_at":"2026-09-20T19:50:19Z","outcome":"completed"}
{"type":"start","span_id":"span-commit","activity":"committing","iteration":"1","label":"committing","started_at":"2026-09-20T19:50:20Z"}
{"type":"end","span_id":"span-commit","ended_at":"2026-09-20T19:50:21Z","outcome":"completed"}
{"type":"start","span_id":"span-push","activity":"pushing","iteration":"1","label":"pushing","started_at":"2026-09-20T19:50:21Z"}
{"type":"end","span_id":"span-push","ended_at":"2026-09-20T19:50:22Z","outcome":"completed"}
{"type":"start","span_id":"span-pr","activity":"publishing","iteration":"1","label":"opening PR","started_at":"2026-09-20T19:50:22Z"}
{"type":"end","span_id":"span-pr","ended_at":"2026-09-20T19:50:24Z","outcome":"completed"}
`)+"\n")

	server, err := newServer(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	body := serveRun(t, server.Handler(), runDir, "/runs")
	setup := strings.Index(body, `<h2 id="setup-heading">Setup</h2>`)
	iterations := strings.Index(body, `<h2 id="iterations-heading">Iterations</h2>`)
	publication := strings.Index(body, `<h2 id="publication-heading">Publication</h2>`)
	if setup < 0 || iterations < 0 || setup > iterations || publication < 0 {
		t.Fatalf("Setup, Publication, and Iterations sections are not in the expected order: %s", body)
	}
	for _, want := range []string{
		"preparing worktree", "running Gates", "opening PR", "1m", "10s", "2s",
		`id="activity-span-span-setup"`, `id="activity-span-span-implement"`,
		`id="activity-span-span-gates"`, `id="activity-span-span-pr"`,
		`<span class="status-pill green" data-span-field="outcome" data-span-status="green">green</span>`,
		`<span class="status-pill completed" data-span-field="outcome" data-span-status="completed">completed</span>`,
		`<div class="activity-span-children"><div class="activity-span-list">`,
		`<div class="verdict-card green">`, "Fix this",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("Run page is missing %q", want)
		}
	}
	role := strings.Index(body, `<div class="role-row"><span class="role-name">implement</span>`)
	parent := strings.Index(body, `id="activity-span-span-implement"`)
	verdictCard := strings.Index(body, `<div class="verdict-card green">`)
	if role < 0 || parent < 0 || verdictCard < 0 || role >= parent || parent >= verdictCard {
		t.Fatalf("iteration span is not between its Role row and Verdict card: %s", body)
	}
}

func TestRunPageShowsInterruptedActivityAndLeavesRunDirectoryUnchanged(t *testing.T) {
	project := t.TempDir()
	runDir := filepath.Join(project, ".syl", "runs", "interrupted-173")
	transcriptPath := filepath.Join(runDir, "spans", "span-open.transcript")
	if err := os.MkdirAll(filepath.Dir(transcriptPath), 0o755); err != nil {
		t.Fatal(err)
	}
	startedAt := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Second)
	if err := runrecord.Write(runrecord.Path(runDir), runrecord.State{
		Status: runrecord.Running, Activity: runrecord.Implementing, Iteration: 1, MaxIterations: 1,
		PID: testDeadPID, Hostname: testHostname(t), StartedAt: startedAt,
		Kind: runrecord.Implement, TicketRef: "#173",
	}); err != nil {
		t.Fatal(err)
	}
	writeWebArtifact(t, runDir, "metadata.txt", "Branch: feat/activity-spans\n")
	writeWebArtifact(t, runDir, "sessions.txt", "iteration 1 implement: implement-session\n")
	writeWebArtifact(t, runDir, "activities.jsonl", `{"type":"start","span_id":"span-open","activity":"implementing","iteration":"1","label":"implementing","transcript_path":"spans/span-open.transcript","started_at":"`+startedAt.Format(time.RFC3339)+`"}`+"\n")
	writeWebArtifact(t, filepath.Dir(transcriptPath), filepath.Base(transcriptPath), "last transcript output\n")
	lastWrite := startedAt.Add(time.Minute)
	if err := os.Chtimes(transcriptPath, lastWrite, lastWrite); err != nil {
		t.Fatal(err)
	}
	before := snapshotFiles(t, runDir)
	server, err := newServer(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	body := serveRun(t, server.Handler(), runDir, "/runs")
	if !strings.Contains(body, `<span class="status-pill red" data-span-field="outcome" data-span-status="red">interrupted</span>`) ||
		!strings.Contains(body, `<span class="activity-span-duration" data-span-field="duration">1m</span>`) ||
		!strings.Contains(body, `Recover with: <code>syl recover #173</code>`) {
		t.Fatalf("interrupted Run page = %s, want interrupted outcome, duration, and recover command", body)
	}
	if after := snapshotFiles(t, runDir); !reflect.DeepEqual(after, before) {
		t.Fatalf("rendering changed the Run directory: before %#v, after %#v", before, after)
	}
}

func TestRunPagesRenderRecoveryChainAndDerivedStatus(t *testing.T) {
	project := t.TempDir()
	predecessorID, recoveryID := "predecessor-345", "recovery-345"
	predecessorDir := filepath.Join(project, ".syl", "runs", predecessorID)
	recoveryDir := filepath.Join(project, ".syl", "runs", recoveryID)
	for _, runDir := range []string{predecessorDir, recoveryDir} {
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := runrecord.Write(runrecord.Path(predecessorDir), runrecord.State{
		Status: runrecord.Running, PID: 12345, Hostname: "old-vm", Kind: runrecord.Implement, TicketRef: "#345",
	}); err != nil {
		t.Fatal(err)
	}
	if err := runrecord.Write(runrecord.Path(recoveryDir), runrecord.State{
		Status: runrecord.Failed, Kind: runrecord.Implement, TicketRef: "#345",
	}); err != nil {
		t.Fatal(err)
	}
	writeWebArtifact(t, predecessorDir, "metadata.txt", "Branch: feat/recovery\n")
	writeWebArtifact(t, recoveryDir, "metadata.txt", "Branch: feat/recovery\nPredecessor: "+predecessorID+"\n")
	writeWebArtifact(t, recoveryDir, "summary.txt", "Iterations: 1\nFinal verdict: none\nSummary: Continued the work\nRecovery of: "+predecessorID+"\n")
	server, err := newServer(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	predecessorPage := serveRun(t, server.Handler(), predecessorDir, "/runs")
	if !strings.Contains(predecessorPage, `<span class="status-pill red">Interrupted</span>`) ||
		!strings.Contains(predecessorPage, "Recovered by "+recoveryID) ||
		strings.Contains(predecessorPage, "Recover with:") {
		t.Fatalf("Predecessor page = %q, want Interrupted and Recovered by Recovery ID", predecessorPage)
	}
	recoveryPage := serveRun(t, server.Handler(), recoveryDir, "/runs")
	if !strings.Contains(recoveryPage, "Recovery of "+predecessorID) || !strings.Contains(recoveryPage, "Continued the work") {
		t.Fatalf("Recovery page = %q, want Recovery of predecessor and its summary", recoveryPage)
	}
}

func TestRunPageShowsOpenActivityAsRunningForLiveRun(t *testing.T) {
	project := t.TempDir()
	runDir := filepath.Join(project, ".syl", "runs", "live-span-173")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	startedAt := time.Now().UTC().Add(-time.Minute)
	if err := runrecord.Write(runrecord.Path(runDir), runrecord.State{
		Status: runrecord.Running, Activity: runrecord.Implementing, Iteration: 1, MaxIterations: 1,
		PID: testAlivePID, Hostname: testHostname(t), StartedAt: startedAt,
		Kind: runrecord.Implement, TicketRef: "#173",
	}); err != nil {
		t.Fatal(err)
	}
	writeWebArtifact(t, runDir, "metadata.txt", "Branch: feat/activity-spans\n")
	writeWebArtifact(t, runDir, "sessions.txt", "iteration 1 implement: implement-session\n")
	writeWebArtifact(t, runDir, "activities.jsonl", `{"type":"start","span_id":"span-live","activity":"implementing","iteration":"1","label":"implementing","started_at":"`+startedAt.Format(time.RFC3339Nano)+`"}`+"\n")
	server, err := newServer(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	body := serveRun(t, server.Handler(), runDir, "/runs")
	if !strings.Contains(body, `hx-trigger="every 3s [document.visibilityState === 'visible']"`) ||
		!strings.Contains(body, `<span class="status-pill running">running</span>`) ||
		!strings.Contains(body, `class="activity-span-row" id="activity-span-span-live" data-span-id="span-live"`) {
		t.Fatalf("live Activity row = %s, want running outcome and live refresh", body)
	}
}

func TestHandlerRejectsInvalidRunRequests(t *testing.T) {
	server, err := newServer(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	missingRun := filepath.Join(t.TempDir(), "missing-run")
	tests := []struct {
		path string
		want int
	}{
		{path: "/runs/unknown", want: http.StatusNotFound},
		{path: "/runs", want: http.StatusBadRequest},
		{path: "/runs?path=" + url.QueryEscape(missingRun), want: http.StatusNotFound},
	}
	for _, test := range tests {
		request := httptest.NewRequest(http.MethodGet, test.path, nil)
		request.Host = "127.0.0.1:7777"
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, request)
		if recorder.Code != test.want {
			t.Fatalf("Run request %q status = %d, want %d", test.path, recorder.Code, test.want)
		}
	}
}

func TestHandlerPollsOnlyRunningRunAndRefusesUnsafeArtifacts(t *testing.T) {
	project := t.TempDir()
	runDir := filepath.Join(project, ".syl", "runs", "running-173")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := runrecord.Write(runrecord.Path(runDir), runrecord.State{
		Status: runrecord.Running, Activity: runrecord.Reviewing, Iteration: 1, MaxIterations: 3,
		PID: testAlivePID, Hostname: testHostname(t), StartedAt: time.Now().UTC(), Kind: runrecord.Implement, TicketRef: "#173",
	}); err != nil {
		t.Fatal(err)
	}
	writeWebArtifact(t, runDir, "metadata.txt", "Branch: feat/example\n")
	writeWebArtifact(t, runDir, "iteration-01-review.feed", "review")
	outside := filepath.Join(t.TempDir(), "outside.txt")
	writeWebArtifact(t, filepath.Dir(outside), filepath.Base(outside), "secret")
	if err := os.Symlink(outside, filepath.Join(runDir, "outside-link")); err != nil {
		t.Fatal(err)
	}

	server, err := newServer(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	body := serveRun(t, server.Handler(), runDir, "/runs")
	if !strings.Contains(body, "hx-trigger=\"every 3s [document.visibilityState === 'visible']\"") {
		t.Fatalf("running Run body = %s, want polling trigger", body)
	}

	for _, artifact := range []string{"../../config.toml", "/tmp/config.toml", "outside-link"} {
		request := httptest.NewRequest(http.MethodGet, "/runs/artifact?path="+url.QueryEscape(runDir)+"&artifact="+url.QueryEscape(artifact), nil)
		request.Host = "127.0.0.1:7777"
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, request)
		if recorder.Code == http.StatusOK || strings.Contains(recorder.Body.String(), "secret") {
			t.Fatalf("unsafe artifact %q response = %d/%q", artifact, recorder.Code, recorder.Body.String())
		}
	}

	for _, route := range []string{"/runs", "/runs/content"} {
		request := httptest.NewRequest(http.MethodGet, route+"?path="+url.QueryEscape(filepath.Dir(outside)), nil)
		request.Host = "127.0.0.1:7777"
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, request)
		if recorder.Code == http.StatusOK {
			t.Fatalf("unsafe Run path on %s returned OK: %q", route, recorder.Body.String())
		}
	}
}

func TestHandlerDismissesInterruptedRunWithoutChangingRunFiles(t *testing.T) {
	sylHome, runDir := writeMutationFixture(t, false)
	server, err := newServer(t, sylHome)
	if err != nil {
		t.Fatal(err)
	}
	beforeRun := snapshotFiles(t, runDir)
	beforeHome := snapshotFiles(t, sylHome)
	token := tokenFromPage(t, serveOverview(t, server.Handler()))

	response := postMutation(t, server.Handler(), "/runs/dismiss", url.Values{
		"run_dir": {runDir}, "token": {token},
	}, "")
	if response.Code != http.StatusSeeOther {
		t.Fatalf("dismiss status = %d, want redirect; body = %q", response.Code, response.Body.String())
	}
	markers, err := openSylHome(t, sylHome).LiveRuns()
	if err != nil {
		t.Fatal(err)
	}
	if len(markers) != 0 {
		t.Fatalf("markers = %#v, want marker removed", markers)
	}
	if after := snapshotFiles(t, runDir); !reflect.DeepEqual(after, beforeRun) {
		t.Fatalf("Run files changed: before %#v, after %#v", beforeRun, after)
	}
	if after := snapshotFiles(t, sylHome); reflect.DeepEqual(after, beforeHome) {
		t.Fatal("syl home did not change after dismissing marker")
	}
	overview, err := readmodel.ReadOverview(openSylHome(t, sylHome))
	if err != nil {
		t.Fatal(err)
	}
	if len(overview.AwaitingAnswer)+len(overview.LiveRuns) != 0 {
		t.Fatalf("Overview still contains dismissed Runs: %#v", overview)
	}
}

func TestHandlerRefusesDismissForLiveRun(t *testing.T) {
	sylHome, runDir := writeMutationFixture(t, true)
	server, err := newServer(t, sylHome)
	if err != nil {
		t.Fatal(err)
	}
	beforeRun := snapshotFiles(t, runDir)
	beforeHome := snapshotFiles(t, sylHome)
	token := tokenFromPage(t, serveOverview(t, server.Handler()))

	response := postMutation(t, server.Handler(), "/runs/dismiss", url.Values{
		"run_dir": {runDir}, "token": {token},
	}, "")
	if response.Code != http.StatusConflict {
		t.Fatalf("dismiss live status = %d, want conflict", response.Code)
	}
	if after := snapshotFiles(t, runDir); !reflect.DeepEqual(after, beforeRun) {
		t.Fatalf("live Run files changed: before %#v, after %#v", beforeRun, after)
	}
	if after := snapshotFiles(t, sylHome); !reflect.DeepEqual(after, beforeHome) {
		t.Fatalf("syl home changed after refusing live Run: before %#v, after %#v", beforeHome, after)
	}
}

func TestHandlerRejectsMutationWithoutTokenWrongTokenAndForeignOrigin(t *testing.T) {
	sylHome, runDir := writeMutationFixture(t, false)
	server, err := newServer(t, sylHome)
	if err != nil {
		t.Fatal(err)
	}
	token := tokenFromPage(t, serveOverview(t, server.Handler()))
	beforeRun := snapshotFiles(t, runDir)
	beforeHome := snapshotFiles(t, sylHome)
	for _, test := range []struct {
		name   string
		token  string
		origin string
	}{
		{name: "missing token"},
		{name: "wrong token", token: "wrong-token"},
		{name: "foreign origin", token: token, origin: "http://evil.example:7777"},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := postMutation(t, server.Handler(), "/runs/dismiss", url.Values{
				"run_dir": {runDir}, "token": {test.token},
			}, test.origin)
			if response.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want forbidden", response.Code)
			}
			if after := snapshotFiles(t, runDir); !reflect.DeepEqual(after, beforeRun) {
				t.Fatalf("Run files changed: before %#v, after %#v", beforeRun, after)
			}
			if after := snapshotFiles(t, sylHome); !reflect.DeepEqual(after, beforeHome) {
				t.Fatalf("syl home changed: before %#v, after %#v", beforeHome, after)
			}
		})
	}
}

func TestHandlerAcceptsItsOwnOrigin(t *testing.T) {
	sylHome, runDir := writeMutationFixture(t, false)
	server, err := newServer(t, sylHome)
	if err != nil {
		t.Fatal(err)
	}
	token := tokenFromPage(t, serveOverview(t, server.Handler()))

	response := postMutation(t, server.Handler(), "/runs/dismiss", url.Values{
		"run_dir": {runDir}, "token": {token},
	}, "http://localhost:7777")
	if response.Code != http.StatusSeeOther {
		t.Fatalf("same-origin dismiss status = %d, want redirect", response.Code)
	}
}

func TestHandlerRejectsMalformedAndIncompleteMutations(t *testing.T) {
	server, err := newServer(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	token := tokenFromPage(t, serveOverview(t, server.Handler()))
	for _, test := range []struct {
		name  string
		route string
		body  string
		want  int
	}{
		{name: "dismiss malformed form", route: "/runs/dismiss", body: "%", want: http.StatusBadRequest},
		{name: "dismiss missing run", route: "/runs/dismiss", body: "token=", want: http.StatusBadRequest},
		{name: "forget malformed form", route: "/projects/forget", body: "%", want: http.StatusBadRequest},
		{name: "forget missing project", route: "/projects/forget", body: "token=", want: http.StatusBadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := rawMutation(t, server.Handler(), http.MethodPost, test.route, test.body, token, false)
			if response.Code != test.want {
				t.Fatalf("status = %d, want %d; body = %q", response.Code, test.want, response.Body.String())
			}
		})
	}

	response := rawMutation(t, server.Handler(), http.MethodGet, "/runs/dismiss", "", token, false)
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET dismiss status = %d, want method not allowed", response.Code)
	}
}

func TestHandlerReportsDismissStateReadFailure(t *testing.T) {
	sylHome, runDir := writeMutationFixture(t, false)
	if err := os.WriteFile(runrecord.Path(runDir), []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	server, err := newServer(t, sylHome)
	if err != nil {
		t.Fatal(err)
	}
	token := tokenFromPage(t, serveOverview(t, server.Handler()))
	response := rawMutation(t, server.Handler(), http.MethodPost, "/runs/dismiss", url.Values{
		"run_dir": {runDir},
	}.Encode(), token, false)
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("dismiss corrupt-state status = %d, want internal server error", response.Code)
	}
}

func TestHandlerReportsForgetPathFailure(t *testing.T) {
	server, err := newServer(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	token := tokenFromPage(t, serveOverview(t, server.Handler()))
	response := rawMutation(t, server.Handler(), http.MethodPost, "/projects/forget", url.Values{
		"path": {"\x00"},
	}.Encode(), token, false)
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("forget invalid-path status = %d, want internal server error", response.Code)
	}
}

func TestHandlerReturnsOverviewFragmentForHXMutation(t *testing.T) {
	sylHome, runDir := writeMutationFixture(t, false)
	server, err := newServer(t, sylHome)
	if err != nil {
		t.Fatal(err)
	}
	token := tokenFromPage(t, serveOverview(t, server.Handler()))
	response := rawMutation(t, server.Handler(), http.MethodPost, "/runs/dismiss", url.Values{
		"run_dir": {runDir},
	}.Encode(), token, true)
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("HX dismiss status/Content-Type = %d/%q, want 200/html", response.Code, response.Header().Get("Content-Type"))
	}
}

func TestHandlerForgetsProjectWithoutChangingProjectFiles(t *testing.T) {
	sylHome := t.TempDir()
	project := t.TempDir()
	if err := os.MkdirAll(filepath.Join(project, ".syl"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".syl", "config.toml"), []byte("invalid = [\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	projectFile := filepath.Join(project, "untouched.txt")
	if err := os.WriteFile(projectFile, []byte("keep me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeWebRegistry(t, sylHome, sylhome.RegisteredProject{Path: project})
	server, err := newServer(t, sylHome)
	if err != nil {
		t.Fatal(err)
	}
	beforeProject := snapshotFiles(t, project)
	token := tokenFromPage(t, serveOverview(t, server.Handler()))

	response := postMutation(t, server.Handler(), "/projects/forget", url.Values{
		"path": {project}, "token": {token},
	}, "")
	if response.Code != http.StatusSeeOther {
		t.Fatalf("forget status = %d, want redirect; body = %q", response.Code, response.Body.String())
	}
	entries, err := openSylHome(t, sylHome).Projects()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("registry entries = %#v, want forgotten Project removed", entries)
	}
	if after := snapshotFiles(t, project); !reflect.DeepEqual(after, beforeProject) {
		t.Fatalf("Project files changed: before %#v, after %#v", beforeProject, after)
	}
}

func TestHandlerProjectRejectsUnknownProjectAndMissingPath(t *testing.T) {
	server, err := newServer(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		path string
		want int
	}{
		{name: "missing path", path: "/projects", want: http.StatusBadRequest},
		{name: "unknown project", path: "/projects?path=" + url.QueryEscape(t.TempDir()), want: http.StatusNotFound},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7777"+test.path, nil)
			request.Host = "127.0.0.1:7777"
			recorder := httptest.NewRecorder()
			server.Handler().ServeHTTP(recorder, request)
			if recorder.Code != test.want {
				t.Fatalf("status = %d, want %d; body = %q", recorder.Code, test.want, recorder.Body.String())
			}
		})
	}
}

func TestHandlerServesOverviewAndEmbeddedAssets(t *testing.T) {
	server, err := newServer(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7777/", nil)
	request.Host = "127.0.0.1:7777"
	recorder := httptest.NewRecorder()

	server.Handler().ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %q", recorder.Code, recorder.Body.String())
	}
	assetRequest := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7777/assets/htmx.min.js", nil)
	assetRequest.Host = "127.0.0.1:7777"
	assetRecorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(assetRecorder, assetRequest)
	if assetRecorder.Code != http.StatusOK {
		t.Fatalf("htmx asset status = %d, want OK", assetRecorder.Code)
	}
	styleRequest := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7777/assets/style.css", nil)
	styleRequest.Host = "127.0.0.1:7777"
	styleRecorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(styleRecorder, styleRequest)
	if styleRecorder.Code != http.StatusOK {
		t.Fatalf("style asset status = %d, want OK", styleRecorder.Code)
	}
}

func TestServeStopsWhenContextIsCancelled(t *testing.T) {
	server, err := newServer(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	listener := &blockingListener{closed: make(chan struct{})}
	contextToCancel, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- server.Serve(contextToCancel, listener) }()
	cancel()

	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("Serve() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve() did not stop after context cancellation")
	}
}

type blockingListener struct {
	once   sync.Once
	closed chan struct{}
}

func (listener *blockingListener) Accept() (net.Conn, error) {
	if listener.closed == nil {
		listener.closed = make(chan struct{})
	}
	<-listener.closed
	return nil, errors.New("listener closed")
}

func (listener *blockingListener) Close() error {
	if listener.closed == nil {
		listener.closed = make(chan struct{})
	}
	listener.once.Do(func() { close(listener.closed) })
	return nil
}

func (*blockingListener) Addr() net.Addr { return fakeAddress("127.0.0.1:7777") }

type fakeAddress string

func (address fakeAddress) Network() string { return "tcp" }

func (address fakeAddress) String() string { return string(address) }

func serveOverview(t *testing.T, handler http.Handler) string {
	t.Helper()
	host := "127.0.0.1:7777"
	request := httptest.NewRequest(http.MethodGet, "http://"+host+"/", nil)
	request.Host = host
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("Overview status = %d; body = %q", recorder.Code, recorder.Body.String())
	}
	return recorder.Body.String()
}

func testHostname(t *testing.T) string {
	t.Helper()
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	return host
}

func writeWebRegistry(t *testing.T, sylHome string, entries ...sylhome.RegisteredProject) {
	t.Helper()
	contents, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sylHome, "projects.json"), contents, 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeWebRun(t *testing.T, project, name string, state runrecord.State) {
	t.Helper()
	runDir := filepath.Join(project, ".syl", "runs", name)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := runrecord.Write(runrecord.Path(runDir), state); err != nil {
		t.Fatal(err)
	}
}

func serveProject(t *testing.T, handler http.Handler, projectPath, route string) string {
	t.Helper()
	recorder := serveProjectResponse(t, handler, projectPath, route)
	if recorder.Code != http.StatusOK {
		t.Fatalf("Project status = %d; body = %q", recorder.Code, recorder.Body.String())
	}
	return recorder.Body.String()
}

func serveProjectResponse(t *testing.T, handler http.Handler, projectPath, route string) *httptest.ResponseRecorder {
	t.Helper()
	requestURL := "http://127.0.0.1:7777" + route + "?path=" + url.QueryEscape(projectPath)
	request := httptest.NewRequest(http.MethodGet, requestURL, nil)
	request.Host = "127.0.0.1:7777"
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func configSaveRoute(projectPath string) string {
	return "/projects/config/save?path=" + url.QueryEscape(projectPath)
}

func configForm(t *testing.T, projectPath, token string) url.Values {
	t.Helper()
	snapshot, err := configedit.Load(projectPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{}
	form.Set("token", token)
	form.Set("version", snapshot.Version)
	form.Set("tracker.issues", snapshot.Values.TrackerIssues)
	form.Set("tracker.reviews", snapshot.Values.TrackerReviews)
	form.Set("publish.language", snapshot.Values.PublishLanguage)
	setRoleForm(form, "plan", snapshot.Values.Plan)
	setRoleForm(form, "implement", snapshot.Values.Implement)
	setRoleForm(form, "review", snapshot.Values.Review)
	form.Set("loop.max_iterations", strconv.Itoa(snapshot.Values.MaxIterations))
	form.Set("loop.rollover", snapshot.Values.Rollover)
	if snapshot.Values.NotificationsEnabled {
		form.Set("notifications.enabled", "true")
	}
	form.Set("worktree.root", snapshot.Values.WorktreeRoot)
	form.Set("worktree.setup", snapshot.Values.WorktreeSetup)
	for _, path := range snapshot.Values.WorktreeCopy {
		form.Add("worktree.copy", path)
	}
	return form
}

func setRoleForm(form url.Values, name string, values configedit.RoleValues) {
	prefix := "roles." + name + "."
	form.Set(prefix+"harness", values.Harness)
	form.Set(prefix+"model", values.Model)
	form.Set(prefix+"effort", values.Effort)
	form.Set(prefix+"sandbox", values.SandboxMode)
	if values.MCP {
		form.Set(prefix+"mcp", "true")
	}
}

func serveRun(t *testing.T, handler http.Handler, runDir, route string) string {
	t.Helper()
	requestURL := "http://127.0.0.1:7777" + route + "?path=" + url.QueryEscape(runDir)
	request := httptest.NewRequest(http.MethodGet, requestURL, nil)
	request.Host = "127.0.0.1:7777"
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("Run status = %d; body = %q", recorder.Code, recorder.Body.String())
	}
	return recorder.Body.String()
}

func writeWebArtifact(t *testing.T, directory, name, contents string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(directory, name), []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeMutationFixture(t *testing.T, live bool) (string, string) {
	t.Helper()
	sylHome := t.TempDir()
	project := t.TempDir()
	if _, err := config.Init(project); err != nil {
		t.Fatal(err)
	}
	writeWebRegistry(t, sylHome, sylhome.RegisteredProject{Path: project})
	runDir := filepath.Join(project, ".syl", "runs", "run-183")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pid := testDeadPID
	if live {
		pid = testAlivePID
	}
	state := runrecord.State{
		Status: runrecord.Running, Activity: runrecord.Implementing, PID: pid,
		Hostname: testHostname(t), StartedAt: time.Now().UTC(), Kind: runrecord.Implement, TicketRef: "#183",
	}
	if err := runrecord.Write(runrecord.Path(runDir), state); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "metadata.txt"), []byte("Work root: /worktree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	createLiveRun(t, sylHome, project, runDir, state.TicketRef, state.PID, state.Hostname)
	return sylHome, runDir
}

func newServer(t *testing.T, path string) (*web.Server, error) {
	t.Helper()
	return web.NewWithProcessLiveness(openSylHome(t, path), 7777, testProcessAlive, nil)
}

func openSylHome(t *testing.T, path string) sylhome.Dir {
	t.Helper()
	dir, err := sylhome.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func createLiveRun(t *testing.T, sylHome, project, runDir, ticket string, pid int, host string) {
	t.Helper()
	run, err := openSylHome(t, sylHome).MarkLive(sylhome.LiveRun{
		ProjectPath: project,
		RunDir:      runDir,
		TicketRef:   ticket,
		Host:        host,
		PID:         pid,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = run.Unmark() })
}

func tokenFromPage(t *testing.T, body string) string {
	t.Helper()
	match := regexp.MustCompile(`name="syl-token" content="([^"]+)"`).FindStringSubmatch(body)
	if len(match) != 2 || match[1] == "" {
		t.Fatalf("page does not contain a UI token: %q", body)
	}
	return match[1]
}

func postMutation(t *testing.T, handler http.Handler, route string, values url.Values, origin string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7777"+route, strings.NewReader(values.Encode()))
	request.Host = "127.0.0.1:7777"
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		request.Header.Set("Origin", origin)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func rawMutation(t *testing.T, handler http.Handler, method, route, body, token string, hx bool) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, "http://127.0.0.1:7777"+route, strings.NewReader(body))
	request.Host = "127.0.0.1:7777"
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("X-Syl-Token", token)
	if hx {
		request.Header.Set("HX-Request", "true")
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func TestLiveRunPageInstallsSpanReconciliationBeforeSpansAppear(t *testing.T) {
	project := t.TempDir()
	runDir := filepath.Join(project, ".syl", "runs", "live-without-spans")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := runrecord.Write(runrecord.Path(runDir), runrecord.State{
		Status: runrecord.Running, Activity: runrecord.Implementing, Iteration: 1, MaxIterations: 1,
		PID: testAlivePID, Hostname: testHostname(t), StartedAt: time.Now().UTC(),
		Kind: runrecord.Implement, TicketRef: "#173",
	}); err != nil {
		t.Fatal(err)
	}
	server, err := newServer(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	body := serveRun(t, server.Handler(), runDir, "/runs")
	for _, required := range []string{
		`document.body.addEventListener('htmx:beforeSwap'`,
		`incoming.querySelectorAll('.activity-span-row[hx-preserve][id]')`,
		`function syncSpanRow(current,incoming)`, `function syncSpanChildren(current,incoming)`,
		`if(current){syncSpanRow(current,row);}`, `currentList.insertBefore(currentRow,reference)`,
		`currentOutcome.textContent=incomingOutcome.textContent;`,
		`event.detail.serverResponse=template.innerHTML;`, `function field(row,name)`,
	} {
		if !strings.Contains(body, required) {
			t.Fatalf("live Run page without spans is missing refresh behavior %q", required)
		}
	}
	if strings.Contains(body, `isEqualNode`) {
		t.Fatal("live Run span reconciliation compares full rows and would discard client state")
	}
}

func TestRunSpanPanelLoadsAgentTranscriptOnDemand(t *testing.T) {
	project := t.TempDir()
	runDir := filepath.Join(project, ".syl", "runs", "span-panel-305")
	if err := os.MkdirAll(filepath.Join(runDir, "spans"), 0o755); err != nil {
		t.Fatal(err)
	}
	startedAt := time.Now().UTC()
	if err := runrecord.Write(runrecord.Path(runDir), runrecord.State{
		Status: runrecord.Running, Activity: runrecord.Implementing, Iteration: 1, MaxIterations: 1,
		PID: testAlivePID, Hostname: testHostname(t), StartedAt: startedAt,
		Kind: runrecord.Implement, TicketRef: "#305",
	}); err != nil {
		t.Fatal(err)
	}
	writeWebArtifact(t, runDir, "metadata.txt", "Branch: feat/web-span-hover-panels\n")
	writeWebArtifact(t, runDir, "activities.jsonl", `{"type":"start","span_id":"span-agent","activity":"implementing","iteration":"1","label":"implementing","transcript_path":"spans/span-agent.transcript","started_at":"`+startedAt.Format(time.RFC3339Nano)+`"}`+"\n")
	writeWebArtifact(t, filepath.Join(runDir, "spans"), "span-agent.transcript", "transcript secret: tool and thinking lines\n")
	server, err := newServer(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	page := serveRun(t, server.Handler(), runDir, "/runs")
	if strings.Contains(page, "transcript secret") {
		t.Fatal("Run page preloaded span transcript contents")
	}

	request := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7777/runs/span?path="+url.QueryEscape(runDir)+"&span=span-agent", nil)
	request.Host = "127.0.0.1:7777"
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "transcript secret") {
		t.Fatalf("span panel status = %d; body = %q, want transcript from on-demand endpoint", response.Code, response.Body.String())
	}
}

func TestRunSpanPanelShowsDeterministicSpanDetails(t *testing.T) {
	project := t.TempDir()
	runDir := filepath.Join(project, ".syl", "runs", "deterministic-span-panels-305")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	startedAt := time.Now().UTC()
	endedAt := startedAt.Add(time.Minute)
	if err := runrecord.Write(runrecord.Path(runDir), runrecord.State{
		Status: runrecord.Running, Activity: runrecord.AwaitingAnswer, Iteration: 1, MaxIterations: 1,
		PID: testAlivePID, Hostname: testHostname(t), StartedAt: startedAt, Kind: runrecord.Implement, TicketRef: "#305",
	}); err != nil {
		t.Fatal(err)
	}
	writeWebArtifact(t, runDir, "metadata.txt", "Branch: feat/web-span-hover-panels\nBranch point: abc123\nWork root: /worktrees/305\n")
	var events strings.Builder
	appendSpan := func(start runrecord.ActivitySpanStart, end *runrecord.ActivitySpanEnd) {
		t.Helper()
		start.Type = runrecord.ActivityStart
		startBytes, err := json.Marshal(start)
		if err != nil {
			t.Fatal(err)
		}
		events.Write(startBytes)
		events.WriteByte('\n')
		if end == nil {
			return
		}
		end.Type = runrecord.ActivityEnd
		endBytes, err := json.Marshal(end)
		if err != nil {
			t.Fatal(err)
		}
		events.Write(endBytes)
		events.WriteByte('\n')
	}
	appendSpan(runrecord.ActivitySpanStart{SpanID: "span-setup", Activity: runrecord.Preparing, Label: "preparing worktree", StartedAt: startedAt}, &runrecord.ActivitySpanEnd{SpanID: "span-setup", EndedAt: endedAt, Outcome: "completed"})
	appendSpan(runrecord.ActivitySpanStart{SpanID: "span-gates", Activity: runrecord.Gating, Iteration: "1", Label: "1/1 — running Gates (attempt 1)", StartedAt: startedAt}, &runrecord.ActivitySpanEnd{SpanID: "span-gates", EndedAt: endedAt, Outcome: "red"})
	appendSpan(runrecord.ActivitySpanStart{SpanID: "span-commit", Activity: runrecord.Committing, Label: "committing", StartedAt: startedAt}, &runrecord.ActivitySpanEnd{SpanID: "span-commit", EndedAt: endedAt, Outcome: "completed", Details: "Commit SHA: 123abc\nCommit message:\nfeat: add span panels"})
	appendSpan(runrecord.ActivitySpanStart{SpanID: "span-push", Activity: runrecord.Pushing, Label: "pushing", StartedAt: startedAt}, &runrecord.ActivitySpanEnd{SpanID: "span-push", EndedAt: endedAt, Outcome: "failed", Details: "remote rejected update"})
	appendSpan(runrecord.ActivitySpanStart{SpanID: "span-pr", Activity: runrecord.Publishing, Label: "opening PR", StartedAt: startedAt}, &runrecord.ActivitySpanEnd{SpanID: "span-pr", EndedAt: endedAt, Outcome: "completed", Details: "https://example.test/pull/305"})
	appendSpan(runrecord.ActivitySpanStart{SpanID: "span-question", Activity: runrecord.AwaitingAnswer, Label: "Which option should I use?", StartedAt: startedAt}, nil)
	appendSpan(runrecord.ActivitySpanStart{SpanID: "span-answered", Activity: runrecord.AwaitingAnswer, Label: "Which answer was selected?", StartedAt: startedAt}, &runrecord.ActivitySpanEnd{SpanID: "span-answered", EndedAt: endedAt, Outcome: "completed", Answer: "Use option B."})
	appendSpan(runrecord.ActivitySpanStart{SpanID: "span-cancelled-question", Activity: runrecord.AwaitingAnswer, Label: "Which option was cancelled?", StartedAt: startedAt}, &runrecord.ActivitySpanEnd{SpanID: "span-cancelled-question", EndedAt: endedAt, Outcome: "cancelled"})
	writeWebArtifact(t, runDir, "activities.jsonl", events.String())
	setupOutput := "installing dependencies\nsetup complete\n"
	writeWebArtifact(t, runDir, runrecord.WorktreeSetupOutputFile, setupOutput)
	var gateOutput strings.Builder
	for line := 1; line <= 210; line++ {
		fmt.Fprintf(&gateOutput, "gate-line-%03d\n", line)
	}
	writeWebArtifact(t, runDir, "iteration-01-gate-attempt-01.output.txt", gateOutput.String())
	server, err := newServer(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		span string
		want []string
	}{
		{span: "span-setup", want: []string{"/worktrees/305", "feat/web-span-hover-panels", "abc123", "installing dependencies"}},
		{span: "span-gates", want: []string{"red", "Gate output"}},
		{span: "span-commit", want: []string{"123abc", "feat: add span panels"}},
		{span: "span-push", want: []string{"origin", "feat/web-span-hover-panels", "remote rejected update"}},
		{span: "span-pr", want: []string{"https://example.test/pull/305"}},
		{span: "span-question", want: []string{"Which option should I use?", "answer in the terminal"}},
		{span: "span-answered", want: []string{"Which answer was selected?", "Use option B."}},
		{span: "span-cancelled-question", want: []string{"Which option was cancelled?", "cancelled"}},
	} {
		t.Run(test.span, func(t *testing.T) {
			body := serveSpanPanel(t, server.Handler(), runDir, test.span)
			for _, want := range test.want {
				if !strings.Contains(body, want) {
					t.Errorf("span panel %s is missing %q: %s", test.span, want, body)
				}
			}
		})
	}
	cancelledQuestion := serveSpanPanel(t, server.Handler(), runDir, "span-cancelled-question")
	if strings.Contains(cancelledQuestion, "answer in the terminal") {
		t.Fatalf("cancelled question panel = %s, want no pending answer prompt", cancelledQuestion)
	}

	gatePanel := serveSpanPanel(t, server.Handler(), runDir, "span-gates")
	if strings.Contains(gatePanel, "gate-line-010") || strings.Contains(gatePanel, "gate-line-210\ngate-line-211") {
		t.Fatalf("Gate output includes lines outside the last 200: %s", gatePanel)
	}
	if got := strings.Count(gatePanel, "gate-line-"); got != 200 {
		t.Fatalf("Gate panel line count = %d, want 200", got)
	}
	for _, want := range []string{"gate-line-011", "gate-line-210", "Open full Gate output", "iteration-01-gate-attempt-01.output.txt"} {
		if !strings.Contains(gatePanel, want) {
			t.Errorf("Gate panel is missing %q: %s", want, gatePanel)
		}
	}
}

func TestRunSpanPanelDoesNotShowLegacyAgentSpanWithoutTranscript(t *testing.T) {
	project := t.TempDir()
	runDir := filepath.Join(project, ".syl", "runs", "legacy-span-305")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	startedAt := time.Now().UTC()
	if err := runrecord.Write(runrecord.Path(runDir), runrecord.State{
		Status: runrecord.Approved, StartedAt: startedAt, Kind: runrecord.Implement, TicketRef: "#305",
	}); err != nil {
		t.Fatal(err)
	}
	writeWebArtifact(t, runDir, "activities.jsonl", `{"type":"start","span_id":"legacy-agent","activity":"implementing","iteration":"1","label":"implementing","started_at":"`+startedAt.Format(time.RFC3339Nano)+`"}`+"\n")
	server, err := newServer(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	response := requestSpanPanel(t, server.Handler(), runDir, "legacy-agent")
	if response.Code != http.StatusNotFound {
		t.Fatalf("legacy agent span panel status = %d, want 404; body = %q", response.Code, response.Body.String())
	}
	page := serveRun(t, server.Handler(), runDir, "/runs")
	if !strings.Contains(page, `data-panel-available="false"`) || strings.Contains(page, `<div class="span-panel-loading">`) {
		t.Fatalf("legacy agent Run page = %s, want unavailable panel without a loading placeholder", page)
	}
}

func TestRunSpanPanelRejectsUnsafeSpanID(t *testing.T) {
	project := t.TempDir()
	runDir := filepath.Join(project, ".syl", "runs", "unsafe-span-id-305")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	server, err := newServer(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	unsafeResponse := requestSpanPanel(t, server.Handler(), runDir, "../metadata")
	if unsafeResponse.Code != http.StatusBadRequest {
		t.Fatalf("unsafe span ID status = %d, want 400; body = %q", unsafeResponse.Code, unsafeResponse.Body.String())
	}
}

func TestRunSpanPanelRefreshesLiveAgentTranscript(t *testing.T) {
	project := t.TempDir()
	runDir := filepath.Join(project, ".syl", "runs", "live-span-panel-305")
	if err := os.MkdirAll(filepath.Join(runDir, "spans"), 0o755); err != nil {
		t.Fatal(err)
	}
	startedAt := time.Now().UTC()
	if err := runrecord.Write(runrecord.Path(runDir), runrecord.State{
		Status: runrecord.Running, Activity: runrecord.Implementing, Iteration: 1, MaxIterations: 1,
		PID: testAlivePID, Hostname: testHostname(t), StartedAt: startedAt,
		Kind: runrecord.Implement, TicketRef: "#305",
	}); err != nil {
		t.Fatal(err)
	}
	writeWebArtifact(t, runDir, "activities.jsonl", `{"type":"start","span_id":"span-live","activity":"implementing","iteration":"1","label":"implementing","transcript_path":"spans/span-live.transcript","started_at":"`+startedAt.Format(time.RFC3339Nano)+`"}`+"\n")
	writeWebArtifact(t, filepath.Join(runDir, "spans"), "span-live.transcript", "first entry\n")
	server, err := newServer(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	first := serveSpanPanel(t, server.Handler(), runDir, "span-live")
	if !strings.Contains(first, `data-live="true"`) || !strings.Contains(first, "first entry") {
		t.Fatalf("live transcript panel = %s, want initial entry and live polling", first)
	}
	file, err := os.OpenFile(filepath.Join(runDir, "spans", "span-live.transcript"), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("second entry\n"); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	second := serveSpanPanel(t, server.Handler(), runDir, "span-live")
	if !strings.Contains(second, "first entry") || !strings.Contains(second, "second entry") {
		t.Fatalf("refreshed live transcript panel = %s, want appended entry", second)
	}
}

func serveSpanPanel(t *testing.T, handler http.Handler, runDir, spanID string) string {
	t.Helper()
	response := requestSpanPanel(t, handler, runDir, spanID)
	if response.Code != http.StatusOK {
		t.Fatalf("span panel status = %d; body = %q", response.Code, response.Body.String())
	}
	return response.Body.String()
}

func requestSpanPanel(t *testing.T, handler http.Handler, runDir, spanID string) *httptest.ResponseRecorder {
	t.Helper()
	requestURL := "http://127.0.0.1:7777/runs/span?path=" + url.QueryEscape(runDir) + "&span=" + url.QueryEscape(spanID)
	request := httptest.NewRequest(http.MethodGet, requestURL, nil)
	request.Host = "127.0.0.1:7777"
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func snapshotFiles(t *testing.T, root string) map[string][]byte {
	t.Helper()
	snapshot, err := testutil.SnapshotFiles(root)
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	return snapshot
}
