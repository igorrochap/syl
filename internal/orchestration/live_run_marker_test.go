package orchestration

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/harness"
	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/sylhome"
	"github.com/igorrochap/syl/internal/tracker"
)

func TestRunImplementCreatesAndRemovesLiveRunMarker(t *testing.T) {
	root := t.TempDir()
	sylHome := t.TempDir()
	var duringRun []sylhome.LiveRun
	observeMarker := func() {
		pointers, err := testSylHome(t, sylHome).LiveRuns()
		if err != nil {
			t.Fatalf("List() during implement: %v", err)
		}
		duringRun = append(duringRun, pointers...)
	}
	implementer := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "implement-1"},
			{Type: harness.EventAssistantText, Text: "implemented"},
		}},
		runHooks: []func(harness.Request){func(harness.Request) { observeMarker() }},
	}
	reviewer := &scriptedConversationAdapter{runs: [][]harness.Event{{
		{Type: harness.EventSession, SessionID: "review-1"},
		{Type: harness.EventAssistantText, Text: conversationTestVerdict},
	}}}

	err := RunImplement(context.Background(), ImplementOptions{
		OriginRoot: root,
		WorkRoot:   root,
		OpenRun:    NewDiskRunOpener(root, testSylHome(t, sylHome), io.Discard),
		ProjectConfig: config.Config{
			Roles: config.RolesConfig{
				Implement: config.RoleConfig{Harness: config.HarnessCodex},
				Review:    config.RoleConfig{Harness: config.HarnessClaude},
			},
			Loop: config.LoopConfig{MaxIterations: 1},
		},
		IssueTracker: branchSetupTracker{},
		Ticket:       tracker.Ticket{Number: 181},
		Implementer:  implementer,
		Reviewer:     reviewer,
		Git:          &implementRunGit{},
		OriginGit:    &implementRunGit{},
		Input:        strings.NewReader(""),
		Output:       io.Discard,
	})
	if err != nil {
		t.Fatalf("RunImplement() error = %v", err)
	}
	if len(duringRun) != 1 {
		t.Fatalf("markers during implement = %#v, want exactly one", duringRun)
	}
	if duringRun[0].ProjectPath != resolvedPath(t, root) {
		t.Fatalf("marker project path = %q, want %q", duringRun[0].ProjectPath, resolvedPath(t, root))
	}
	if duringRun[0].RunDir == "" || filepath.Base(duringRun[0].RunDir) == "" {
		t.Fatalf("marker run directory = %q, want a Run directory", duringRun[0].RunDir)
	}
	if duringRun[0].TicketRef != "#181" {
		t.Fatalf("marker ticket reference = %q, want #181", duringRun[0].TicketRef)
	}
	afterRun, err := testSylHome(t, sylHome).LiveRuns()
	if err != nil {
		t.Fatalf("List() after implement: %v", err)
	}
	if len(afterRun) != 0 {
		t.Fatalf("markers after implement = %#v, want none", afterRun)
	}
}

func TestOpeningRecoveryRemovesPredecessorLiveRunMarker(t *testing.T) {
	root, home := t.TempDir(), testSylHome(t, t.TempDir())
	predecessorID := "20261209T190000.000000000Z-345"
	predecessorDir := runrecord.RunDirectory(root, predecessorID)
	if err := os.MkdirAll(predecessorDir, 0o755); err != nil {
		t.Fatal(err)
	}
	predecessorState := runrecord.State{Status: runrecord.Running, PID: 123, Hostname: "old-host", Kind: runrecord.Implement}
	if err := runrecord.Write(runrecord.Path(predecessorDir), predecessorState); err != nil {
		t.Fatal(err)
	}
	stateBefore, err := os.ReadFile(runrecord.Path(predecessorDir))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := home.MarkLive(sylhome.LiveRun{ProjectPath: root, RunDir: predecessorDir, Host: "old-host"}); err != nil {
		t.Fatal(err)
	}

	opened, err := NewDiskRunOpener(root, home, io.Discard)(RunSpec{
		Kind: runrecord.Implement, Branch: "feat/recovery", BranchPoint: "base", WorkRoot: root,
		Predecessor: predecessorID,
	})
	if err != nil {
		t.Fatalf("open Recovery: %v", err)
	}
	diskRecorder := opened.(*diskRunRecorder)
	if err := diskRecorder.WriteSummary(implementSummary{}); err != nil {
		t.Fatalf("write Recovery summary: %v", err)
	}
	summary, err := os.ReadFile(filepath.Join(diskRecorder.dir, "summary.txt"))
	if err != nil || !strings.Contains(string(summary), "Recovery of: "+predecessorID) {
		t.Fatalf("Recovery summary = %q, %v; want predecessor %s", summary, err, predecessorID)
	}
	markers, err := home.LiveRuns()
	if err != nil {
		t.Fatal(err)
	}
	if len(markers) != 1 || resolvedPath(t, markers[0].RunDir) != resolvedPath(t, diskRecorder.dir) {
		t.Fatalf("Live-run markers after Recovery = %#v, want only the Recovery marker", markers)
	}
	stateAfter, err := os.ReadFile(runrecord.Path(predecessorDir))
	if err != nil {
		t.Fatal(err)
	}
	if string(stateAfter) != string(stateBefore) {
		t.Fatalf("Predecessor state changed: before %q, after %q", stateBefore, stateAfter)
	}
}

func TestRunReviewCreatesAndRemovesLiveRunMarker(t *testing.T) {
	root := t.TempDir()
	sylHome := t.TempDir()
	git := &reviewDiffGit{responses: map[string]reviewDiffResponse{
		"rev-parse HEAD":                          {output: "branch-point\n"},
		"diff branch-point":                       {output: "diff --git a/change.txt b/change.txt\n+reviewed\n"},
		"ls-files --others --exclude-standard -z": {},
	}}
	var duringRun []sylhome.LiveRun
	adapter := &capturingReviewAdapter{runHook: func() {
		pointers, err := testSylHome(t, sylHome).LiveRuns()
		if err != nil {
			t.Fatalf("List() during review: %v", err)
		}
		duringRun = pointers
	}}

	err := RunReview(context.Background(), ReviewOptions{
		OriginRoot: root,
		WorkRoot:   root,
		OpenRun:    NewDiskRunOpener(root, testSylHome(t, sylHome), io.Discard),
		Git:        git,
		Input:      strings.NewReader(""),
		Output:     io.Discard,
		ProjectConfig: config.Config{
			Roles: config.RolesConfig{Review: config.RoleConfig{Harness: config.HarnessClaude}},
		},
		Adapter: adapter,
	})
	if err != nil {
		t.Fatalf("RunReview() error = %v", err)
	}
	if len(duringRun) != 1 || duringRun[0].TicketRef != "" {
		t.Fatalf("markers during standalone review = %#v, want one unticketed marker", duringRun)
	}
	afterRun, err := testSylHome(t, sylHome).LiveRuns()
	if err != nil {
		t.Fatalf("List() after review: %v", err)
	}
	if len(afterRun) != 0 {
		t.Fatalf("markers after review = %#v, want none", afterRun)
	}
}

func TestRunContinuesWhenLiveRunMarkerWriteFails(t *testing.T) {
	root := t.TempDir()
	sylHome := t.TempDir()
	activePath := filepath.Join(sylHome, "active")
	if err := os.WriteFile(activePath, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	err := RunImplement(context.Background(), ImplementOptions{
		OriginRoot: root,
		WorkRoot:   root,
		OpenRun:    NewDiskRunOpener(root, testSylHome(t, sylHome), &output),
		ProjectConfig: config.Config{
			Roles: config.RolesConfig{
				Implement: config.RoleConfig{Harness: config.HarnessCodex},
				Review:    config.RoleConfig{Harness: config.HarnessClaude},
			},
			Loop: config.LoopConfig{MaxIterations: 1},
		},
		IssueTracker: branchSetupTracker{},
		Ticket:       tracker.Ticket{Number: 181},
		Implementer:  &capturingImplementAdapter{response: "implemented"},
		Reviewer:     &capturingImplementAdapter{response: conversationTestVerdict},
		Git:          &implementRunGit{},
		OriginGit:    &implementRunGit{},
		Input:        strings.NewReader(""),
		Output:       &output,
	})
	if err != nil {
		t.Fatalf("RunImplement() error = %v, want normal completion", err)
	}
	if !strings.Contains(output.String(), "warning: create live-run marker") {
		t.Fatalf("output = %q, want marker-write warning", output.String())
	}
}

func resolvedPath(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("resolve path %q: %v", path, err)
	}
	return filepath.Clean(resolved)
}
