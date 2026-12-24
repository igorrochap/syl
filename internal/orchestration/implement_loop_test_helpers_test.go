package orchestration

import (
	"context"
	"io"
	"testing"

	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/harness"
	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/tracker"
	"github.com/igorrochap/syl/internal/ui"
	"github.com/igorrochap/syl/internal/verdict"
)

// implementLoopTestCase keeps the existing integration fixtures compact while
// driving every workflow assertion through RunImplement.
type implementLoopTestCase struct {
	claudeConfigDir      string
	git                  GitRunner
	workRoot             string
	implementer          harness.Adapter
	reviewer             harness.Adapter
	projectConfig        config.Config
	ticket               tracker.Ticket
	branchPoint          string
	worktreeArtifactRoot string
	recorder             RunRecorder
	questions            *QuestionHandler
	runState             *runStateTracker
	output               io.Writer
	transcript           *ui.CompactTranscript
	additionalContext    string
	reviewContext        string
	verbose              bool
	raw                  bool
	clock                ui.Clock
	allowEmptyDiff       bool
	gateRunner           GateRunner
	recovery             *RecoveryOptions
}

type implementLoopTestTracker struct{}

func (implementLoopTestTracker) Resolve(context.Context, string) (tracker.Ticket, error) {
	return tracker.Ticket{}, nil
}

func (implementLoopTestTracker) List(context.Context) ([]tracker.Ticket, error) {
	return nil, nil
}

func (implementLoopTestTracker) UpdateStatus(context.Context, int, string) error { return nil }

func (implementLoopTestTracker) AddComment(context.Context, int, string) error { return nil }

func (implementLoopTestTracker) Create(context.Context, string, string) (tracker.Ticket, error) {
	return tracker.Ticket{}, nil
}

func (implementLoopTestTracker) CreatePullRequest(context.Context, tracker.PullRequest) (string, error) {
	return "https://example.test/pull/1", nil
}

func (implementLoopTestTracker) CreatePullRequestCommand(tracker.PullRequest) []string { return nil }

type implementLoopTestGit struct {
	GitRunner
	branchPoint string
}

func (git implementLoopTestGit) Run(ctx context.Context, args ...string) (string, error) {
	if len(args) > 0 && args[0] == "push" {
		return "", nil
	}
	if len(args) > 0 && args[0] == "status" {
		return "", nil
	}
	if len(args) > 0 && args[0] == "diff" && containsGitArgument(args, git.branchPoint) {
		output, err := git.GitRunner.Run(ctx, args...)
		if err != nil || output != "" {
			return output, err
		}
		return "diff --git a/test-change b/test-change\n+change\n", nil
	}
	return git.GitRunner.Run(ctx, args...)
}

func containsGitArgument(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

type implementLoopTestOriginGit struct{ GitRunner }

func (git implementLoopTestOriginGit) Run(ctx context.Context, args ...string) (string, error) {
	if len(args) == 3 && args[0] == "switch" && args[1] == "-c" {
		return "", nil
	}
	return git.GitRunner.Run(ctx, args...)
}

type implementLoopTestRecorder struct {
	RunRecorder
	stateRecorder *memoryRunRecorder
	summary       implementSummary
}

func (recorder *implementLoopTestRecorder) RecordState(state runrecord.State) {
	recorder.RunRecorder.RecordState(state)
	if recorder.stateRecorder != nil {
		recorder.stateRecorder.RecordState(state)
	}
}

func (recorder *implementLoopTestRecorder) WriteSummary(summary implementSummary) error {
	recorder.summary = summary
	return recorder.RunRecorder.WriteSummary(summary)
}

func runImplementForTest(ctx context.Context, t *testing.T, test implementLoopTestCase) (int, verdict.Verdict, error) {
	t.Helper()
	workRoot := test.workRoot
	if workRoot == "" {
		workRoot = t.TempDir()
	}
	baseRecorder := test.recorder
	if baseRecorder == nil {
		baseRecorder = newMemoryRunRecorder()
	}
	output := test.output
	if output == nil {
		output = io.Discard
	}
	git := test.git
	if git == nil {
		git = staticImplementGit{branchPoint: test.branchPoint}
	}
	git = implementLoopTestGit{GitRunner: git, branchPoint: test.branchPoint}
	recovery := test.recovery
	if recovery != nil {
		recoveryOptions := *recovery
		if recoveryOptions.BranchPoint == "" {
			recoveryOptions.BranchPoint = test.branchPoint
		}
		if recoveryOptions.Branch == "" {
			recoveryOptions.Branch = "fix/test"
		}
		recovery = &recoveryOptions
	}
	var stateRecorder *memoryRunRecorder
	if test.runState != nil {
		stateRecorder, _ = test.runState.recorder.(*memoryRunRecorder)
	}
	runRecorder := &implementLoopTestRecorder{RunRecorder: baseRecorder, stateRecorder: stateRecorder}
	options := ImplementOptions{
		ClaudeConfigDir: test.claudeConfigDir,
		OriginRoot:      workRoot, WorkRoot: workRoot,
		OpenRun:       func(RunSpec) (RunRecorder, error) { return runRecorder, nil },
		ProjectConfig: test.projectConfig, IssueTracker: implementLoopTestTracker{}, Ticket: test.ticket,
		Implementer: test.implementer, Reviewer: test.reviewer, Git: git,
		OriginGit: implementLoopTestOriginGit{GitRunner: git},
		Input:     inputForImplementLoopTest(test.questions), Output: output,
		Context: test.additionalContext, ReviewContext: test.reviewContext,
		Verbose: test.verbose, Raw: test.raw, Clock: test.clock, CompactTranscript: test.transcript,
		PublishOnApprove: test.allowEmptyDiff, GateRunner: test.gateRunner, Recovery: recovery,
	}
	if test.worktreeArtifactRoot != "" {
		options.ProvisionedWorktree = &Worktree{Path: test.worktreeArtifactRoot, Branch: "fix/test"}
		options.WorktreeSetup = "true"
	}
	err := RunImplement(ctx, options)
	return runRecorder.summary.iterations, runRecorder.summary.final, err
}

func inputForImplementLoopTest(questions *QuestionHandler) io.Reader {
	if questions == nil || questions.input == nil {
		return nil
	}
	return questions.input
}
