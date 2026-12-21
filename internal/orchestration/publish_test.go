package orchestration

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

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

func TestReadPublicationEvidenceDistinguishesMissingFileFromReadFailure(t *testing.T) {
	t.Run("missing evidence is absent", func(t *testing.T) {
		evidence, err := readPublicationEvidence(t.TempDir())
		if err != nil || evidence.recorded || evidence.summary != "" || len(evidence.images) != 0 {
			t.Fatalf("readPublicationEvidence() = (%#v, %v), want absent without error", evidence, err)
		}
	})

	t.Run("read failure is returned", func(t *testing.T) {
		directory := filepath.Join(t.TempDir(), "file-not-directory")
		if err := os.WriteFile(directory, []byte("file"), 0o600); err != nil {
			t.Fatal(err)
		}
		evidence, err := readPublicationEvidence(directory)
		if err == nil || evidence.recorded || evidence.summary != "" || len(evidence.images) != 0 || !strings.Contains(err.Error(), "read evidence.md") {
			t.Fatalf("readPublicationEvidence() = (%#v, %v), want a read error", evidence, err)
		}
		body := appendVerificationSection("", publicationVerification{evidenceUnavailable: true})
		if !strings.Contains(body, "Evidence: unavailable") || strings.Contains(body, "Evidence: none") ||
			strings.Contains(body, directory) {
			t.Fatalf("verification body = %q, want a safe unavailable message instead of missing Evidence or a local path", body)
		}
	})
}

func TestReadPublicationEvidenceSelectsOnlyPRWorthyLocalImages(t *testing.T) {
	directory := t.TempDir()
	contents := "# Evidence\n\n" +
		"![Dashboard](./screens/dashboard.png) — PR-worthy\n" +
		"![Overview](<./screens/overview wide.png>) (PR-worthy)\n" +
		"![Console](./screens/console.png)\n" +
		"![Remote](https://example.test/screen.png) PR-worthy\n" +
		"![Protocol relative](//cdn.example.test/screen.png) PR-worthy\n" +
		"![Query](./screens/dashboard.png?download=1) PR-worthy\n" +
		"```markdown\n![Example](./screens/example.png) PR-worthy\n```\n"
	if err := os.WriteFile(filepath.Join(directory, "evidence.md"), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	writeEvidenceImage(t, filepath.Join(directory, "screens", "dashboard.png"))
	writeEvidenceImage(t, filepath.Join(directory, "screens", "overview wide.png"))

	evidence, err := readPublicationEvidence(directory)
	if err != nil || !evidence.recorded {
		t.Fatalf("readPublicationEvidence() = (%#v, %v), want recorded Evidence without error", evidence, err)
	}
	want := []tracker.PullRequestEvidenceImage{{
		Path: filepath.Join(directory, "screens", "dashboard.png"), Alt: "Dashboard",
	}, {
		Path: filepath.Join(directory, "screens", "overview wide.png"), Alt: "Overview",
	}}
	if !reflect.DeepEqual(evidence.images, want) || len(evidence.imageNotices) != 3 {
		t.Fatalf("PR-worthy images = %#v, notices = %v; want %#v and three remote path notices", evidence.images, evidence.imageNotices, want)
	}
	for _, expected := range []string{"Remote", "Protocol relative", "Query", "not a local Evidence file"} {
		if !strings.Contains(strings.Join(evidence.imageNotices, "\n"), expected) {
			t.Errorf("image notices = %v, want %q", evidence.imageNotices, expected)
		}
	}
}

func TestReadPublicationEvidenceRejectsInvalidMarkedImagePaths(t *testing.T) {
	directory := t.TempDir()
	outsideImage := filepath.Join(t.TempDir(), "outside.png")
	writeEvidenceImage(t, outsideImage)
	insideText := filepath.Join(directory, "notes.txt")
	if err := os.WriteFile(insideText, []byte("not an image"), 0o600); err != nil {
		t.Fatal(err)
	}
	imageSymlink := filepath.Join(directory, "linked.png")
	if err := os.Symlink(outsideImage, imageSymlink); err != nil {
		t.Skipf("create image symlink: %v", err)
	}
	contents := "# Evidence\n\n" +
		"![Absolute](" + outsideImage + ") PR-worthy\n" +
		"![Traversal](../" + filepath.Base(outsideImage) + ") PR-worthy\n" +
		"![Text](./notes.txt) PR-worthy\n" +
		"![Symlink](./linked.png) PR-worthy\n" +
		"![Hash](./hash#image.png) PR-worthy\n" +
		"![Malformed](<./bad%zz.png>) PR-worthy\n"
	if err := os.WriteFile(filepath.Join(directory, "evidence.md"), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}

	evidence, err := readPublicationEvidence(directory)
	if err != nil || !evidence.recorded || len(evidence.images) != 0 || len(evidence.imageNotices) != 6 {
		t.Fatalf("readPublicationEvidence() = (%#v, %v), want six actionable image notices and no uploads", evidence, err)
	}
	for _, expected := range []string{
		"Absolute", "must be relative", "Traversal", "escapes", "Text", "not an image",
		"Symlink", "resolves outside", "Hash", "contains #", "Malformed", "invalid URL escape",
	} {
		if !strings.Contains(strings.Join(evidence.imageNotices, "\n"), expected) {
			t.Errorf("image notices = %v, want %q", evidence.imageNotices, expected)
		}
	}
}

func TestPublicationVerificationSummarizesImagesOnlyEvidenceAsText(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "evidence.md"), []byte("![runtime screenshot](screen.png)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	evidence, err := readPublicationEvidence(directory)
	if err != nil || !evidence.recorded {
		t.Fatalf("readPublicationEvidence() = (%#v, %v), want recorded Evidence", evidence, err)
	}
	body := appendVerificationSection("", publicationVerification{evidence: evidence.summary, evidenceRecorded: evidence.recorded})
	if !strings.Contains(body, "Evidence summary:\n\n[Image omitted: runtime screenshot]") {
		t.Fatalf("verification body = %q, want text summary of the omitted image", body)
	}
	if strings.Contains(body, "![") || strings.Contains(body, "screen.png") {
		t.Fatalf("verification body = %q, want no embedded image or image path", body)
	}
}

func writeEvidenceImage(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("\x89PNG\r\n\x1a\n"), 0o600); err != nil {
		t.Fatal(err)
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

func TestSummarizeEvidenceSkipsFencedCodeAndEmptyEvidence(t *testing.T) {
	t.Run("fenced code is omitted from structured summary", func(t *testing.T) {
		contents := "# Evidence\n\n- What was exercised: the publication parser.\n" +
			"```markdown\n- Outcome: fake result from an example\n```\n" +
			"- Outcome: pass\n"
		summary := summarizeEvidenceText(contents)
		if !strings.Contains(summary, "Exercised: the publication parser.") ||
			!strings.Contains(summary, "Outcome: pass") ||
			strings.Contains(summary, "fake result") {
			t.Fatalf("Evidence summary = %q, want real fields and no fenced code", summary)
		}
	})

	t.Run("fenced code and headings produce the empty result", func(t *testing.T) {
		contents := "# Evidence\n\n## Example\n```text\nonly example content\n```\n"
		if got := summarizeEvidenceText(contents); got != "evidence.md is empty." {
			t.Fatalf("summarizeEvidenceText() = %q, want the empty Evidence result", got)
		}
	})
}

func TestSummarizeEvidencePreservesFieldValueMarkdown(t *testing.T) {
	for _, test := range []struct {
		name string
		line string
		want string
	}{
		{name: "code span at start", line: "- **What was exercised:** `syl init` cleanup.", want: "- Exercised: `syl init` cleanup."},
		{name: "code span at end", line: "- **How it was exercised:** Ran `go test ./...`", want: "- How: Ran `go test ./...`"},
		{name: "only code span", line: "- **What was exercised:** `scripts/quality.sh`", want: "- Exercised: `scripts/quality.sh`"},
		{name: "bold label colon inside", line: "- **Outcome:** pass", want: "- Outcome: pass"},
		{name: "asterisk bullet and bold label", line: "* **Outcome:** pass", want: "- Outcome: pass"},
		{name: "bold label colon outside", line: "- **What was observed**: visible", want: "- Observed: visible"},
		{name: "underscored label", line: "- __Outcome:__ pass", want: "- Outcome: pass"},
		{name: "empty bold value", line: "- **Outcome:**\n  continuation", want: "- Outcome: continuation"},
		{name: "bold value without space", line: "- **What was exercised:**`syl init` cleanup.", want: "- Exercised: `syl init` cleanup."},
		{name: "bold value with tab", line: "- **How it was exercised:**\tRan `go test ./...`", want: "- How: Ran `go test ./...`"},
		{name: "bold value immediately follows label", line: "- **What was exercised:**value", want: "- Exercised: value"},
		{name: "value emphasis", line: "- What was exercised: *dry-run* mode", want: "- Exercised: *dry-run* mode"},
		{name: "bold value after label", line: "- What was exercised: **bold** thing", want: "- Exercised: **bold** thing"},
		{name: "bold value after outside colon label", line: "- **What was observed**: **bold** x", want: "- Observed: **bold** x"},
		{name: "underscore value identifier", line: "- What was exercised: __init__.py", want: "- Exercised: __init__.py"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := summarizeEvidenceText("# Evidence\n\n" + test.line + "\n")
			if !strings.Contains(test.want, "**") && !strings.Contains(test.want, "__") &&
				(strings.Contains(got, "**") || strings.Contains(got, "__")) {
				t.Fatalf("Evidence summary = %q, want no source label emphasis", got)
			}
			if got != test.want {
				t.Fatalf("Evidence summary = %q, want %q", got, test.want)
			}
		})
	}
}

func TestPullRequestBodyPreservesEvidenceFieldCodeSpans(t *testing.T) {
	contents := "# Evidence\n\n" +
		"- **What was exercised:** `sync --all` when configured.\n" + // #391
		"- **What was exercised:** `init` migration from legacy settings.\n" + // #391
		"- **What was exercised:** `Sync` with multiple choices.\n" + // #387
		"- **How it was exercised:** `TestSyncOnlyLimitsInteractiveMultiSelect` drives the prompt.\n" + // #387
		"- **What was exercised:** `syl init` cleanup on an existing setup.\n" // #392
	sourceValues := []string{"`sync --all` when configured.", "`init` migration from legacy settings.", "`Sync` with multiple choices.", "`TestSyncOnlyLimitsInteractiveMultiSelect` drives the prompt.", "`syl init` cleanup on an existing setup."}
	summary := summarizeEvidenceText(contents)
	body := pullRequestBody(395, implementSummary{
		final:        verdict.Verdict{Summary: "Summary."},
		verification: publicationVerification{evidenceRecorded: true, evidence: summary},
	})
	for _, source := range sourceValues {
		fieldLine := "- **What was exercised:** " + source
		_, renderedValue, found := evidenceField(fieldLine)
		if !found {
			t.Fatalf("could not parse fixture field %q", fieldLine)
		}
		if got, want := strings.Count(renderedValue, "`"), strings.Count(source, "`"); got != want {
			t.Errorf("rendered field value %q has %d backticks, source has %d", renderedValue, got, want)
		}
		if !strings.Contains(summary, renderedValue) || !strings.Contains(body, renderedValue) {
			t.Errorf("rendered field value %q is missing from PR body: %s", renderedValue, body)
		}
	}
}

func TestSummarizeEvidenceKeepsMultilineContinuationAndSplitsExercises(t *testing.T) {
	contents := "# Evidence\n\n## Exercise: CLI\n" +
		"- What was exercised: the CLI output.\n\n" +
		"The second output line was also checked.\n" +
		"- Outcome: pass\n\n" +
		"## Exercise: API\n" +
		"- What was exercised: the HTTP response.\n" +
		"- Outcome: pass\n"
	summary := summarizeEvidenceText(contents)
	want := "- Outcome: pass\n" +
		"  - Exercised: the CLI output. The second output line was also checked.\n" +
		"- Outcome: pass\n" +
		"  - Exercised: the HTTP response."
	if summary != want {
		t.Fatalf("Evidence summary = %q, want readable field lists %q", summary, want)
	}
}

func TestSummarizeEvidenceKeepsNestedListStructure(t *testing.T) {
	contents := "# Evidence\n\n## Exercise: sync\n" +
		"- What was exercised: sync output.\n" +
		"- How it was exercised: Ran the checks.\n" +
		"  1. Ran the binary.\n" +
		"  * Checked the output.\n" +
		"- What was observed: files synced.\n" +
		"- Outcome: pass.\n" +
		"  - **Supporting output:** sync-added-deleted-rename.txt\n"
	want := "- Outcome: pass.\n" +
		"  - **Supporting output:** sync-added-deleted-rename.txt\n" +
		"  - Exercised: sync output.\n" +
		"  - How: Ran the checks.\n" +
		"    1. Ran the binary.\n" +
		"    * Checked the output.\n" +
		"  - Observed: files synced."
	got := summarizeEvidenceText(contents)
	for _, line := range strings.Split(got, "\n") {
		fieldLabels := strings.Count(line, "Outcome:") + strings.Count(line, "Exercised:") + strings.Count(line, "How:") + strings.Count(line, "Observed:")
		if fieldLabels > 1 || strings.Contains(strings.TrimLeft(line, " "), " - **") {
			t.Errorf("Evidence summary line contains merged fields or list item: %q", line)
		}
	}
	if got != want {
		t.Fatalf("Evidence summary = %q, want %q", got, want)
	}
}

func TestSummarizeUnstructuredEvidenceKeepsContentLines(t *testing.T) {
	contents := "# Evidence\n\n- step one\n- step two\n"
	if got, want := summarizeEvidenceText(contents), "- step one\n- step two"; got != want {
		t.Fatalf("Evidence summary = %q, want %q", got, want)
	}
}

func TestPullRequestBodyKeepsEvidenceExerciseIndentation(t *testing.T) {
	contents := "# Evidence\n\n" +
		"- What was exercised: first.\n- How it was exercised: checked.\n" +
		"- What was observed: first result.\n  - * Detail one.\n- Outcome: pass.\n\n" +
		"- What was exercised: second.\n- How it was exercised: checked.\n- Outcome: pass.\n\n" +
		"- What was exercised: third.\n- How it was exercised: checked.\n- Outcome: pass.\n"
	evidence := summarizeEvidenceText(contents)
	body := pullRequestBody(396, implementSummary{
		final:        verdict.Verdict{Summary: "Done."},
		verification: publicationVerification{evidenceRecorded: true, evidence: evidence},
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

func TestSummarizeEvidenceStartsExerciseOnHeadingWithoutExercisedField(t *testing.T) {
	contents := "# Evidence\n\n## Exercise: CLI\n" +
		"- What was exercised: the command output.\n" +
		"- Outcome: pass\n\n" +
		"## Exercise: API\n" +
		"- How it was exercised: made an HTTP request.\n" +
		"- Outcome: pass\n"
	got := strings.Split(summarizeEvidenceText(contents), "\n")
	want := []string{
		"- Outcome: pass",
		"  - Exercised: the command output.",
		"- Outcome: pass",
		"  - How: made an HTTP request.",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Evidence exercises = %q, want independently formatted exercise lists %q", got, want)
	}
}

func TestSummarizeEvidenceKeepsStandaloneNotExercisedReason(t *testing.T) {
	contents := "# Evidence\n\n- What was exercised: the runtime service.\n" +
		"- Outcome: not exercised\n\n" +
		"Reason: the service was unavailable in this environment.\n"
	summary := summarizeEvidenceText(contents)
	if !strings.Contains(summary, "Outcome: not exercised the service was unavailable in this environment.") {
		t.Fatalf("Evidence summary = %q, want standalone reason attached to outcome", summary)
	}
}

func TestSummarizeEvidenceRendersLocalLinksAsPlainText(t *testing.T) {
	contents := "Full output: [integration.log](integration.log).\n" +
		"Docs: [docs](https://example.com/docs).\n" +
		"See [run log](<logs/integration output.log> \"full output\"), [](<reports/latest.txt>), " +
		"[outcome](#outcome), []( #outcome), [mail](mailto:user@example.com) and [custom](task:result).\n"
	got := summarizeEvidenceText(contents)
	want := "Full output: integration.log.\nDocs: [docs](https://example.com/docs).\n" +
		"See run log, latest.txt, outcome, outcome, mail and custom."
	if got != want {
		t.Fatalf("Evidence summary = %q, want %q", got, want)
	}
}

func TestSummarizeEvidencePreservesShortcutLikeEvidenceText(t *testing.T) {
	contents := "Read the [report] now and [summary]\n" +
		"[report]: reports/local.log\n[summary]: reports/summary.log\n"
	want := "Read the [report] now and [summary]"
	if got := summarizeEvidenceText(contents); got != want {
		t.Fatalf("Evidence summary = %q, want bracketed text preserved and local definitions removed", got)
	}
}

func TestSummarizeEvidencePreservesUnreferencedBracketedDefinitions(t *testing.T) {
	contents := "[Image omitted: screenshot]: screen output omitted\n" +
		"[PASS]: passed the quality checks\n"
	want := "[Image omitted: screenshot]: screen output omitted\n[PASS]: passed the quality checks"
	if got := summarizeEvidenceText(contents); got != want {
		t.Fatalf("Evidence summary = %q, want bracketed text unchanged", got)
	}
}

func TestSummarizeEvidenceRemovesUnusedLocalReferenceDefinitions(t *testing.T) {
	contents := "Status: pass\n[local]: logs/run.log\n[remote]: https://example.com/run.log\n" +
		"[duplicate]: https://example.com/first.log\n[duplicate]: logs/second.log\n"
	want := "Status: pass\n[remote]: https://example.com/run.log\n[duplicate]: https://example.com/first.log"
	if got := summarizeEvidenceText(contents); got != want {
		t.Fatalf("Evidence summary = %q, want unused local definition removed and remote definition retained", got)
	}
}

func TestSummarizeEvidenceRendersLocalReferenceLinksAsPlainText(t *testing.T) {
	contents := "Use [logs][local] and [docs][remote].\n" +
		"[local]: <logs/integration.log> \"run output\"\n" +
		"[remote]: https://example.com/docs \"documentation\"\n"
	got := summarizeEvidenceText(contents)
	if !strings.Contains(got, "Use logs and [docs][remote].") ||
		strings.Contains(got, "[local]:") || !strings.Contains(got, `[remote]: https://example.com/docs "documentation"`) {
		t.Fatalf("Evidence summary = %q, want local reference as label and remote definition retained", got)
	}
}

func TestSummarizeEvidenceKeepsLinksInCodeUnchanged(t *testing.T) {
	contents := "Example: `[relative](integration.log)`\n\n" +
		"Long code: `open\n[relative](integration.log)` and literal \\[relative](integration.log).\n\n" +
		"```markdown\n[relative](integration.log)\n```\n"
	got := summarizeEvidenceText(contents)
	if !strings.Contains(got, "`[relative](integration.log)`") ||
		!strings.Contains(got, "`open\n[relative](integration.log)`") ||
		!strings.Contains(got, `\[relative](integration.log)`) ||
		strings.Contains(got, "```markdown") {
		t.Fatalf("Evidence summary = %q, want inline code unchanged and fenced code omitted", got)
	}
}

func TestSummarizeEvidencePreservesLegacyFencesWithoutLinks(t *testing.T) {
	for _, test := range []struct {
		name     string
		contents string
		want     string
	}{
		{name: "tilde fences remain visible", contents: "before\n~~~\ninside\n~~~\nafter", want: "before\n~~~\ninside\n~~~\nafter"},
		{name: "four-space backtick fences remain hidden", contents: "before\n    ```text\nhidden\n    ```\nafter", want: "before\nafter"},
		{name: "shorter backtick closer still closes", contents: "````\nhidden\n```\nvisible", want: "visible"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := summarizeEvidenceText(test.contents); got != test.want {
				t.Fatalf("Evidence summary = %q, want %q", got, test.want)
			}
		})
	}
}

func TestSummarizeEvidenceScansLinksAfterLegacyFenceClosers(t *testing.T) {
	for _, test := range []struct {
		name     string
		contents string
	}{
		{
			name:     "shorter closer ends longer fence",
			contents: "````markdown\n[hidden](hidden.log)\n```\n[visible](visible.log)",
		},
		{
			name:     "closer with trailing text ends fence",
			contents: "```markdown\nhidden\n``` trailing text\n[visible](visible.log)",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got, want := summarizeEvidenceText(test.contents), "visible"; got != want {
				t.Fatalf("Evidence summary = %q, want link after legacy fence closer %q", got, want)
			}
		})
	}
}

func TestSummarizeEvidenceKeepsLegacyFenceSummaryWithRemoteLinks(t *testing.T) {
	contents := "before\n~~~\ninside\n~~~\n[docs](https://example.com/docs)\nafter"
	want := "before\n~~~\ninside\n~~~\n[docs](https://example.com/docs)\nafter"
	if got := summarizeEvidenceText(contents); got != want {
		t.Fatalf("Evidence summary = %q, want remote links to preserve legacy fence summary %q", got, want)
	}
}

func TestSummarizeEvidenceRendersLocalFenceOpenerLinkAsPlainText(t *testing.T) {
	contents := "before\n~~~[log](integration.log)\ninside\n~~~\nafter"
	want := "before\n~~~log\ninside\n~~~\nafter"
	if got := summarizeEvidenceText(contents); got != want {
		t.Fatalf("Evidence summary = %q, want fence opener link label without local target %q", got, want)
	}
}

func TestSummarizeEvidenceRewritesLocalTildeFenceLinkWithoutDroppingBlock(t *testing.T) {
	contents := "before\n~~~\n[log](integration.log)\n~~~\nafter"
	want := "before\n~~~\nlog\n~~~\nafter"
	if got := summarizeEvidenceText(contents); got != want {
		t.Fatalf("Evidence summary = %q, want local link as text with tilde block retained %q", got, want)
	}
}

func TestSummarizeEvidenceRewritesLocalReferenceInsideTildeFence(t *testing.T) {
	contents := "~~~\n[log][local]\n~~~\n[local]: logs/run.log"
	if got, want := summarizeEvidenceText(contents), "~~~\nlog\n~~~"; got != want {
		t.Fatalf("Evidence summary = %q, want local reference as text and tilde block retained %q", got, want)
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

func TestSummarizeEvidenceKeepsOutcomeAndBoundsSummary(t *testing.T) {
	contents := "# Evidence\n\n## Exercise: long detail\n" +
		"- **What was exercised:** " + strings.Repeat("verbose detail ", 250) + "\n" +
		"- **Outcome:** not exercised — local runtime service is unavailable.\n"
	summary := summarizeEvidenceText(contents)
	if !strings.Contains(summary, "Outcome: not exercised — local runtime service is unavailable.") {
		t.Fatalf("Evidence summary = %q, want the not-exercised reason", summary)
	}
	if len([]rune(summary)) > maxPublicationEvidenceSummaryRunes {
		t.Fatalf("Evidence summary length = %d, want at most %d runes", len([]rune(summary)), maxPublicationEvidenceSummaryRunes)
	}
	if len(summary) >= len(contents) {
		t.Fatalf("Evidence summary length = %d, want less than source length %d", len(summary), len(contents))
	}
}
