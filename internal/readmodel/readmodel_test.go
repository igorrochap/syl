package readmodel_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/readmodel"
	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/sylhome"
	"github.com/igorrochap/syl/internal/testutil"
	"github.com/igorrochap/syl/internal/usage"
)

const (
	testAlivePID = 12345
	testDeadPID  = 999999
)

func testProcessAlive(pid int) bool {
	return pid == testAlivePID
}

func TestReaderReadsProjectRunHistoryNewestFirst(t *testing.T) {
	sylHome := t.TempDir()
	project := t.TempDir()
	if _, err := config.Init(project); err != nil {
		t.Fatal(err)
	}
	writeRegistryEntry(t, sylHome, sylhome.RegisteredProject{
		Path: project, FirstSeen: time.Date(2026, time.September, 2, 0, 0, 0, 0, time.UTC),
	})

	writeHistoryRun(t, project, "20260924T120000.000000000Z-running", runrecord.State{
		Status: runrecord.Running, Activity: runrecord.Implementing, Iteration: 2, MaxIterations: 3,
		PID: testAlivePID, Hostname: hostname(t), StartedAt: time.Date(2026, time.September, 24, 12, 0, 0, 0, time.UTC),
		Kind: runrecord.Implement, TicketRef: "#184",
	}, "Implementer harness: codex\n", usage.Artifact{Entries: []usage.Entry{{
		Tracked: true, Metrics: &usage.Metrics{TotalTokens: 900000},
	}}})

	ended := time.Date(2026, time.September, 24, 11, 30, 0, 0, time.UTC)
	writeHistoryRun(t, project, "20260924T110000.000000000Z-approved", runrecord.State{
		Status: runrecord.Approved, Iteration: 1, MaxIterations: 3, EndedAt: &ended,
		StartedAt: time.Date(2026, time.September, 24, 11, 0, 0, 0, time.UTC),
		Kind:      runrecord.Implement, TicketRef: "#183",
	}, "Implementer harness: codex\n", usage.Artifact{Entries: []usage.Entry{{
		Tracked: true, Metrics: &usage.Metrics{TotalTokens: 2200000},
	}}})
	if err := os.WriteFile(filepath.Join(project, ".syl", "runs", "20260924T110000.000000000Z-approved", "summary.txt"), []byte("Final verdict: approve\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	writeHistoryRun(t, project, "20260924T100000.000000000Z-review", runrecord.State{
		Status: runrecord.Approved, Iteration: 1, MaxIterations: 1, EndedAt: &ended,
		StartedAt: time.Date(2026, time.September, 24, 10, 0, 0, 0, time.UTC),
		Kind:      runrecord.Review, TicketRef: "release-candidate",
	}, "Ticket: release-candidate\nReviewer harness: claude\n", usage.Artifact{})

	writeLegacyHistoryRun(t, project, "20260924T090000.000000000Z-182", "Branch: feat/legacy\n", "Iterations: 2\nFinal verdict: approve\n", nil)
	writeLegacyHistoryRun(t, project, "20260924T080000.000000000Z-181", "Branch: feat/unknown\n", "", []byte("not usage json"))
	writeLegacyHistoryRun(t, project, "20260924T070000.000000000Z-180", "", "", nil)

	page, err := newReader(t, sylHome).ReadProject(project)
	if err != nil {
		t.Fatalf("ReadProject() error = %v", err)
	}
	if page.Project.Health != readmodel.HealthOK || page.Project.IssueTracker != config.TrackerGitHub || page.Project.ReviewLog != config.TrackerLocal {
		t.Fatalf("Project = %#v, want config and healthy project", page.Project)
	}
	if len(page.Runs) != 6 {
		t.Fatalf("Runs = %d, want 6", len(page.Runs))
	}
	if got := page.Runs[0].TicketRef; got != "#184" {
		t.Fatalf("newest Run ticket = %q, want #184", got)
	}
	if page.Runs[0].Status != runrecord.ObservedRunning || page.Runs[0].Activity != "implementing" || page.Runs[0].Iteration != 2 || page.Runs[0].TotalTokens != 900000 {
		t.Fatalf("running Run = %#v, want live state and usage", page.Runs[0])
	}
	if !page.Runs[0].DurationKnown {
		t.Fatal("running Run duration is unknown")
	}
	if page.Runs[1].Status != runrecord.ObservedApproved || page.Runs[1].Verdict != "approve" || page.Runs[1].TotalTokens != 2200000 {
		t.Fatalf("approved Run = %#v, want final state, verdict, and usage", page.Runs[1])
	}
	if page.Runs[2].Kind != runrecord.Review || page.Runs[2].TicketRef != "release-candidate" {
		t.Fatalf("standalone review = %#v, want non-numeric reference", page.Runs[2])
	}
	if page.Runs[3].Status != runrecord.ObservedCompleted || page.Runs[3].TicketRef != "#182" || page.Runs[3].Iteration != 2 || page.Runs[3].Verdict != "approve" {
		t.Fatalf("legacy completed Run = %#v, want derived values", page.Runs[3])
	}
	if page.Runs[4].Status != runrecord.ObservedUnknown || page.Runs[4].TokensKnown {
		t.Fatalf("legacy unknown Run = %#v, want unknown status and missing tokens", page.Runs[4])
	}
	if page.Runs[5].TicketRef != "" || page.Runs[5].Kind != "" || page.Runs[5].Status != runrecord.ObservedUnknown {
		t.Fatalf("incomplete Run = %#v, want missing values", page.Runs[5])
	}
}

func TestReaderReadsRunDetailsFromRecordedArtifacts(t *testing.T) {
	project := t.TempDir()
	if _, err := config.Init(project); err != nil {
		t.Fatal(err)
	}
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
	writeRunArtifact(t, runDir, "metadata.txt", "Branch: feat/implementer-context-rollover\nBranch point: 30de5905ca30\nWork root: /worktree\nImplementer harness: codex\nReviewer harness: claude\n")
	writeRunArtifact(t, runDir, "sessions.txt", "iteration 1 implement: implement-session\niteration 1 review: review-session\n")
	writeRunArtifact(t, runDir, "summary.txt", "Iterations: 1\nFinal verdict: approve\nSummary: Ready for review\nDiff stat:\n file.go | 2 ++\n")
	writeRunArtifact(t, runDir, "iteration-01-implement.feed", "implement feed")
	writeRunArtifact(t, runDir, "iteration-01-implement.transcript", "implement transcript")
	writeRunArtifact(t, runDir, "iteration-01-review.diff", "diff")
	writeRunArtifact(t, runDir, "iteration-01-review.feed", "review feed")
	writeRunArtifact(t, runDir, "iteration-01-review.transcript", "review transcript")
	writeRunArtifact(t, runDir, "iteration-01-verdict.txt", "VERDICT: approve\nSUMMARY: Ready for review\nFINDINGS:\n- [nit] file.go:1 — Consider a smaller helper\n- [blocking] file.go:2 — Fix this before merging\n")
	if err := usage.WriteArtifact(filepath.Join(runDir, "usage.json"), usage.Artifact{Entries: []usage.Entry{
		{Iteration: 1, Role: "implement", Harness: "codex", Model: "gpt-5.6", Tracked: true, Metrics: &usage.Metrics{
			InputTokens: 2000, CachedInputTokens: 1000, CacheWriteInputTokens: 20, OutputTokens: 80, TotalTokens: 2080,
		}},
		{Iteration: 1, Role: "review", Harness: "claude", Model: "claude-sonnet", Tracked: true, Metrics: &usage.Metrics{
			InputTokens: 100, CacheReadTokens: 40, CacheWriteTokens: 10, OutputTokens: 30, TotalTokens: 130,
		}},
	}}); err != nil {
		t.Fatal(err)
	}

	page, err := newReader(t, t.TempDir()).ReadRun(runDir)
	if err != nil {
		t.Fatalf("ReadRun() error = %v", err)
	}
	if page.Run.TicketRef != "#173" || page.Run.Branch != "feat/implementer-context-rollover" || page.Run.Status != runrecord.ObservedApproved {
		t.Fatalf("Run = %#v, want ticket, branch, and status", page.Run)
	}
	if page.Run.Duration != 41*time.Minute || page.Run.TotalTokens != 2210 || !page.Run.TokensKnown {
		t.Fatalf("Run timing/tokens = %#v, want duration and total tokens", page.Run)
	}
	if page.Metadata.BranchPoint != "30de5905ca30" || page.Metadata.WorkRoot != "/worktree" || len(page.Metadata.Sessions) != 2 {
		t.Fatalf("Metadata = %#v, want branch point, work root, and sessions", page.Metadata)
	}
	if page.Summary != "Ready for review" || page.DiffStat != "file.go | 2 ++" {
		t.Fatalf("summary/diff stat = %q/%q", page.Summary, page.DiffStat)
	}
	if len(page.Iterations) != 1 || len(page.Iterations[0].Roles) != 2 || len(page.Iterations[0].Roles[1].Artifacts) != 3 {
		t.Fatalf("Iterations = %#v, want two roles and three review artifacts", page.Iterations)
	}
	iteration := page.Iterations[0]
	if !iteration.HasVerdict || len(iteration.FindingGroups) != 2 || iteration.FindingGroups[0].Count != 1 || iteration.FindingGroups[1].Count != 1 {
		t.Fatalf("verdict groups = %#v, want one finding in each severity", iteration)
	}
	if len(page.Usage) != 2 || page.Usage[0].Role != "implement" || page.Usage[0].CachedTokens != 1020 {
		t.Fatalf("Usage = %#v, want per-role cached totals", page.Usage)
	}
	if len(page.Resume) != 2 || page.Resume[0].Command != "syl resume implement #173" || page.Resume[1].Command != "syl resume review #173" {
		t.Fatalf("Resume = %#v, want implement and review commands", page.Resume)
	}
}

func TestReaderDerivesRecoveryLinksAndInterruptedStatus(t *testing.T) {
	project, home := t.TempDir(), t.TempDir()
	predecessorID, recoveryID := "20261209T190000.000000000Z-345", "20261209T200000.000000000Z-345"
	writeHistoryRun(t, project, predecessorID, runrecord.State{
		Status: runrecord.Running, PID: testAlivePID, Hostname: "old-host", Kind: runrecord.Implement,
	}, "Branch: feat/recovery\nImplementer harness: codex\n", usage.Artifact{})
	writeHistoryRun(t, project, recoveryID, runrecord.State{
		Status: runrecord.Running, PID: testAlivePID, Hostname: "new-host", Kind: runrecord.Implement,
	}, "Branch: feat/recovery\nImplementer harness: codex\nPredecessor: "+predecessorID+"\n", usage.Artifact{})
	reader := newReader(t, home)
	predecessor, err := reader.ReadRun(filepath.Join(project, ".syl", "runs", predecessorID))
	if err != nil {
		t.Fatal(err)
	}
	if predecessor.Run.Status != runrecord.ObservedInterrupted || predecessor.Run.RecoveredBy != recoveryID {
		t.Fatalf("Predecessor = %#v, want Interrupted and Recovered by %s", predecessor.Run, recoveryID)
	}
	recovery, err := reader.ReadRun(filepath.Join(project, ".syl", "runs", recoveryID))
	if err != nil {
		t.Fatal(err)
	}
	if recovery.Run.RecoveryOf != predecessorID {
		t.Fatalf("Recovery link = %q, want %s", recovery.Run.RecoveryOf, predecessorID)
	}

	failedID := "20261209T180000.000000000Z-344"
	failedRecoveryID := "20261209T210000.000000000Z-344"
	writeHistoryRun(t, project, failedID, runrecord.State{Status: runrecord.Failed, Kind: runrecord.Implement}, "", usage.Artifact{})
	writeHistoryRun(t, project, failedRecoveryID, runrecord.State{Status: runrecord.Running, Kind: runrecord.Implement},
		"Predecessor: "+failedID+"\n", usage.Artifact{})
	failed, err := reader.ReadRun(filepath.Join(project, ".syl", "runs", failedID))
	if err != nil {
		t.Fatal(err)
	}
	if failed.Run.Status != runrecord.ObservedFailed {
		t.Fatalf("failed Predecessor status = %q, want failed", failed.Run.Status)
	}
}

func TestOverviewCountsAndDismissesRecoveredRunWithSurvivingMarker(t *testing.T) {
	project, home := t.TempDir(), t.TempDir()
	if _, err := config.Init(project); err != nil {
		t.Fatal(err)
	}
	project, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	if err := openSylHome(t, home).RegisterProject(project); err != nil {
		t.Fatal(err)
	}
	predecessorID, recoveryID := "predecessor-345", "recovery-345"
	predecessorDir := filepath.Join(project, ".syl", "runs", predecessorID)
	writeHistoryRun(t, project, predecessorID, runrecord.State{
		Status: runrecord.Running, PID: testAlivePID, Hostname: "old-host", Kind: runrecord.Implement,
	}, "Branch: feat/recovery\n", usage.Artifact{})
	writeHistoryRun(t, project, recoveryID, runrecord.State{
		Status: runrecord.Failed, Kind: runrecord.Implement,
	}, "Predecessor: "+predecessorID+"\n", usage.Artifact{})
	stateBefore, err := os.ReadFile(runrecord.Path(predecessorDir))
	if err != nil {
		t.Fatal(err)
	}
	createMarker(t, home, project, predecessorDir, "#345", testAlivePID, "old-host")

	reader := newReader(t, home)
	overview, err := reader.ReadOverview()
	if err != nil {
		t.Fatalf("ReadOverview() error = %v", err)
	}
	if len(overview.LiveRuns) != 1 || overview.LiveRuns[0].Status != runrecord.ObservedInterrupted {
		t.Fatalf("Overview live Runs = %#v, want the recovered Predecessor as Interrupted", overview.LiveRuns)
	}
	if len(overview.Projects) != 1 || overview.Projects[0].LiveRunCount != 0 || overview.Projects[0].InterruptedCount != 1 {
		t.Fatalf("Overview Project counts = %#v, want zero live and one interrupted", overview.Projects)
	}
	projectPage, err := reader.ReadProject(project)
	if err != nil {
		t.Fatalf("ReadProject() error = %v", err)
	}
	predecessorInterrupted := false
	for _, run := range projectPage.Runs {
		if filepath.Base(run.RunDir) == predecessorID {
			predecessorInterrupted = run.Status == runrecord.ObservedInterrupted
		}
	}
	if projectPage.Project.LiveRunCount != 0 || !predecessorInterrupted {
		t.Fatalf("Project page = %#v, want zero live and Interrupted Predecessor", projectPage)
	}
	if err := dismiss(t, home, predecessorDir); err != nil {
		t.Fatalf("dismiss recovered Predecessor: %v", err)
	}
	markers, err := liveRuns(t, home)
	if err != nil || len(markers) != 0 {
		t.Fatalf("markers after dismiss = %#v, %v; want none", markers, err)
	}
	stateAfter, err := os.ReadFile(runrecord.Path(predecessorDir))
	if err != nil || string(stateAfter) != string(stateBefore) {
		t.Fatalf("Predecessor state after dismiss = %q, %v; want unchanged", stateAfter, err)
	}
}

func TestReaderShowsCurrentActivityAndInterruptedRun(t *testing.T) {
	runDir := filepath.Join(t.TempDir(), ".syl", "runs", "running-173")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := runrecord.Write(runrecord.Path(runDir), runrecord.State{
		Status: runrecord.Running, Activity: runrecord.Reviewing, Iteration: 2, MaxIterations: 3,
		PID: testDeadPID, Hostname: hostname(t), Kind: runrecord.Implement, TicketRef: "#173",
		StartedAt: time.Now().Add(-time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	writeRunArtifact(t, runDir, "metadata.txt", "Branch: feat/example\n")
	writeRunArtifact(t, runDir, "iteration-01-verdict.txt", "VERDICT: revise\nSUMMARY: Needs work\nFINDINGS:\n")

	page, err := newReader(t, t.TempDir()).ReadRun(runDir)
	if err != nil {
		t.Fatalf("ReadRun() error = %v", err)
	}
	if page.Run.Status != runrecord.ObservedInterrupted || page.Run.Refreshing {
		t.Fatalf("Run = %#v, want interrupted and not refreshing", page.Run)
	}
	if page.Run.Activity != "reviewing" || len(page.Iterations) != 2 || page.Iterations[1].Activity != "reviewing" {
		t.Fatalf("activity iterations = %#v, want current review activity", page.Iterations)
	}
}

func TestReaderGroupsRunActivitySpans(t *testing.T) {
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
	writeActivities(t, runDir, `
{"type":"start","span_id":"span-setup","activity":"preparing","iteration":"","label":"preparing worktree","started_at":"2026-09-20T19:50:00Z"}
{"type":"end","span_id":"span-setup","ended_at":"2026-09-20T19:50:02Z","outcome":"completed"}
{"type":"start","span_id":"span-implement","activity":"implementing","iteration":"1","label":"implementing","started_at":"2026-09-20T19:50:03Z"}
{"type":"end","span_id":"span-implement","ended_at":"2026-09-20T19:50:13Z","outcome":"completed"}
{"type":"start","span_id":"span-gates","parent_span_id":"span-implement","activity":"gating","iteration":"1","label":"running Gates","started_at":"2026-09-20T19:50:05Z"}
{"type":"end","span_id":"span-gates","ended_at":"2026-09-20T19:50:07Z","outcome":"green"}
{"type":"start","span_id":"span-review","activity":"reviewing","iteration":"1","label":"reviewing","started_at":"2026-09-20T19:50:14Z"}
{"type":"end","span_id":"span-review","ended_at":"2026-09-20T19:50:19Z","outcome":"completed"}
{"type":"start","span_id":"span-handoff","activity":"handing-off","iteration":"1","label":"1/2 — writing handoff","started_at":"2026-09-20T19:50:19Z"}
{"type":"end","span_id":"span-handoff","ended_at":"2026-09-20T19:50:20Z","outcome":"no-handoff-written"}
{"type":"start","span_id":"span-handoff-failed","activity":"handing-off","iteration":"1","label":"1/2 — writing handoff","started_at":"2026-09-20T19:50:20Z"}
{"type":"end","span_id":"span-handoff-failed","ended_at":"2026-09-20T19:50:21Z","outcome":"skipped"}
{"type":"start","span_id":"span-commit","activity":"committing","iteration":"1","label":"committing","started_at":"2026-09-20T19:50:21Z"}
{"type":"end","span_id":"span-commit","ended_at":"2026-09-20T19:50:22Z","outcome":"completed"}
{"type":"start","span_id":"span-push","activity":"pushing","iteration":"1","label":"pushing","started_at":"2026-09-20T19:50:22Z"}
{"type":"end","span_id":"span-push","ended_at":"2026-09-20T19:50:23Z","outcome":"completed"}
{"type":"start","span_id":"span-pr","activity":"publishing","iteration":"1","label":"opening PR","started_at":"2026-09-20T19:50:23Z"}
{"type":"end","span_id":"span-pr","ended_at":"2026-09-20T19:50:25Z","outcome":"completed"}
`)

	page, err := newReader(t, t.TempDir()).ReadRun(runDir)
	if err != nil {
		t.Fatalf("ReadRun() error = %v", err)
	}
	if len(page.SetupSpans) != 1 || page.SetupSpans[0].Label != "preparing worktree" {
		t.Fatalf("Setup spans = %#v, want the preparing worktree span", page.SetupSpans)
	}
	if len(page.Iterations) != 1 || len(page.Iterations[0].Spans) != 4 {
		t.Fatalf("iteration spans = %#v, want implementing, reviewing, and two handoff spans in order", page.Iterations)
	}
	implement := page.Iterations[0].Spans[0]
	if implement.ID != "span-implement" || implement.Outcome != readmodel.ActivitySpanOutcomeCompleted || implement.Duration != 10*time.Second {
		t.Fatalf("implement span = %#v, want completed in 10s", implement)
	}
	if len(implement.Children) != 1 || implement.Children[0].ID != "span-gates" ||
		implement.Children[0].Outcome != readmodel.ActivitySpanOutcomeGreen || implement.Children[0].Duration != 2*time.Second {
		t.Fatalf("implement child spans = %#v, want green Gates child in 2s", implement.Children)
	}
	handoff := page.Iterations[0].Spans[2]
	if handoff.ID != "span-handoff" || handoff.Activity != runrecord.HandingOff ||
		handoff.Outcome != readmodel.ActivitySpanOutcomeNoHandoffWritten || handoff.Duration != time.Second {
		t.Fatalf("handoff span = %#v, want its own non-fatal one-second Activity span", handoff)
	}
	failedHandoff := page.Iterations[0].Spans[3]
	if failedHandoff.ID != "span-handoff-failed" || failedHandoff.Outcome != readmodel.ActivitySpanOutcomeSkipped {
		t.Fatalf("failed handoff span = %#v, want a recognized skipped outcome", failedHandoff)
	}
	if page.Iterations[0].Spans[1].ID != "span-review" || page.Iterations[0].Spans[1].Duration != 5*time.Second {
		t.Fatalf("review span = %#v, want second in-order span lasting 5s", page.Iterations[0].Spans[1])
	}
	if len(page.PublicationSpans) != 3 || page.PublicationSpans[0].Label != "committing" ||
		page.PublicationSpans[1].Label != "pushing" || page.PublicationSpans[2].Label != "opening PR" {
		t.Fatalf("Publication spans = %#v, want commit, push, and PR in order", page.PublicationSpans)
	}
}

func TestReaderKeepsStandaloneReviewActivityOutsideIterations(t *testing.T) {
	project := t.TempDir()
	runDir := filepath.Join(project, ".syl", "runs", "standalone-review")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	startedAt := time.Date(2026, time.September, 20, 19, 50, 0, 0, time.UTC)
	endedAt := startedAt.Add(time.Second)
	if err := runrecord.Write(runrecord.Path(runDir), runrecord.State{
		Status: runrecord.Approved, Kind: runrecord.Review, TicketRef: "release", StartedAt: startedAt, EndedAt: &endedAt,
	}); err != nil {
		t.Fatal(err)
	}
	writeActivities(t, runDir, `{"type":"start","span_id":"span-review","activity":"reviewing","iteration":"","label":"reviewing","started_at":"2026-09-20T19:50:00Z"}`+"\n"+
		`{"type":"end","span_id":"span-review","ended_at":"2026-09-20T19:50:01Z","outcome":"completed"}`)

	page, err := newReader(t, t.TempDir()).ReadRun(runDir)
	if err != nil {
		t.Fatalf("ReadRun() error = %v", err)
	}
	if len(page.Iterations) != 0 || len(page.SetupSpans) != 1 || page.SetupSpans[0].ID != "span-review" {
		t.Fatalf("standalone review page = %#v, want its unassigned span outside the iteration timeline", page)
	}
}

func TestReaderDerivesOpenActivitySpanStatusWithoutWritingRunRecord(t *testing.T) {
	for _, test := range []struct {
		name             string
		pid              int
		transcript       bool
		wantStatus       readmodel.ActivitySpanOutcome
		wantInterruption time.Duration
	}{
		{name: "live", pid: testAlivePID, transcript: true, wantStatus: readmodel.ActivitySpanOutcomeRunning},
		{name: "interrupted with transcript", pid: testDeadPID, transcript: true, wantStatus: readmodel.ActivitySpanOutcomeInterrupted, wantInterruption: time.Minute},
		{name: "interrupted without transcript", pid: testDeadPID, wantStatus: readmodel.ActivitySpanOutcomeInterrupted},
	} {
		t.Run(test.name, func(t *testing.T) {
			project := t.TempDir()
			runDir := filepath.Join(project, ".syl", "runs", "open-span")
			if err := os.MkdirAll(filepath.Join(runDir, "spans"), 0o755); err != nil {
				t.Fatal(err)
			}
			startedAt := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Second)
			if err := runrecord.Write(runrecord.Path(runDir), runrecord.State{
				Status: runrecord.Running, Activity: runrecord.Implementing, Iteration: 1, MaxIterations: 1,
				PID: test.pid, Hostname: hostname(t), StartedAt: startedAt,
				Kind: runrecord.Implement, TicketRef: "#173",
			}); err != nil {
				t.Fatal(err)
			}
			transcriptField := ""
			if test.transcript {
				transcriptField = `,"transcript_path":"spans/span-open.transcript"`
				transcriptPath := filepath.Join(runDir, "spans", "span-open.transcript")
				if err := os.WriteFile(transcriptPath, []byte("last output\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				lastWrite := startedAt.Add(time.Minute)
				if err := os.Chtimes(transcriptPath, lastWrite, lastWrite); err != nil {
					t.Fatal(err)
				}
			}
			writeActivities(t, runDir, `{"type":"start","span_id":"span-open","activity":"implementing","iteration":"1","label":"implementing"`+transcriptField+`,"started_at":"`+startedAt.Format(time.RFC3339)+`"}`)
			before, err := testutil.SnapshotFiles(runDir)
			if err != nil {
				t.Fatalf("snapshot Run directory: %v", err)
			}

			page, err := newReader(t, t.TempDir()).ReadRun(runDir)
			if err != nil {
				t.Fatalf("ReadRun() error = %v", err)
			}
			if len(page.Iterations) != 1 || len(page.Iterations[0].Spans) != 1 {
				t.Fatalf("iteration spans = %#v, want one open span", page.Iterations)
			}
			span := page.Iterations[0].Spans[0]
			if span.Outcome != test.wantStatus {
				t.Fatalf("open span outcome = %q, want %q", span.Outcome, test.wantStatus)
			}
			if test.wantStatus == readmodel.ActivitySpanOutcomeInterrupted && span.Duration != test.wantInterruption {
				t.Fatalf("interrupted span duration = %s, want %s", span.Duration, test.wantInterruption)
			}
			if test.wantStatus == readmodel.ActivitySpanOutcomeRunning && span.Duration < time.Minute {
				t.Fatalf("running span duration = %s, want elapsed time from start", span.Duration)
			}
			if after, err := testutil.SnapshotFiles(runDir); err != nil {
				t.Fatalf("snapshot Run directory after ReadRun: %v", err)
			} else if !reflect.DeepEqual(after, before) {
				t.Fatalf("ReadRun() changed Run directory: before %#v, after %#v", before, after)
			}
		})
	}
}

func TestReaderReadsActivitySpanDetailsAndInfersGateAttemptFromActivityOrder(t *testing.T) {
	project := t.TempDir()
	runDir := filepath.Join(project, ".syl", "runs", "span-details")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	startedAt := time.Now().UTC().Truncate(time.Second)
	if err := runrecord.Write(runrecord.Path(runDir), runrecord.State{
		Status: runrecord.Running, Activity: runrecord.Gating, Iteration: 1, MaxIterations: 2,
		PID: testAlivePID, Hostname: hostname(t), StartedAt: startedAt, Kind: runrecord.Implement, TicketRef: "#305",
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "metadata.txt"), []byte("Branch: feat/details\nBranch point: abc123\nWork root: /worktrees/details\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "summary.txt"), []byte("Publication: published\nPull request: https://example.test/pull/305\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeActivities(t, runDir, `
{"type":"start","span_id":"gate-1","activity":"gating","iteration":"1","label":"Gates 1","started_at":"2026-12-06T15:00:00Z"}
{"type":"start","span_id":"gate-2","activity":"gating","iteration":"1","label":"Gates 2","started_at":"2026-12-06T15:00:01Z"}
{"type":"start","span_id":"gate-other-iteration","activity":"gating","iteration":"2","label":"Gates 1","started_at":"2026-12-06T15:00:02Z"}
{"type":"start","span_id":"commit","activity":"committing","iteration":"1","label":"committing","started_at":"2026-12-06T15:00:03Z"}
{"type":"end","span_id":"commit","outcome":"completed","details":"Commit SHA: abc123","ended_at":"2026-12-06T15:00:04Z"}`)

	reader := newReader(t, t.TempDir())
	gate, err := reader.ReadActivitySpan(runDir, "gate-2")
	if err != nil {
		t.Fatalf("ReadActivitySpan(gate-2) error = %v", err)
	}
	if gate.Start.Attempt != 2 || !gate.Live || gate.End != nil {
		t.Fatalf("Gate span details = %#v, want inferred attempt 2 and a live open span", gate)
	}
	if gate.Metadata.Branch != "feat/details" || gate.Metadata.BranchPoint != "abc123" || gate.Metadata.WorkRoot != "/worktrees/details" {
		t.Fatalf("Gate span metadata = %#v, want worktree details", gate.Metadata)
	}
	if gate.Publication.URL != "https://example.test/pull/305" {
		t.Fatalf("Gate span publication = %#v, want the recorded pull request URL", gate.Publication)
	}
	commit, err := reader.ReadActivitySpan(runDir, "commit")
	if err != nil {
		t.Fatalf("ReadActivitySpan(commit) error = %v", err)
	}
	if commit.Live || commit.End == nil || commit.End.Details != "Commit SHA: abc123" {
		t.Fatalf("commit span details = %#v, want its end details and not live", commit)
	}
}

func TestReaderReportsMissingRunAndActivitySpanDetails(t *testing.T) {
	reader := newReader(t, t.TempDir())
	if _, err := reader.ReadActivitySpan(filepath.Join(t.TempDir(), "missing-run"), "span-1"); !errors.Is(err, readmodel.ErrRunNotFound) {
		t.Fatalf("ReadActivitySpan(missing Run) error = %v, want ErrRunNotFound", err)
	}
	runDir := filepath.Join(t.TempDir(), "existing-run")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := runrecord.Write(runrecord.Path(runDir), runrecord.State{
		Status: runrecord.Approved, StartedAt: time.Now().UTC(), Kind: runrecord.Implement,
	}); err != nil {
		t.Fatal(err)
	}
	writeActivities(t, runDir, `{"type":"start","span_id":"known-span","activity":"implementing","label":"implementing","started_at":"2026-12-06T15:00:00Z"}`)
	if _, err := reader.ReadActivitySpan(runDir, "missing-span"); !errors.Is(err, readmodel.ErrActivitySpanNotFound) {
		t.Fatalf("ReadActivitySpan(missing span) error = %v, want ErrActivitySpanNotFound", err)
	}
}

func writeActivities(t *testing.T, runDir, contents string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(runDir, "activities.jsonl"), []byte(strings.TrimSpace(contents)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReaderObservesHostlessRunAsInterruptedOnHistoryAndRunPages(t *testing.T) {
	sylHome := t.TempDir()
	project := t.TempDir()
	if _, err := config.Init(project); err != nil {
		t.Fatal(err)
	}
	writeRegistry(t, sylHome, project)
	runDir := filepath.Join(project, ".syl", "runs", "hostless")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := runrecord.Write(runrecord.Path(runDir), runrecord.State{
		Status: runrecord.Running, Activity: runrecord.Implementing, PID: testDeadPID,
		StartedAt: time.Now().UTC(), Kind: runrecord.Implement, TicketRef: "#174",
	}); err != nil {
		t.Fatal(err)
	}
	writeRunArtifact(t, runDir, "metadata.txt", "Branch: feat/recover-hints\n")

	reader := newReader(t, sylHome)
	runPage, err := reader.ReadRun(runDir)
	if err != nil {
		t.Fatalf("ReadRun() error = %v", err)
	}
	if runPage.Run.Status != runrecord.ObservedInterrupted {
		t.Fatalf("Run page status = %q, want interrupted", runPage.Run.Status)
	}
	if runPage.Run.RecoverCommand != "syl recover #174" {
		t.Fatalf("Run page recover command = %q, want syl recover #174", runPage.Run.RecoverCommand)
	}
	projectPage, err := reader.ReadProject(project)
	if err != nil {
		t.Fatalf("ReadProject() error = %v", err)
	}
	if len(projectPage.Runs) != 1 || projectPage.Runs[0].Status != runrecord.ObservedInterrupted {
		t.Fatalf("Project history = %#v, want one interrupted Run", projectPage.Runs)
	}
}

func TestReaderShowsRecoveryCommandOnlyForRecoverableInterruptedImplementRuns(t *testing.T) {
	project, home := t.TempDir(), t.TempDir()
	base := time.Now().UTC()
	fixtures := []struct {
		name        string
		state       runrecord.State
		metadata    string
		wantCommand string
	}{
		{name: "interrupted implement", state: runrecord.State{Status: runrecord.Running, PID: testDeadPID, Kind: runrecord.Implement, TicketRef: "#210", StartedAt: base}, metadata: "Branch: feat/recover-hints\n", wantCommand: "syl recover #210"},
		{name: "already-recovered", state: runrecord.State{Status: runrecord.Running, PID: testDeadPID, Kind: runrecord.Implement, TicketRef: "#211", StartedAt: base}, metadata: "Branch: feat/recover-hints\n"},
		{name: "interrupted review", state: runrecord.State{Status: runrecord.Running, PID: testDeadPID, Kind: runrecord.Review, TicketRef: "#212", StartedAt: base}, metadata: "Reviewer harness: claude\n"},
		{name: "approved", state: runrecord.State{Status: runrecord.Approved, Kind: runrecord.Implement, TicketRef: "#213", StartedAt: base}, metadata: "Branch: feat/recover-hints\n"},
		{name: "exhausted", state: runrecord.State{Status: runrecord.Exhausted, Kind: runrecord.Implement, TicketRef: "#214", StartedAt: base}, metadata: "Branch: feat/recover-hints\n"},
	}
	writeHistoryRun(t, project, "recovery-for-already-recovered", runrecord.State{
		Status: runrecord.Running, PID: testDeadPID, Kind: runrecord.Implement, TicketRef: "#211", StartedAt: base,
	}, "Predecessor: already-recovered\n", usage.Artifact{})
	for _, fixture := range fixtures {
		runDir := filepath.Join(project, ".syl", "runs", fixture.name)
		writeHistoryRun(t, project, fixture.name, fixture.state, fixture.metadata, usage.Artifact{})
		page, err := newReader(t, home).ReadRun(runDir)
		if err != nil {
			t.Fatalf("ReadRun(%s) error = %v", fixture.name, err)
		}
		if page.Run.RecoverCommand != fixture.wantCommand {
			t.Errorf("ReadRun(%s).RecoverCommand = %q, want %q", fixture.name, page.Run.RecoverCommand, fixture.wantCommand)
		}
	}
	page, err := newReader(t, home).ReadRun(filepath.Join(project, ".syl", "runs", "already-recovered"))
	if err != nil {
		t.Fatal(err)
	}
	if page.Run.RecoveredBy == "" || page.Run.RecoverCommand != "" {
		t.Fatalf("recovered Run = %#v, want recovery link and no command", page.Run)
	}
}

func TestReaderReadsLegacyRunValues(t *testing.T) {
	runDir := filepath.Join(t.TempDir(), ".syl", "runs", "20260920T195033.518469000Z-173")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeRunArtifact(t, runDir, "metadata.txt", "Branch: feat/legacy\nBranch point: abc123\nWork root: /legacy\n")
	writeRunArtifact(t, runDir, "summary.txt", "Iterations: 2\nFinal verdict: approve\nSummary: Legacy summary\nDiff stat:\n old.go | 1 +\n")

	page, err := newReader(t, t.TempDir()).ReadRun(runDir)
	if err != nil {
		t.Fatalf("ReadRun() error = %v", err)
	}
	if page.Run.Status != runrecord.ObservedCompleted || page.Run.TicketRef != "#173" || page.Run.Kind != runrecord.Implement {
		t.Fatalf("legacy Run = %#v, want completed implement Run", page.Run)
	}
	if page.Run.StartedAt.IsZero() || page.Run.EndedAt != nil || page.Run.DurationKnown {
		t.Fatalf("legacy timing = %#v, want timestamp only", page.Run)
	}
}

func writeRunArtifact(t *testing.T, runDir, name, contents string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(runDir, name), []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReaderMemoizesFinalAndLegacyRunsButRefreshesRunningState(t *testing.T) {
	sylHome := t.TempDir()
	project := t.TempDir()
	if _, err := config.Init(project); err != nil {
		t.Fatal(err)
	}
	writeRegistryEntry(t, sylHome, sylhome.RegisteredProject{Path: project})

	finalRun := filepath.Join(project, ".syl", "runs", "20260924T120000.000000000Z-final")
	runningRun := filepath.Join(project, ".syl", "runs", "20260924T110000.000000000Z-running")
	started := time.Date(2026, time.September, 24, 11, 0, 0, 0, time.UTC)
	writeHistoryRun(t, project, filepath.Base(finalRun), runrecord.State{
		Status: runrecord.Approved, Iteration: 1, MaxIterations: 1, StartedAt: started,
		Kind: runrecord.Implement, TicketRef: "#1",
	}, "Branch: final\n", usage.Artifact{Entries: []usage.Entry{{Tracked: true, Metrics: &usage.Metrics{TotalTokens: 10}}}})
	writeHistoryRun(t, project, filepath.Base(runningRun), runrecord.State{
		Status: runrecord.Running, Activity: runrecord.Implementing, PID: testAlivePID, Hostname: hostname(t),
		StartedAt: started, Kind: runrecord.Implement, TicketRef: "#2",
	}, "Branch: running\n", usage.Artifact{Entries: []usage.Entry{{Tracked: true, Metrics: &usage.Metrics{TotalTokens: 20}}}})

	files := &countingFileSystem{}
	reader := newReaderWithFileSystem(t, sylHome, files)
	if _, err := reader.ReadProject(project); err != nil {
		t.Fatal(err)
	}
	if err := usage.WriteArtifact(filepath.Join(runningRun, "usage.json"), usage.Artifact{Entries: []usage.Entry{{Tracked: true, Metrics: &usage.Metrics{TotalTokens: 30}}}}); err != nil {
		t.Fatal(err)
	}
	page, err := reader.ReadProject(project)
	if err != nil {
		t.Fatal(err)
	}
	if files.stateReads != 6 {
		t.Fatalf("run-state reads = %d, want record reads and status observations", files.stateReads)
	}
	if files.usageReads != 3 {
		t.Fatalf("usage reads = %d, want final once and running twice", files.usageReads)
	}
	if page.Runs[1].TotalTokens != 30 {
		t.Fatalf("running Run = %#v, want refreshed usage", page.Runs[1])
	}

	if err := os.WriteFile(runrecord.Path(finalRun), []byte("invalid"), 0o644); err != nil {
		t.Fatal(err)
	}
	page, err = reader.ReadProject(project)
	if err != nil {
		t.Fatal(err)
	}
	final := page.Runs[0]
	if final.Status != runrecord.ObservedApproved || final.TotalTokens != 10 {
		t.Fatalf("memoized final Run = %#v, want original values", final)
	}
}

func TestReaderIndexesRecoveryMetadataLinearly(t *testing.T) {
	const runCount = 12
	project, sylHome := t.TempDir(), t.TempDir()
	if _, err := config.Init(project); err != nil {
		t.Fatal(err)
	}
	writeRegistryEntry(t, sylHome, sylhome.RegisteredProject{Path: project})
	for index := 0; index < runCount; index++ {
		name := fmt.Sprintf("run-%02d", index)
		writeHistoryRun(t, project, name, runrecord.State{Status: runrecord.Approved, Kind: runrecord.Implement},
			"Branch: feature\n", usage.Artifact{})
	}
	files := &countingFileSystem{}
	reader := newReaderWithFileSystem(t, sylHome, files)
	if _, err := reader.ReadProject(project); err != nil {
		t.Fatal(err)
	}
	if files.metadataReads > runCount*2 {
		t.Fatalf("metadata reads = %d for %d Runs, want at most two reads per Run", files.metadataReads, runCount)
	}
}

func TestReaderShowsHistoryForInvalidAndUninitializedProjects(t *testing.T) {
	sylHome := t.TempDir()
	invalidProject := t.TempDir()
	uninitializedProject := t.TempDir()
	if err := os.MkdirAll(filepath.Join(invalidProject, ".syl"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.Path(invalidProject), []byte("invalid = ["), 0o644); err != nil {
		t.Fatal(err)
	}
	writeRegistryEntry(t, sylHome, sylhome.RegisteredProject{Path: invalidProject}, sylhome.RegisteredProject{Path: uninitializedProject})
	for _, project := range []string{invalidProject, uninitializedProject} {
		writeLegacyHistoryRun(t, project, "20260924T120000.000000000Z-1", "Branch: feat/history\n", "Final verdict: approve\n", nil)
	}

	reader := newReader(t, sylHome)
	for _, test := range []struct {
		name   string
		path   string
		health readmodel.Health
	}{
		{name: "invalid", path: invalidProject, health: readmodel.HealthInvalid},
		{name: "uninitialized", path: uninitializedProject, health: readmodel.HealthUninitialized},
	} {
		t.Run(test.name, func(t *testing.T) {
			page, err := reader.ReadProject(test.path)
			if err != nil {
				t.Fatal(err)
			}
			if page.Project.Health != test.health || len(page.Runs) != 1 {
				t.Fatalf("page = %#v, want %s with one Run", page, test.health)
			}
		})
	}
}

func TestReaderCountsLiveRunsForProject(t *testing.T) {
	sylHome := t.TempDir()
	project := t.TempDir()
	otherProject := t.TempDir()
	if _, err := config.Init(project); err != nil {
		t.Fatal(err)
	}
	writeRegistryEntry(t, sylHome, sylhome.RegisteredProject{Path: project})
	host := hostname(t)

	liveRun := createRun(t, project, "live", runrecord.State{
		Status: runrecord.Running, PID: testAlivePID, Hostname: host, StartedAt: time.Now(), Kind: runrecord.Implement,
	}, "/worktrees/live")
	createMarker(t, sylHome, project, liveRun, "#live", testAlivePID, host)

	finishedRun := createRun(t, project, "finished", runrecord.State{
		Status: runrecord.Approved, StartedAt: time.Now(), Kind: runrecord.Implement,
	}, "/worktrees/finished")
	createMarker(t, sylHome, project, finishedRun, "#finished", testDeadPID, host)

	staleRun := createRun(t, project, "stale", runrecord.State{
		Status: runrecord.Running, PID: testDeadPID, Hostname: host, StartedAt: time.Now(), Kind: runrecord.Implement,
	}, "/worktrees/stale")
	createMarker(t, sylHome, project, staleRun, "#stale", testDeadPID, host)

	remoteRun := createRun(t, project, "remote", runrecord.State{
		Status: runrecord.Running, PID: testDeadPID, Hostname: "other-host", StartedAt: time.Now(), Kind: runrecord.Implement,
	}, "/worktrees/remote")
	createMarker(t, sylHome, project, remoteRun, "#remote", testDeadPID, "other-host")

	otherRun := createRun(t, otherProject, "other", runrecord.State{
		Status: runrecord.Running, PID: testAlivePID, Hostname: host, StartedAt: time.Now(), Kind: runrecord.Implement,
	}, "/worktrees/other")
	createMarker(t, sylHome, otherProject, otherRun, "#other", testAlivePID, host)

	missingStateRun := filepath.Join(project, ".syl", "runs", "missing-state")
	if err := os.MkdirAll(missingStateRun, 0o755); err != nil {
		t.Fatal(err)
	}
	createMarker(t, sylHome, project, missingStateRun, "#missing-state", testAlivePID, host)

	page, err := newReader(t, sylHome).ReadProject(project)
	if err != nil {
		t.Fatalf("ReadProject() error = %v", err)
	}
	if page.Project.LiveRunCount != 2 {
		t.Fatalf("LiveRunCount = %d, want live and remote Runs", page.Project.LiveRunCount)
	}
}

func TestReaderHandlesMissingProjectWhenCountingLiveRuns(t *testing.T) {
	sylHome := t.TempDir()
	missingProject := filepath.Join(t.TempDir(), "missing")
	writeRegistryEntry(t, sylHome, sylhome.RegisteredProject{Path: missingProject})

	page, err := newReader(t, sylHome).ReadProject(missingProject)
	if err != nil {
		t.Fatalf("ReadProject() error = %v", err)
	}
	if page.Project.Health != readmodel.HealthMissing || page.Project.LiveRunCount != 0 {
		t.Fatalf("Project = %#v, want missing project with no live Runs", page.Project)
	}
}

func TestOverviewReadsProjectHealthAndLiveRuns(t *testing.T) {
	sylHome := t.TempDir()
	okProject := t.TempDir()
	uninitializedProject := t.TempDir()
	invalidProject := t.TempDir()
	missingProject := filepath.Join(t.TempDir(), "missing")
	if _, err := config.Init(okProject); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(invalidProject, ".syl"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.Path(invalidProject), []byte("invalid = ["), 0o644); err != nil {
		t.Fatal(err)
	}
	writeRegistry(t, sylHome, okProject, uninitializedProject, invalidProject, missingProject)

	awaitingRun := createRun(t, okProject, "awaiting", runrecord.State{
		Status: runrecord.Running, Activity: runrecord.AwaitingAnswer, Iteration: 2, MaxIterations: 3,
		Question: "Which option?", PID: testAlivePID, Hostname: hostname(t),
		StartedAt: time.Date(2026, time.September, 23, 10, 0, 0, 0, time.UTC),
		Kind:      runrecord.Implement, TicketRef: "#181",
	}, "/worktrees/awaiting")
	createMarker(t, sylHome, okProject, awaitingRun, "#181", testAlivePID, hostname(t))

	interruptedRun := createRun(t, okProject, "interrupted", runrecord.State{
		Status: runrecord.Running, Activity: runrecord.Implementing, Iteration: 1, MaxIterations: 3,
		PID: testDeadPID, Hostname: hostname(t), StartedAt: time.Date(2026, time.September, 23, 9, 0, 0, 0, time.UTC),
		Kind: runrecord.Implement, TicketRef: "#182",
	}, "/worktrees/interrupted")
	createMarker(t, sylHome, okProject, interruptedRun, "#182", testDeadPID, hostname(t))

	remoteRun := createRun(t, okProject, "remote", runrecord.State{
		Status: runrecord.Running, Activity: runrecord.Reviewing, Iteration: 2, MaxIterations: 3,
		PID: 1, Hostname: "other-host", StartedAt: time.Date(2026, time.September, 23, 8, 0, 0, 0, time.UTC),
		Kind: runrecord.Implement, TicketRef: "#183",
	}, "/worktrees/remote")
	createMarker(t, sylHome, okProject, remoteRun, "#183", 1, "other-host")

	overview, err := readOverview(t, sylHome)
	if err != nil {
		t.Fatalf("ReadOverview() error = %v", err)
	}
	if len(overview.Projects) != 4 {
		t.Fatalf("Projects = %d, want 4", len(overview.Projects))
	}
	assertProjectHealth(t, overview.Projects, okProject, readmodel.HealthOK)
	assertProjectHealth(t, overview.Projects, uninitializedProject, readmodel.HealthUninitialized)
	assertProjectHealth(t, overview.Projects, invalidProject, readmodel.HealthInvalid)
	assertProjectHealth(t, overview.Projects, missingProject, readmodel.HealthMissing)

	if len(overview.AwaitingAnswer) != 1 || overview.AwaitingAnswer[0].TicketRef != "#181" {
		t.Fatalf("AwaitingAnswer = %#v, want #181 first", overview.AwaitingAnswer)
	}
	awaiting := overview.AwaitingAnswer[0]
	if awaiting.Question != "Which option?" || awaiting.WorkRoot != "/worktrees/awaiting" {
		t.Fatalf("awaiting Run = %#v, want question and work root", awaiting)
	}
	if len(overview.LiveRuns) != 2 {
		t.Fatalf("LiveRuns = %d, want interrupted and remote Runs", len(overview.LiveRuns))
	}
	interrupted := findRun(t, overview.LiveRuns, "#182")
	if interrupted.Status != runrecord.ObservedInterrupted || interrupted.Activity != string(runrecord.Implementing) {
		t.Fatalf("interrupted Run = %#v, want last-seen activity", interrupted)
	}
	remote := findRun(t, overview.LiveRuns, "#183")
	if remote.Status != runrecord.ObservedRunning || remote.Hostname != "other-host" {
		t.Fatalf("remote Run = %#v, want remote host without interruption", remote)
	}
}

func TestOverviewShowsUnknownRunWhenStateCannotBeRead(t *testing.T) {
	sylHome := t.TempDir()
	project := t.TempDir()
	if _, err := config.Init(project); err != nil {
		t.Fatal(err)
	}
	writeRegistry(t, sylHome, project)
	runDir := filepath.Join(project, ".syl", "runs", "unknown")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(runrecord.Path(runDir), []byte("before"), 0o644); err != nil {
		t.Fatal(err)
	}
	createMarker(t, sylHome, project, runDir, "#184", testAlivePID, hostname(t))

	overview, err := readOverview(t, sylHome)
	if err != nil {
		t.Fatalf("ReadOverview() error = %v", err)
	}
	if len(overview.LiveRuns) != 1 || overview.LiveRuns[0].Status != runrecord.ObservedUnknown {
		t.Fatalf("LiveRuns = %#v, want one unknown Run", overview.LiveRuns)
	}
	contents, err := os.ReadFile(runrecord.Path(runDir))
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != "before" {
		t.Fatalf("run-state.json = %q, want unchanged", contents)
	}
}

func TestDismissRemovesOnlyInterruptedMarkerAndLeavesRunUntouched(t *testing.T) {
	sylHome := t.TempDir()
	project := t.TempDir()
	runDir := filepath.Join(project, ".syl", "runs", "interrupted")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	state := runrecord.State{
		Status: runrecord.Running, Activity: runrecord.Implementing, PID: testDeadPID,
		Hostname: hostname(t), StartedAt: time.Now().UTC(), Kind: runrecord.Implement, TicketRef: "#183",
	}
	if err := runrecord.Write(runrecord.Path(runDir), state); err != nil {
		t.Fatal(err)
	}
	beforeState, err := os.ReadFile(runrecord.Path(runDir))
	if err != nil {
		t.Fatal(err)
	}
	createMarker(t, sylHome, project, runDir, state.TicketRef, state.PID, state.Hostname)

	if err := dismiss(t, sylHome, runDir); err != nil {
		t.Fatalf("Dismiss() error = %v", err)
	}
	markers, err := liveRuns(t, sylHome)
	if err != nil {
		t.Fatal(err)
	}
	if len(markers) != 0 {
		t.Fatalf("markers = %#v, want empty", markers)
	}
	afterState, err := os.ReadFile(runrecord.Path(runDir))
	if err != nil {
		t.Fatal(err)
	}
	if string(afterState) != string(beforeState) {
		t.Fatalf("run-state.json changed from %q to %q", beforeState, afterState)
	}
}

func TestDismissRefusesLiveRunAndKeepsMarker(t *testing.T) {
	sylHome := t.TempDir()
	project := t.TempDir()
	runDir := filepath.Join(project, ".syl", "runs", "live")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	state := runrecord.State{
		Status: runrecord.Running, Activity: runrecord.Implementing, PID: testAlivePID,
		Hostname: hostname(t), StartedAt: time.Now().UTC(), Kind: runrecord.Implement, TicketRef: "#183",
	}
	if err := runrecord.Write(runrecord.Path(runDir), state); err != nil {
		t.Fatal(err)
	}
	createMarker(t, sylHome, project, runDir, state.TicketRef, state.PID, state.Hostname)

	if err := dismiss(t, sylHome, runDir); !errors.Is(err, readmodel.ErrRunNotInterrupted) {
		t.Fatalf("Dismiss() error = %v, want ErrRunNotInterrupted", err)
	}
	markers, err := liveRuns(t, sylHome)
	if err != nil {
		t.Fatal(err)
	}
	if len(markers) != 1 {
		t.Fatalf("markers = %#v, want live marker preserved", markers)
	}
}

func TestForgetDelegatesToRegistry(t *testing.T) {
	sylHome := t.TempDir()
	project := t.TempDir()
	writeRegistry(t, sylHome, project)

	if err := openSylHome(t, sylHome).ForgetProject(project); err != nil {
		t.Fatalf("Forget() error = %v", err)
	}
	entries, err := openSylHome(t, sylHome).Projects()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("registry entries = %#v, want empty", entries)
	}
}

func TestDismissReportsInvalidAndUnknownRuns(t *testing.T) {
	sylHome := t.TempDir()
	if err := dismiss(t, sylHome, " "); err == nil {
		t.Fatal("Dismiss() with blank Run directory succeeded")
	}
	if err := dismiss(t, sylHome, filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("Dismiss() with missing Run directory succeeded")
	}
	runDir := t.TempDir()
	if err := dismiss(t, sylHome, runDir); !errors.Is(err, readmodel.ErrRunMarkerNotFound) {
		t.Fatalf("Dismiss() error = %v, want ErrRunMarkerNotFound", err)
	}
}

func TestDismissRefusesUnreadableRunState(t *testing.T) {
	sylHome := t.TempDir()
	project := t.TempDir()
	runDir := filepath.Join(project, ".syl", "runs", "corrupt")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(runrecord.Path(runDir), []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	createMarker(t, sylHome, project, runDir, "#183", testDeadPID, hostname(t))

	if err := dismiss(t, sylHome, runDir); err == nil || !strings.Contains(err.Error(), "read Run state") {
		t.Fatalf("Dismiss() error = %v, want Run state read failure", err)
	}
}

func TestDismissRefusesEveryObservedStatusExceptInterrupted(t *testing.T) {
	for _, test := range []struct {
		name          string
		status        runrecord.Status
		pid           int
		markerHost    string
		legacySummary bool
	}{
		{name: "running", status: runrecord.Running, pid: testAlivePID},
		{name: "remote running", status: runrecord.Running, pid: testDeadPID, markerHost: "remote-host"},
		{name: "approved", status: runrecord.Approved},
		{name: "exhausted", status: runrecord.Exhausted},
		{name: "failed", status: runrecord.Failed},
		{name: "cancelled", status: runrecord.Cancelled},
		{name: "completed", legacySummary: true},
		{name: "unknown"},
	} {
		t.Run(test.name, func(t *testing.T) {
			sylHome := t.TempDir()
			project := t.TempDir()
			runDir := filepath.Join(project, ".syl", "runs", test.name)
			if err := os.MkdirAll(runDir, 0o755); err != nil {
				t.Fatal(err)
			}
			pid := test.pid
			if pid == 0 {
				pid = testDeadPID
			}
			host := test.markerHost
			if host == "" {
				host = hostname(t)
			}
			if test.status != "" {
				state := runrecord.State{
					Status: test.status, Activity: runrecord.Implementing, PID: pid,
					Hostname: hostname(t), StartedAt: time.Now().UTC(), Kind: runrecord.Implement,
				}
				if err := runrecord.Write(runrecord.Path(runDir), state); err != nil {
					t.Fatal(err)
				}
			}
			if test.legacySummary {
				if err := os.WriteFile(filepath.Join(runDir, "summary.txt"), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			createMarker(t, sylHome, project, runDir, "#183", pid, host)

			err := dismiss(t, sylHome, runDir)
			if err == nil {
				t.Fatal("Dismiss() succeeded for a non-interrupted Run")
			}
			if test.status != "" && !errors.Is(err, readmodel.ErrRunNotInterrupted) {
				t.Fatalf("Dismiss() error = %v, want ErrRunNotInterrupted", err)
			}
			if test.status == "" && !strings.Contains(err.Error(), "read Run state") {
				t.Fatalf("Dismiss() error = %v, want Run state read failure", err)
			}
			markers, err := liveRuns(t, sylHome)
			if err != nil {
				t.Fatal(err)
			}
			if len(markers) != 1 {
				t.Fatalf("markers = %#v, want marker preserved", markers)
			}
		})
	}
}

func writeRegistry(t *testing.T, sylHome string, paths ...string) {
	t.Helper()
	entries := make([]sylhome.RegisteredProject, 0, len(paths))
	for _, path := range paths {
		entries = append(entries, sylhome.RegisteredProject{Path: path})
	}
	contents, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sylHome, "projects.json"), contents, 0o644); err != nil {
		t.Fatal(err)
	}
}

func createRun(t *testing.T, project, name string, state runrecord.State, workRoot string) string {
	t.Helper()
	runDir := filepath.Join(project, ".syl", "runs", name)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := runrecord.Write(runrecord.Path(runDir), state); err != nil {
		t.Fatal(err)
	}
	contents := strings.Join([]string{
		"Work root: " + workRoot,
	}, "\n")
	if err := os.WriteFile(filepath.Join(runDir, "metadata.txt"), []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
	return runDir
}

func createMarker(t *testing.T, sylHome, project, runDir, ticket string, pid int, host string) {
	t.Helper()
	dir := openSylHome(t, sylHome)
	marker, err := dir.MarkLive(sylhome.LiveRun{
		ProjectPath: project,
		RunDir:      runDir,
		TicketRef:   ticket,
		Host:        host,
		PID:         pid,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = marker.Unmark() })
}

func writeRegistryEntry(t *testing.T, sylHome string, entries ...sylhome.RegisteredProject) {
	t.Helper()
	contents, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sylHome, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sylHome, "projects.json"), contents, 0o644); err != nil {
		t.Fatal(err)
	}
}

func openSylHome(t *testing.T, path string) sylhome.Dir {
	t.Helper()
	dir, err := sylhome.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func newReader(t *testing.T, path string) *readmodel.Reader {
	t.Helper()
	return readmodel.NewReaderWithProcessLiveness(openSylHome(t, path), testProcessAlive, nil)
}

func newReaderWithFileSystem(t *testing.T, path string, files readmodel.FileSystem) *readmodel.Reader {
	t.Helper()
	return readmodel.NewReaderWithFileSystemAndProcessLiveness(
		openSylHome(t, path), files, testProcessAlive, nil,
	)
}

func readOverview(t *testing.T, path string) (readmodel.Overview, error) {
	t.Helper()
	return readmodel.NewReaderWithProcessLiveness(openSylHome(t, path), testProcessAlive, nil).ReadOverview()
}

func dismiss(t *testing.T, path, runDir string) error {
	t.Helper()
	return readmodel.DismissWithProcessLiveness(openSylHome(t, path), runDir, testProcessAlive)
}

func liveRuns(t *testing.T, path string) ([]sylhome.LiveRun, error) {
	t.Helper()
	return openSylHome(t, path).LiveRuns()
}

func writeHistoryRun(t *testing.T, project, name string, state runrecord.State, metadata string, artifact usage.Artifact) {
	t.Helper()
	runDir := filepath.Join(project, ".syl", "runs", name)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := runrecord.Write(runrecord.Path(runDir), state); err != nil {
		t.Fatal(err)
	}
	if metadata != "" {
		if err := os.WriteFile(filepath.Join(runDir, "metadata.txt"), []byte(metadata), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := usage.WriteArtifact(filepath.Join(runDir, "usage.json"), artifact); err != nil {
		t.Fatal(err)
	}
}

func writeLegacyHistoryRun(t *testing.T, project, name, metadata, summary string, usageContents []byte) {
	t.Helper()
	runDir := filepath.Join(project, ".syl", "runs", name)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if metadata != "" {
		if err := os.WriteFile(filepath.Join(runDir, "metadata.txt"), []byte(metadata), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if summary != "" {
		if err := os.WriteFile(filepath.Join(runDir, "summary.txt"), []byte(summary), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if usageContents != nil {
		if err := os.WriteFile(filepath.Join(runDir, "usage.json"), usageContents, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

type countingFileSystem struct {
	stateReads    int
	usageReads    int
	metadataReads int
}

func (files *countingFileSystem) ReadDir(name string) ([]os.DirEntry, error) {
	return os.ReadDir(name)
}

func (files *countingFileSystem) ReadFile(name string) ([]byte, error) {
	if filepath.Base(name) == "metadata.txt" {
		files.metadataReads++
	}
	if filepath.Base(name) == "run-state.json" {
		files.stateReads++
	}
	if filepath.Base(name) == "usage.json" {
		files.usageReads++
	}
	return os.ReadFile(name)
}

func (files *countingFileSystem) Stat(name string) (os.FileInfo, error) {
	return os.Stat(name)
}

func (files *countingFileSystem) EvalSymlinks(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}

func assertProjectHealth(t *testing.T, projects []readmodel.Project, path string, want readmodel.Health) {
	t.Helper()
	for _, project := range projects {
		if project.Path == path {
			if project.Health != want {
				t.Fatalf("Project %q health = %q, want %q", path, project.Health, want)
			}
			return
		}
	}
	t.Fatalf("Project %q not found in %#v", path, projects)
}

func findRun(t *testing.T, runs []readmodel.Run, ticket string) readmodel.Run {
	t.Helper()
	for _, run := range runs {
		if run.TicketRef == ticket {
			return run
		}
	}
	t.Fatalf("Run %q not found in %#v", ticket, runs)
	return readmodel.Run{}
}

func hostname(t *testing.T) string {
	t.Helper()
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	return host
}
