package orchestration

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/igorrochap/syl/internal/evidence"
	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/tracker"
	"github.com/igorrochap/syl/internal/verdict"
)

func TestCommitActivityRecordsFailureToBuildConventionalCommitMessage(t *testing.T) {
	git := &publishingTestGit{branchPoint: "base", changed: true}
	recorder := newMemoryRunRecorder()
	state := newRunStateTracker(recorder, newRunState(RunSpec{Kind: runrecord.Implement}))
	spans := newActivitySpanContext(ImplementOptions{Output: io.Discard, Raw: true}, state, 1)
	_, _, err := commitApprovedImplementationWithActivity(context.Background(), ImplementOptions{
		Ticket: tracker.Ticket{Number: 305, Title: "Span panels"}, Output: io.Discard, Raw: true,
	}, implementSetup{git: git, branch: "missing-type", branchPoint: "base"}, spans)
	if err == nil || !strings.Contains(err.Error(), "has no conventional type") {
		t.Fatalf("commitApprovedImplementationWithActivity() error = %v, want conventional branch error", err)
	}
	assertActivitySpanDetails(t, recorder.activities, "approved — committing", "")
}

func TestPublicationRecoveryPredicates(t *testing.T) {
	if isPublicationRecovery(nil) {
		t.Fatal("isPublicationRecovery(nil) = true")
	}
	if isPublicationRecovery(&RecoveryOptions{Activity: runrecord.Reviewing}) {
		t.Fatal("isPublicationRecovery(reviewing) = true")
	}
	for _, activity := range []runrecord.Activity{runrecord.Committing, runrecord.Pushing, runrecord.Publishing} {
		if !isPublicationRecovery(&RecoveryOptions{Activity: activity}) {
			t.Errorf("isPublicationRecovery(%q) = false", activity)
		}
	}
	if _, ok := ApprovedPublicationVerdict(runrecord.Record{}); ok {
		t.Fatal("ApprovedPublicationVerdict() accepted an empty Predecessor")
	}
}

func TestLoadPublicationGateVerificationReadsLatestAttempt(t *testing.T) {
	directory := t.TempDir()
	outputName := runrecord.GateAttemptOutputFilename(2, 3)
	output := "QUALITY GATE\n" +
		"  format        PASS\n" +
		"  vet           PASS\n" +
		"  style         PASS\n" +
		"  complexity    PASS\n" +
		"  coverage      PASS\n" +
		"  tests         PASS\n" +
		"  architecture  PASS\n"
	if err := os.WriteFile(filepath.Join(directory, outputName), []byte(output), 0o600); err != nil {
		t.Fatal(err)
	}
	record := runrecord.Record{
		Directory: directory,
		Artifacts: []runrecord.Artifact{
			{Kind: runrecord.GateAttemptFile, Iteration: 2, Attempt: 1},
			{Kind: runrecord.GateAttemptFile, Iteration: 2, Attempt: 3},
			{Kind: runrecord.GateOutput, Iteration: 2, Attempt: 3, Name: outputName},
		},
	}
	verification := LoadPublicationGateVerification(record, 2)
	if !verification.Ran || !verification.ResultsAvailable || len(verification.Results) != 7 ||
		verification.Results[5] != (runrecord.GateResult{Name: "tests", Result: "PASS"}) {
		t.Fatalf("Gate verification = %#v, want latest seven PASS results", verification)
	}
	missingOutput := LoadPublicationGateVerification(runrecord.Record{
		Artifacts: []runrecord.Artifact{{Kind: runrecord.GateAttemptFile, Iteration: 2, Attempt: 3}},
	}, 2)
	if !missingOutput.Ran || missingOutput.ResultsAvailable || len(missingOutput.Results) != 0 {
		t.Fatalf("missing-output verification = %#v, want Gate ran with unavailable results", missingOutput)
	}
	noGate := LoadPublicationGateVerification(runrecord.Record{
		Artifacts: []runrecord.Artifact{{Kind: runrecord.NoGateFile, Iteration: 2}},
	}, 2)
	if noGate.Ran || noGate.ResultsAvailable {
		t.Fatalf("no-Gate verification = %#v, want no Gate run", noGate)
	}
}

func TestApprovedCommitChecksReportGitFailuresAndAdvancedRemote(t *testing.T) {
	setup := implementSetup{branch: "feat/add-resilient-workflow", branchPoint: "branch-point"}
	commitFailure := &publishingTestGit{branchPoint: "branch-point", failCommand: "rev-list --max-count=1 branch-point..HEAD", failure: errors.New("git unavailable")}
	setup.git = commitFailure
	if _, err := approvedCommitExists(context.Background(), setup); err == nil || !strings.Contains(err.Error(), "check approved implementation commit") {
		t.Fatalf("approvedCommitExists() error = %v, want contextual git error", err)
	}
	remoteFailure := &publishingTestGit{
		branchPoint: "branch-point", failCommand: "ls-remote --heads origin feat/add-resilient-workflow", failure: errors.New("network unavailable"),
	}
	setup.git = remoteFailure
	if _, err := approvedCommitIsOnRemote(context.Background(), setup); err == nil || !strings.Contains(err.Error(), "check remote implementation branch") {
		t.Fatalf("approvedCommitIsOnRemote() error = %v, want contextual git error", err)
	}

	advancedRemote := &publishingTestGit{
		branchPoint: "branch-point", head: "approved-commit", remoteHead: "remote-advance", mergeBase: "approved-commit",
	}
	setup.git = advancedRemote
	onRemote, err := approvedCommitIsOnRemote(context.Background(), setup)
	if err != nil || !onRemote {
		t.Fatalf("approvedCommitIsOnRemote() = %t, %v; want advanced remote containing approved commit", onRemote, err)
	}
	if !slices.Contains(advancedRemote.calls, "fetch origin feat/add-resilient-workflow") ||
		!slices.Contains(advancedRemote.calls, "merge-base --is-ancestor HEAD FETCH_HEAD") {
		t.Fatalf("advanced remote inspection calls = %v, want fetch and ancestry check", advancedRemote.calls)
	}

	remoteDoesNotContain := &publishingTestGit{
		branchPoint: "branch-point", head: "approved-commit", remoteHead: "remote-advance",
	}
	setup.git = remoteDoesNotContain
	onRemote, err = approvedCommitIsOnRemote(context.Background(), setup)
	if err != nil || onRemote {
		t.Fatalf("approvedCommitIsOnRemote() = %t, %v; want a clean not-on-remote result", onRemote, err)
	}

	ancestryFailure := &publishingTestGit{
		branchPoint: "branch-point", head: "approved-commit", remoteHead: "remote-advance",
		failCommand: "merge-base --is-ancestor HEAD FETCH_HEAD", failure: errors.New("object database unavailable"),
	}
	setup.git = ancestryFailure
	if _, err := approvedCommitIsOnRemote(context.Background(), setup); err == nil || !strings.Contains(err.Error(), "check remote implementation branch") {
		t.Fatalf("approvedCommitIsOnRemote() error = %v, want ancestry inspection failure", err)
	}
}

func TestCommittedRevisionDetailsHandlesMissingGitMetadata(t *testing.T) {
	for _, test := range []struct {
		name string
		git  *publishingTestGit
		want string
	}{
		{
			name: "revision command fails",
			git: &publishingTestGit{
				branchPoint: "base", failCommand: "rev-parse HEAD", failure: errors.New("git unavailable"),
			},
		},
		{name: "revision is empty", git: &publishingTestGit{branchPoint: " \n"}},
		{
			name: "message command fails",
			git: &publishingTestGit{
				branchPoint: "abc123", failCommand: "show -s --format=%B HEAD", failure: errors.New("message unavailable"),
			},
			want: "Commit SHA: abc123",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := committedRevisionDetails(context.Background(), test.git); got != test.want {
				t.Fatalf("committedRevisionDetails() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestEnsureClosingReferenceMatchesExactTicketNumber(t *testing.T) {
	for _, test := range []struct {
		name        string
		description string
		want        string
	}{
		{
			name:        "larger issue number does not match",
			description: "Related: Closes #123",
			want:        "Related: Closes #123\n\nCloses #12",
		},
		{
			name:        "larger issue number is not cleaned up",
			description: "Closes #120",
			want:        "Closes #120\n\nCloses #12",
		},
		{
			name:        "exact issue number is retained once",
			description: "Closes #120, and Closes #12, then Closes #12",
			want:        "Closes #120, and Closes #12, then",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := ensureClosingReference(test.description, 12); got != test.want {
				t.Fatalf("ensureClosingReference(%q, 12) = %q, want %q", test.description, got, test.want)
			}
		})
	}
}

func TestPublicationVerificationShowsUnavailableEvidenceSafely(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "unreadable")
	body := appendVerificationSection("", publicationVerification{evidenceUnavailable: true})
	if !strings.Contains(body, "Evidence: unavailable") || strings.Contains(body, "Evidence: none") ||
		strings.Contains(body, directory) {
		t.Fatalf("verification body = %q, want a safe unavailable message instead of missing Evidence or a local path", body)
	}
}

func TestPublicationVerificationUsesOverallPassForEmptyGateResults(t *testing.T) {
	var section strings.Builder
	writeGateVerification(&section, publicationGateVerification{
		ran: true, feedback: gateAttemptFeedback{resultsAvailable: true},
	})
	if got := section.String(); !strings.Contains(got, "Gate: overall PASS (per-Gate results unavailable).") ||
		strings.Contains(got, "Gates:\n\n") {
		t.Fatalf("Gate verification = %q, want overall PASS when result list is empty", got)
	}
}

func TestPullRequestBodyKeepsEvidenceExerciseIndentation(t *testing.T) {
	contents := "# Evidence\n\n" +
		"- What was exercised: first.\n- How it was exercised: checked.\n" +
		"- What was observed: first result.\n  - * Detail one.\n- Outcome: pass.\n\n" +
		"- What was exercised: second.\n- How it was exercised: checked.\n- Outcome: pass.\n\n" +
		"- What was exercised: third.\n- How it was exercised: checked.\n- Outcome: pass.\n"
	summary := summarizePublicationEvidence(t, contents)
	body := pullRequestBody(396, implementSummary{
		final:        verdict.Verdict{Summary: "Done."},
		verification: publicationVerification{evidenceRecorded: true, evidence: summary},
	})
	lines := strings.Split(body, "\n")
	start := -1
	for i, line := range lines {
		if line == "## Verification" {
			start = i + 1
			break
		}
	}
	if start < 0 {
		t.Fatal("PR body has no Verification section")
	}
	seenOutcomes := 0
	for _, line := range lines[start:] {
		if line == "" || strings.HasPrefix(line, "Evidence: ") || line == "Gates: none (no Gate ran)." || line == "Evidence summary:" {
			continue
		}
		if strings.HasPrefix(line, "- Outcome:") {
			seenOutcomes++
			continue
		}
		if strings.HasPrefix(line, "-") {
			t.Errorf("Evidence field or list item is not indented under its exercise: %q", line)
			continue
		}
		if !strings.HasPrefix(line, "  - ") && !strings.HasPrefix(line, "    ") {
			t.Errorf("Evidence line has unexpected indentation: %q", line)
		}
	}
	if seenOutcomes != 3 {
		t.Errorf("PR body has %d column-zero Outcome lines, want 3", seenOutcomes)
	}
}

func TestAppendVerificationSectionMergesCommitgenVerification(t *testing.T) {
	commitgenBody := "Generated details.\n\n## Verification\n\nCommitgen's verification.\n\n## Notes\nKept notes."
	body := appendVerificationSection(commitgenBody, publicationVerification{
		gates:            publicationGateVerification{},
		evidenceRecorded: true, evidence: "Exercise summary.",
	})
	if strings.Count(body, "## Verification") != 1 ||
		!strings.Contains(body, "Commitgen's verification.") ||
		!strings.Contains(body, "Gates: none (no Gate ran).") ||
		!strings.Contains(body, "Exercise summary.") ||
		!strings.Contains(body, "## Notes\nKept notes.") {
		t.Fatalf("body = %q, want generated and commitgen content merged with later sections preserved", body)
	}
}

func TestPullRequestBodyRendersAcceptedNonBlockingFindingsInVerification(t *testing.T) {
	issue := "shared selectSyncSkills now trims names and rejects empty ones on the `sync --diff [skill ...]` path too (untested there); harmless but a small unrequested behaviour change"
	nits := []verdict.Finding{
		{Kind: verdict.Nit, Location: "internal/initializer/sync.go:56", Issue: issue},
		{Kind: verdict.Nit, Location: "internal/orchestration/publish.go:568", Issue: "Keep the issue text exactly as written."},
	}
	verification := publicationVerification{evidenceRecorded: true, evidence: "Evidence summary."}
	commitgenBody := "Generated details.\n\n## Verification\n\nCommitgen's verification.\n\n## Notes\nKept notes."
	commitgen := &recordingCommitgenRunner{available: true, prOutput: "Title: Generated PR\n\n" + commitgenBody}
	options := ImplementOptions{
		Ticket:    tracker.Ticket{Number: 399, Title: "Accepted findings"},
		Commitgen: commitgen, IssueTracker: &recordingPullRequestTracker{},
	}
	setup := implementSetup{branch: "feat/example", baseBranch: "main"}
	summary := implementSummary{verification: verification, nits: nits}

	fallbackBody := pullRequestBody(399, summary)
	generated, notice := commitgenPullRequest(context.Background(), options, setup, summary)
	if notice != "" {
		t.Fatalf("commitgenPullRequest() notice = %q, want none", notice)
	}
	manual := pullRequestCommand(options, setup, summary)

	for _, test := range []struct {
		name string
		body string
	}{
		{name: "fallback", body: fallbackBody},
		{name: "commitgen", body: generated.Body},
		{name: "manual command", body: manual},
	} {
		name, body := test.name, test.body
		if !strings.Contains(body, "### Non-blocking findings (accepted)\n\n- `internal/initializer/sync.go:56` — "+issue) {
			t.Errorf("%s body = %q, want the #387 finding under the accepted heading", name, body)
		}
		if strings.Contains(body, "- [ ]") || strings.Contains(body, "- [x]") {
			t.Errorf("%s body contains a checkbox: %q", name, body)
		}
		if !strings.Contains(body, "- `internal/orchestration/publish.go:568` — Keep the issue text exactly as written.") {
			t.Errorf("%s body is missing the second nit: %q", name, body)
		}
	}

	section := "### Non-blocking findings (accepted)\n\n- `internal/initializer/sync.go:56` — " + issue +
		"\n- `internal/orchestration/publish.go:568` — Keep the issue text exactly as written."
	for _, test := range []struct {
		name             string
		body             string
		mustPrecedeNotes bool
	}{
		{name: "fallback", body: fallbackBody},
		{name: "commitgen", body: generated.Body, mustPrecedeNotes: true},
	} {
		name, body := test.name, test.body
		verificationStart := strings.Index(body, "## Verification")
		sectionStart := strings.Index(body, section)
		notesStart := strings.Index(body, "## Notes\nKept notes.")
		if verificationStart < 0 || sectionStart < verificationStart || (test.mustPrecedeNotes && notesStart < sectionStart) {
			t.Errorf("%s body section order is wrong: %q", name, body)
		}
		if test.mustPrecedeNotes && !strings.Contains(body, "## Notes\nKept notes.") {
			t.Errorf("%s body lost Notes content: %q", name, body)
		}
	}

	if !strings.Contains(manual, section) {
		t.Errorf("manual command = %q, want the same accepted findings in its body argument", manual)
	}
}

func TestInsertNitFindingsInVerificationPreservesFindingsWithoutVerification(t *testing.T) {
	nits := []verdict.Finding{{Kind: verdict.Nit, Location: "file.go:1", Issue: "Keep this note."}}
	for _, description := range []string{"", "Body text."} {
		body := insertNitFindingsInVerification(description, nits)
		if !strings.Contains(body, "### Non-blocking findings (accepted)\n\n- `file.go:1` — Keep this note.") {
			t.Errorf("body for description %q = %q, want accepted nit preserved", description, body)
		}
	}
}

func TestPullRequestBodyOmitsAcceptedFindingsWhenThereAreNoNits(t *testing.T) {
	body := pullRequestBody(399, implementSummary{final: verdict.Verdict{Summary: "Approved."}})
	if strings.Contains(body, "Non-blocking findings") {
		t.Fatalf("PR body = %q, want no non-blocking findings heading", body)
	}
}

func TestPullRequestBodyRendersNitWithoutLocation(t *testing.T) {
	body := pullRequestBody(399, implementSummary{nits: []verdict.Finding{{Kind: verdict.Nit, Issue: "Explain the edge case."}}})
	if !strings.Contains(body, "### Non-blocking findings (accepted)\n\n- Explain the edge case.") {
		t.Fatalf("PR body = %q, want issue bullet without an empty code span", body)
	}
}

func TestVerificationMarkdownHeadingPreservesCharacterLoopSemantics(t *testing.T) {
	tests := []struct {
		line        string
		wantLevel   int
		wantHeading string
	}{
		{line: "## ##", wantLevel: 2},
		{line: "# #", wantLevel: 1},
		{line: "#", wantLevel: 1},
		{line: "##  ", wantLevel: 2},
		{line: "### Notes ###", wantLevel: 3, wantHeading: "Notes"},
	}
	for _, test := range tests {
		level, heading := verificationMarkdownHeading(test.line)
		if level != test.wantLevel || heading != test.wantHeading {
			t.Errorf("verificationMarkdownHeading(%q) = (%d, %q), want (%d, %q)",
				test.line, level, heading, test.wantLevel, test.wantHeading)
		}
	}
}

func TestVerificationSectionEndIgnoresEmptyHeading(t *testing.T) {
	description := "## Verification\nsummary\n## ##\ncontinued"
	end, found := verificationSectionEnd(description)
	if !found || end != len(description) {
		t.Fatalf("verificationSectionEnd() = (%d, %t), want (%d, true)", end, found, len(description))
	}
}

func summarizePublicationEvidence(t *testing.T, contents string) string {
	t.Helper()
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "evidence.md"), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	summary, _, _, _, err := evidence.Read(directory)
	if err != nil {
		t.Fatal(err)
	}
	return summary
}

func writeEvidenceImage(t *testing.T, imagePath string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(imagePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(imagePath, []byte("\x89PNG\r\n\x1a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}
