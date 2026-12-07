package orchestration

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/igorrochap/syl/internal/runrecord"
)

func TestRunWorktreeSetupExecutesInWorktreeAndStreamsOutput(t *testing.T) {
	worktreePath := t.TempDir()
	var stdout, stderr strings.Builder

	err := RunWorktreeSetup(
		context.Background(),
		"printf setup-stdout; printf setup-stderr >&2; touch setup-marker",
		worktreePath,
		&stdout,
		&stderr,
	)
	if err != nil {
		t.Fatalf("RunWorktreeSetup() error = %v", err)
	}
	if got := stdout.String(); got != "setup-stdout" {
		t.Fatalf("stdout = %q, want live command stdout", got)
	}
	if got := stderr.String(); got != "setup-stderr" {
		t.Fatalf("stderr = %q, want live command stderr", got)
	}
	if _, err := os.Stat(filepath.Join(worktreePath, "setup-marker")); err != nil {
		t.Fatalf("setup marker: %v", err)
	}
}

func TestRunImplementRecordsWorktreeSetupOutput(t *testing.T) {
	workRoot := t.TempDir()
	git := &publishingTestGit{branchPoint: "base"}
	recorder := newMemoryRunRecorder()
	options := approvedPublicationOptions(t, git, &recordingPullRequestTracker{}, recorder, io.Discard)
	options.WorkRoot = workRoot
	options.WorktreeSetup = "printf setup-stdout; printf setup-stderr >&2"

	preparation, output, err := prepareImplementWorktree(context.Background(), options)
	if err != nil {
		t.Fatalf("prepareImplementWorktree() error = %v", err)
	}
	_, err = initializePreparedImplementRun(options, implementSetup{
		git: git, branch: "feat/setup", branchPoint: "base", worktreePath: workRoot,
	}, preparation, output)
	if err != nil {
		t.Fatalf("initializePreparedImplementRun() error = %v", err)
	}
	want := "setup-stdout\n[stderr]\nsetup-stderr"
	if got := recorder.files[runrecord.WorktreeSetupOutputFile]; got != want {
		t.Fatalf("recorded worktree setup output = %q, want %q", got, want)
	}
}

func TestPrepareImplementWorktreeDiscardsUnsetStreams(t *testing.T) {
	preparation, output, err := prepareImplementWorktree(context.Background(), ImplementOptions{
		Raw: true, WorkRoot: t.TempDir(),
		WorktreeSetup: "printf setup-stdout; printf setup-stderr >&2",
	})
	if err != nil {
		t.Fatalf("prepareImplementWorktree() error = %v", err)
	}
	if preparation.startedAt.IsZero() || string(output) != "setup-stdout\n[stderr]\nsetup-stderr" {
		t.Fatalf("preparation/output = %#v/%q, want setup output captured with nil streams", preparation, output)
	}
}

func TestPrepareImplementWorktreeReturnsSpanStartWriteFailure(t *testing.T) {
	wantErr := errors.New("terminal write failed")
	_, _, err := prepareImplementWorktree(context.Background(), ImplementOptions{
		Output: worktreeSetupErrorWriter{err: wantErr}, WorkRoot: t.TempDir(), WorktreeSetup: "true",
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("prepareImplementWorktree() error = %v, want terminal write failure", err)
	}
}

func TestInitializePreparedImplementRunReportsSetupOutputWriteFailure(t *testing.T) {
	wantErr := errors.New("setup output write failed")
	git := &publishingTestGit{branchPoint: "base"}
	baseRecorder := newMemoryRunRecorder()
	failingRecorder := &setupOutputFailureRecorder{memoryRunRecorder: baseRecorder, err: wantErr}
	options := approvedPublicationOptions(t, git, &recordingPullRequestTracker{}, baseRecorder, io.Discard)
	options.OpenRun = func(RunSpec) (RunRecorder, error) { return failingRecorder, nil }
	_, err := initializePreparedImplementRun(options, implementSetup{
		git: git, branch: "feat/setup", branchPoint: "base", worktreePath: options.WorkRoot,
	}, activitySpanTiming{}, []byte("captured output"))
	if !errors.Is(err, wantErr) || !strings.Contains(err.Error(), "record worktree setup output") {
		t.Fatalf("initializePreparedImplementRun() error = %v, want wrapped setup output error", err)
	}
}

func TestMergeSetupCommandOutputHandlesEmptyStreamsAndExistingNewline(t *testing.T) {
	for _, test := range []struct {
		name   string
		stdout []byte
		stderr []byte
		want   string
	}{
		{name: "stdout only", stdout: []byte("stdout\n"), want: "stdout\n"},
		{name: "stderr only", stderr: []byte("stderr"), want: "[stderr]\nstderr"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := string(mergeSetupCommandOutput(test.stdout, test.stderr)); got != test.want {
				t.Fatalf("mergeSetupCommandOutput() = %q, want %q", got, test.want)
			}
		})
	}
}

type worktreeSetupErrorWriter struct{ err error }

func (writer worktreeSetupErrorWriter) Write([]byte) (int, error) { return 0, writer.err }

type setupOutputFailureRecorder struct {
	*memoryRunRecorder
	err error
}

func (recorder *setupOutputFailureRecorder) RecordWorktreeSetupOutput([]byte) error {
	return recorder.err
}

func TestRunWorktreeSetupReturnsCommandFailure(t *testing.T) {
	var stderr strings.Builder

	err := RunWorktreeSetup(
		context.Background(),
		"printf setup-failed >&2; exit 17",
		t.TempDir(),
		nil,
		&stderr,
	)
	if err == nil || !strings.Contains(err.Error(), "run worktree setup") {
		t.Fatalf("RunWorktreeSetup() error = %v, want command failure", err)
	}
	if got := stderr.String(); got != "setup-failed" {
		t.Fatalf("stderr = %q, want failure output", got)
	}
}

func TestRunWorktreeSetupHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	worktreePath := t.TempDir()
	startedPath := filepath.Join(worktreePath, "setup-started")

	result := make(chan error, 1)
	go func() {
		result <- RunWorktreeSetup(ctx, "touch setup-started; sleep 30", worktreePath, nil, nil)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(startedPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("setup process did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()

	select {
	case err := <-result:
		if err == nil || !strings.Contains(err.Error(), "run worktree setup") {
			t.Fatalf("RunWorktreeSetup() error = %v, want cancellation failure", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("RunWorktreeSetup() did not stop after cancellation")
	}
}
