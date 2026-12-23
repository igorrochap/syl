package evidence_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/igorrochap/syl/internal/evidence"
	"github.com/igorrochap/syl/internal/tracker"
)

type readResult struct {
	summary      string
	images       []tracker.PullRequestEvidenceImage
	imageNotices []string
	recorded     bool
}

func readEvidence(t *testing.T, directory string) (readResult, error) {
	t.Helper()
	summary, images, notices, recorded, err := evidence.Read(directory)
	return readResult{summary: summary, images: images, imageNotices: notices, recorded: recorded}, err
}

func TestReadDistinguishesMissingFileFromReadFailure(t *testing.T) {
	t.Run("missing evidence is absent", func(t *testing.T) {
		result, err := readEvidence(t, t.TempDir())
		if err != nil || result.recorded || result.summary != "" || len(result.images) != 0 {
			t.Fatalf("evidence.Read() = (%#v, %v), want absent without error", result, err)
		}
	})

	t.Run("read failure is returned", func(t *testing.T) {
		directory := filepath.Join(t.TempDir(), "file-not-directory")
		if err := os.WriteFile(directory, []byte("file"), 0o600); err != nil {
			t.Fatal(err)
		}
		result, err := readEvidence(t, directory)
		if err == nil || result.recorded || result.summary != "" || len(result.images) != 0 || !strings.Contains(err.Error(), "read evidence.md") {
			t.Fatalf("evidence.Read() = (%#v, %v), want a read error", result, err)
		}
	})
}

func TestReadImagesOnlyEvidenceAsText(t *testing.T) {
	directory := t.TempDir()
	contents := "![runtime screenshot](screen.png)\n"
	if err := os.WriteFile(filepath.Join(directory, "evidence.md"), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := readEvidence(t, directory)
	if err != nil || !result.recorded {
		t.Fatalf("evidence.Read() = (%#v, %v), want recorded Evidence", result, err)
	}
	if want := "[Image omitted: runtime screenshot]"; result.summary != want {
		t.Fatalf("summary = %q, want %q", result.summary, want)
	}
}

func TestReadPreservesEvidenceFieldCodeSpans(t *testing.T) {
	contents := "# Evidence\n\n" +
		"- **What was exercised:** `sync --all` when configured.\n" +
		"- **What was exercised:** `init` migration from legacy settings.\n" +
		"- **What was exercised:** `Sync` with multiple choices.\n" +
		"- **How it was exercised:** `TestSyncOnlyLimitsInteractiveMultiSelect` drives the prompt.\n" +
		"- **What was exercised:** `syl init` cleanup on an existing setup.\n"
	wantValues := []string{"`sync --all` when configured.", "`init` migration from legacy settings.", "`Sync` with multiple choices.", "`TestSyncOnlyLimitsInteractiveMultiSelect` drives the prompt.", "`syl init` cleanup on an existing setup."}
	summary := summarize(t, contents)
	if got, want := strings.Count(summary, "`"), strings.Count(contents, "`"); got != want {
		t.Errorf("summary has %d backticks, source has %d", got, want)
	}
	for _, want := range wantValues {
		if !strings.Contains(summary, want) {
			t.Errorf("summary %q does not preserve field %q", summary, want)
		}
	}
}

func summarize(t *testing.T, contents string) string {
	t.Helper()
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "evidence.md"), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := readEvidence(t, directory)
	if err != nil {
		t.Fatal(err)
	}
	return result.summary
}

func TestReadNotesReferencedLocalOnlyFiles(t *testing.T) {
	tests := []struct {
		name, contents, want string
		files                []string
		symlinks             []string
	}{
		{
			name:     "lists AC1 prose references in sorted order",
			contents: "# Evidence\n\nSee ac1.log, ac3.log, and dry-run.log.\n",
			files:    []string{"ac1.log", "ac3.log", "dry-run.log", "unused.log"},
			want: "Local-only supporting files (in the Run record, not attached to this PR): " +
				"`ac1.log`, `ac3.log`, `dry-run.log`.",
		},
		{
			name: "ignores substring matches, unreferenced files, evidence, and attached images",
			contents: "# Evidence\n\nSee dry-run.log and ac1.log; alias.log. " +
				"![screen](screens/screen.png) PR-worthy\n",
			files:    []string{"dry-run.log", "ac1.log", "run.log", "1.log", "unused.log", "screens/screen.png"},
			symlinks: []string{"dry-run.log"},
			want:     "Local-only supporting files (in the Run record, not attached to this PR): `ac1.log`, `dry-run.log`.",
		},
		{
			name:     "matches subdirectory paths and a basename inside a longer path",
			contents: "# Evidence\n\nsub/path.log, basename-only.log, and logs/ac1.log\n",
			files:    []string{"ac1.log", "sub/path.log", "other/basename-only.log"},
			want:     "Local-only supporting files (in the Run record, not attached to this PR): `ac1.log`, `other/basename-only.log`, `sub/path.log`.",
		},
		{
			name:     "lists link target reference",
			contents: "# Evidence\n\n[cleanup output](init-cleanup.log)\n",
			files:    []string{"init-cleanup.log"},
			want:     "Local-only supporting files (in the Run record, not attached to this PR): `init-cleanup.log`.",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			if err := os.WriteFile(filepath.Join(directory, "evidence.md"), []byte(test.contents), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, file := range test.files {
				path := filepath.Join(directory, filepath.FromSlash(file))
				if strings.HasSuffix(file, ".png") {
					writeEvidenceImage(t, path)
					continue
				}
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("support"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for _, link := range test.symlinks {
				if err := os.Symlink(filepath.Join(directory, link), filepath.Join(directory, "alias.log")); err != nil {
					t.Fatal(err)
				}
			}
			result, err := readEvidence(t, directory)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(result.summary, "\n")
			if lines[len(lines)-1] != test.want {
				t.Fatalf("last summary line = %q, want %q", lines[len(lines)-1], test.want)
			}
		})
	}
}

func TestReadKeepsSummaryWhenWalkFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read directories regardless of permission bits")
	}
	directory := t.TempDir()
	contents := "# Evidence\n\nSee output.log.\n"
	for name, data := range map[string]string{"evidence.md": contents, "output.log": "support"} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// WalkDir visits output.log before the unreadable directory.
	unreadable := filepath.Join(directory, "unreadable")
	if err := os.Mkdir(unreadable, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(unreadable, 0o700); err != nil {
			t.Error(err)
		}
	})
	result, err := readEvidence(t, directory)
	if err != nil {
		t.Fatal(err)
	}
	if want := summarize(t, contents); result.summary != want {
		t.Fatalf("summary = %q, want %q", result.summary, want)
	}
}

func TestReadAddsNoNoteWithoutReferencedFiles(t *testing.T) {
	directory := t.TempDir()
	contents := "# Evidence\n\nNothing to attach.\n![screen](screens/screen.png) PR-worthy\n"
	if err := os.WriteFile(filepath.Join(directory, "evidence.md"), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	writeEvidenceImage(t, filepath.Join(directory, "screens", "screen.png"))
	if err := os.WriteFile(filepath.Join(directory, "unreferenced.log"), []byte("support"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := readEvidence(t, directory)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(result.summary, "Local-only supporting files") {
		t.Fatalf("summary = %q, want no local-only note", result.summary)
	}
}

func TestReadKeepsSummaryTextWhenFilesExist(t *testing.T) {
	contents := "# Evidence\n\nSee support.log.\n"
	withoutFiles := t.TempDir()
	withFiles := t.TempDir()
	for _, directory := range []string{withoutFiles, withFiles} {
		if err := os.WriteFile(filepath.Join(directory, "evidence.md"), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(withFiles, "support.log"), []byte("support"), 0o600); err != nil {
		t.Fatal(err)
	}
	without, err := readEvidence(t, withoutFiles)
	if err != nil {
		t.Fatal(err)
	}
	with, err := readEvidence(t, withFiles)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(with.summary, without.summary+"\nLocal-only supporting files") {
		t.Fatalf("summary with files = %q, without files = %q", with.summary, without.summary)
	}
}

func TestReadSelectsOnlyPRWorthyLocalImages(t *testing.T) {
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

	result, err := readEvidence(t, directory)
	if err != nil || !result.recorded {
		t.Fatalf("readEvidence() = (%#v, %v), want recorded Evidence without error", result, err)
	}
	want := []tracker.PullRequestEvidenceImage{{
		Path: filepath.Join(directory, "screens", "dashboard.png"), Alt: "Dashboard",
	}, {
		Path: filepath.Join(directory, "screens", "overview wide.png"), Alt: "Overview",
	}}
	if !reflect.DeepEqual(result.images, want) || len(result.imageNotices) != 3 {
		t.Fatalf("PR-worthy images = %#v, notices = %v; want %#v and three remote path notices", result.images, result.imageNotices, want)
	}
	for _, expected := range []string{"Remote", "Protocol relative", "Query", "not a local Evidence file"} {
		if !strings.Contains(strings.Join(result.imageNotices, "\n"), expected) {
			t.Errorf("image notices = %v, want %q", result.imageNotices, expected)
		}
	}
}

func TestReadRejectsInvalidMarkedImagePaths(t *testing.T) {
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

	result, err := readEvidence(t, directory)
	if err != nil || !result.recorded || len(result.images) != 0 || len(result.imageNotices) != 6 {
		t.Fatalf("readEvidence() = (%#v, %v), want six actionable image notices and no uploads", result, err)
	}
	for _, expected := range []string{
		"Absolute", "must be relative", "Traversal", "escapes", "Text", "not an image",
		"Symlink", "resolves outside", "Hash", "contains #", "Malformed", "invalid URL escape",
	} {
		if !strings.Contains(strings.Join(result.imageNotices, "\n"), expected) {
			t.Errorf("image notices = %v, want %q", result.imageNotices, expected)
		}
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

func TestSummarizeEvidenceSkipsFencedCodeAndEmptyEvidence(t *testing.T) {
	t.Run("fenced code is omitted from structured summary", func(t *testing.T) {
		contents := "# Evidence\n\n- What was exercised: the publication parser.\n" +
			"```markdown\n- Outcome: fake result from an example\n```\n" +
			"- Outcome: pass\n"
		summary := summarize(t, contents)
		if !strings.Contains(summary, "Exercised: the publication parser.") ||
			!strings.Contains(summary, "Outcome: pass") ||
			strings.Contains(summary, "fake result") {
			t.Fatalf("Evidence summary = %q, want real fields and no fenced code", summary)
		}
	})

	t.Run("fenced code and headings produce the empty result", func(t *testing.T) {
		contents := "# Evidence\n\n## Example\n```text\nonly example content\n```\n"
		if got := summarize(t, contents); got != "evidence.md is empty." {
			t.Fatalf("summarize(t, ) = %q, want the empty Evidence result", got)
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
			got := summarize(t, "# Evidence\n\n"+test.line+"\n")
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

func TestSummarizeEvidenceKeepsMultilineContinuationAndSplitsExercises(t *testing.T) {
	contents := "# Evidence\n\n## Exercise: CLI\n" +
		"- What was exercised: the CLI output.\n\n" +
		"The second output line was also checked.\n" +
		"- Outcome: pass\n\n" +
		"## Exercise: API\n" +
		"- What was exercised: the HTTP response.\n" +
		"- Outcome: pass\n"
	summary := summarize(t, contents)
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
	got := summarize(t, contents)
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
	if got, want := summarize(t, contents), "- step one\n- step two"; got != want {
		t.Fatalf("Evidence summary = %q, want %q", got, want)
	}
}

func TestSummarizeEvidenceStartsExerciseOnHeadingWithoutExercisedField(t *testing.T) {
	contents := "# Evidence\n\n## Exercise: CLI\n" +
		"- What was exercised: the command output.\n" +
		"- Outcome: pass\n\n" +
		"## Exercise: API\n" +
		"- How it was exercised: made an HTTP request.\n" +
		"- Outcome: pass\n"
	got := strings.Split(summarize(t, contents), "\n")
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
	summary := summarize(t, contents)
	if !strings.Contains(summary, "Outcome: not exercised the service was unavailable in this environment.") {
		t.Fatalf("Evidence summary = %q, want standalone reason attached to outcome", summary)
	}
}

func TestSummarizeEvidenceRendersLocalLinksAsPlainText(t *testing.T) {
	contents := "Full output: [integration.log](integration.log).\n" +
		"Docs: [docs](https://example.com/docs).\n" +
		"See [run log](<logs/integration output.log> \"full output\"), [](<reports/latest.txt>), " +
		"[outcome](#outcome), []( #outcome), [mail](mailto:user@example.com) and [custom](task:result).\n"
	got := summarize(t, contents)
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
	if got := summarize(t, contents); got != want {
		t.Fatalf("Evidence summary = %q, want bracketed text preserved and local definitions removed", got)
	}
}

func TestSummarizeEvidencePreservesUnreferencedBracketedDefinitions(t *testing.T) {
	contents := "[Image omitted: screenshot]: screen output omitted\n" +
		"[PASS]: passed the quality checks\n"
	want := "[Image omitted: screenshot]: screen output omitted\n[PASS]: passed the quality checks"
	if got := summarize(t, contents); got != want {
		t.Fatalf("Evidence summary = %q, want bracketed text unchanged", got)
	}
}

func TestSummarizeEvidenceRemovesUnusedLocalReferenceDefinitions(t *testing.T) {
	contents := "Status: pass\n[local]: logs/run.log\n[remote]: https://example.com/run.log\n" +
		"[duplicate]: https://example.com/first.log\n[duplicate]: logs/second.log\n"
	want := "Status: pass\n[remote]: https://example.com/run.log\n[duplicate]: https://example.com/first.log"
	if got := summarize(t, contents); got != want {
		t.Fatalf("Evidence summary = %q, want unused local definition removed and remote definition retained", got)
	}
}

func TestSummarizeEvidenceRendersLocalReferenceLinksAsPlainText(t *testing.T) {
	contents := "Use [logs][local] and [docs][remote].\n" +
		"[local]: <logs/integration.log> \"run output\"\n" +
		"[remote]: https://example.com/docs \"documentation\"\n"
	got := summarize(t, contents)
	if !strings.Contains(got, "Use logs and [docs][remote].") ||
		strings.Contains(got, "[local]:") || !strings.Contains(got, `[remote]: https://example.com/docs "documentation"`) {
		t.Fatalf("Evidence summary = %q, want local reference as label and remote definition retained", got)
	}
}

func TestSummarizeEvidenceKeepsLinksInCodeUnchanged(t *testing.T) {
	contents := "Example: `[relative](integration.log)`\n\n" +
		"Long code: `open\n[relative](integration.log)` and literal \\[relative](integration.log).\n\n" +
		"```markdown\n[relative](integration.log)\n```\n"
	got := summarize(t, contents)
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
			if got := summarize(t, test.contents); got != test.want {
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
			if got, want := summarize(t, test.contents), "visible"; got != want {
				t.Fatalf("Evidence summary = %q, want link after legacy fence closer %q", got, want)
			}
		})
	}
}

func TestSummarizeEvidenceKeepsLegacyFenceSummaryWithRemoteLinks(t *testing.T) {
	contents := "before\n~~~\ninside\n~~~\n[docs](https://example.com/docs)\nafter"
	want := "before\n~~~\ninside\n~~~\n[docs](https://example.com/docs)\nafter"
	if got := summarize(t, contents); got != want {
		t.Fatalf("Evidence summary = %q, want remote links to preserve legacy fence summary %q", got, want)
	}
}

func TestSummarizeEvidenceRendersLocalFenceOpenerLinkAsPlainText(t *testing.T) {
	contents := "before\n~~~[log](integration.log)\ninside\n~~~\nafter"
	want := "before\n~~~log\ninside\n~~~\nafter"
	if got := summarize(t, contents); got != want {
		t.Fatalf("Evidence summary = %q, want fence opener link label without local target %q", got, want)
	}
}

func TestSummarizeEvidenceRewritesLocalTildeFenceLinkWithoutDroppingBlock(t *testing.T) {
	contents := "before\n~~~\n[log](integration.log)\n~~~\nafter"
	want := "before\n~~~\nlog\n~~~\nafter"
	if got := summarize(t, contents); got != want {
		t.Fatalf("Evidence summary = %q, want local link as text with tilde block retained %q", got, want)
	}
}

func TestSummarizeEvidenceRewritesLocalReferenceInsideTildeFence(t *testing.T) {
	contents := "~~~\n[log][local]\n~~~\n[local]: logs/run.log"
	if got, want := summarize(t, contents), "~~~\nlog\n~~~"; got != want {
		t.Fatalf("Evidence summary = %q, want local reference as text and tilde block retained %q", got, want)
	}
}

func TestSummarizeEvidenceKeepsOutcomeAndBoundsSummary(t *testing.T) {
	contents := "# Evidence\n\n## Exercise: long detail\n" +
		"- **What was exercised:** " + strings.Repeat("verbose detail ", 500) + "\n" +
		"- **Outcome:** not exercised — local runtime service is unavailable.\n"
	summary := checkedEvidenceSummary(t, contents)
	if !strings.Contains(summary, "Outcome: not exercised — local runtime service is unavailable.") {
		t.Fatalf("Evidence summary = %q, want the not-exercised reason", summary)
	}
	content := strings.TrimSuffix(summary, "\n_Remaining fields of this exercise omitted._")
	if len([]rune(content)) > summaryRuneLimit(t) {
		t.Fatalf("Evidence summary content length = %d, want at most %d runes", len([]rune(content)), summaryRuneLimit(t))
	}
	if len(summary) >= len(contents) {
		t.Fatalf("Evidence summary length = %d, want less than source length %d", len(summary), len(contents))
	}
}

func TestSummarizeEvidenceExerciseOmissionKeepsWholeExercises(t *testing.T) {
	// Adapted from the four Verification exercises in igorrochap/syl PR #387.
	// The fourth exercise is extended to cross the new 6000-rune cap.
	contents := "# Evidence\n" +
		"\n" +
		"\n" +
		"## Exercise: 1\n" +
		"- Outcome: pass. The CLI test also passes `--only=grilling,,tdd` and checks for the clear `skill name cannot be empty` error without changing files.\n" +
		"- What was exercised: `sync --all --only grilling`, `sync --check --only grilling`, and `sync --only does-not-exist`.\n" +
		"- How it was exercised: Ran the built CLI in an isolated initialized project. For the update, moved both `grilling` and `tdd` aside. For the check, also moved `implement` aside. Compared full project file hashes before and after the invalid-name command.\n" +
		"- What was observed: The update installed only `grilling`; `tdd` stayed aside. The check exited 0 with one unchanged skill. The unknown name exited 1 with its name in the error and identical before/after file hashes. See ac1.log, ac3.log, ac4.log, before-ac4.txt, and after-ac4.txt.\n" +
		"\n" +
		"## Exercise: 2\n" +
		"- Outcome: pass.\n" +
		"- What was exercised: Comma-separated `--only tdd,implement` with `--dry-run`, and `--all --overwrite-local --only grilling` with another locally edited skill.\n" +
		"- How it was exercised: Ran both commands in isolated CLI projects and compared skill contents before and after.\n" +
		"- What was observed: Dry-run listed only `implement` and `tdd` and exited 0. Overwrite restored `grilling` to its vendored content while preserving the local `tdd` edit. `--diff --only grilling` failed with Cobra's mutual-exclusion error. See dry-run.log, overwrite.log, and diff-only.log.\n" +
		"\n" +
		"## Exercise: 3\n" +
		"- Outcome: pass.\n" +
		"- What was exercised: Sync with `Only: []string{\"grilling\"}` and `Interactive: true` while both `grilling` and `tdd` were missing.\n" +
		"- How it was exercised: TestSyncOnlyLimitsInteractiveMultiSelect drives `Sync` with the TUI input and asserts the output and resulting files contain only the named skill. Ran with `go test ./internal/initializer -run TestSyncOnlyLimitsInteractiveMultiSelect -count=1`.\n" +
		"- What was observed: The interactive run installed `grilling`; `tdd` remained absent and did not appear in the output.\n" +
		"\n" +
		"## Exercise: 4\n" +
		"- Outcome: pass.\n" +
		"- What was exercised: scripts/quality.sh.\n" +
		"- How it was exercised: Ran the complete project quality entry point after the review corrections.\n" +
		"- What was observed: Format, vet, style, complexity, coverage, tests, and architecture passed. " + strings.Repeat("gate details ", 400)
	got := checkedEvidenceSummary(t, contents)
	want := "- Outcome: pass. The CLI test also passes `--only=grilling,,tdd` and checks for the clear `skill name cannot be empty` error without changing files.\n" +
		"  - Exercised: `sync --all --only grilling`, `sync --check --only grilling`, and `sync --only does-not-exist`.\n" +
		"  - How: Ran the built CLI in an isolated initialized project. For the update, moved both `grilling` and `tdd` aside. For the check, also moved `implement` aside. Compared full project file hashes before and after the invalid-name command.\n" +
		"  - Observed: The update installed only `grilling`; `tdd` stayed aside. The check exited 0 with one unchanged skill. The unknown name exited 1 with its name in the error and identical before/after file hashes. See ac1.log, ac3.log, ac4.log, before-ac4.txt, and after-ac4.txt.\n" +
		"- Outcome: pass.\n" +
		"  - Exercised: Comma-separated `--only tdd,implement` with `--dry-run`, and `--all --overwrite-local --only grilling` with another locally edited skill.\n" +
		"  - How: Ran both commands in isolated CLI projects and compared skill contents before and after.\n" +
		"  - Observed: Dry-run listed only `implement` and `tdd` and exited 0. Overwrite restored `grilling` to its vendored content while preserving the local `tdd` edit. `--diff --only grilling` failed with Cobra's mutual-exclusion error. See dry-run.log, overwrite.log, and diff-only.log.\n" +
		"- Outcome: pass.\n" +
		"  - Exercised: Sync with `Only: []string{\"grilling\"}` and `Interactive: true` while both `grilling` and `tdd` were missing.\n" +
		"  - How: TestSyncOnlyLimitsInteractiveMultiSelect drives `Sync` with the TUI input and asserts the output and resulting files contain only the named skill. Ran with `go test ./internal/initializer -run TestSyncOnlyLimitsInteractiveMultiSelect -count=1`.\n" +
		"  - Observed: The interactive run installed `grilling`; `tdd` remained absent and did not appear in the output.\n" +
		"_1 more exercise(s) omitted. The full Evidence is in the local Run record._"
	if got != want {
		t.Fatalf("whole exercise summary differs from expected output (%d vs %d bytes)", len(got), len(want))
	}
}

func TestSummarizeEvidenceExactLimitAndUnstructuredOmission(t *testing.T) {
	exact := strings.Repeat("x", summaryRuneLimit(t))
	if got := checkedEvidenceSummary(t, exact); got != exact {
		t.Fatalf("exact-limit summary changed: length=%d", len([]rune(got)))
	}
	got := checkedEvidenceSummary(t, strings.Repeat("a", 3000)+"\n"+strings.Repeat("b", 3000)+"\nlast")
	if !strings.HasSuffix(got, "_2 more line(s) omitted. The full Evidence is in the local Run record._") || strings.Contains(got, "last") {
		t.Fatalf("unstructured summary = %q, want whole-line omission marker", got)
	}
}

func TestSummarizeEvidenceExactLimitExerciseAndMultilineTruncation(t *testing.T) {
	value := strings.Repeat("x", 5989)
	contents := "# Evidence\n\n## Exercise: exact\n- Outcome: " + value + "\n"
	full := "- Outcome: " + value
	if len([]rune(full)) != summaryRuneLimit(t) {
		t.Fatal("bad exact exercise fixture")
	}
	if got := checkedEvidenceSummary(t, contents); got != full {
		t.Fatalf("exact exercise changed: %d runes", len([]rune(got)))
	}

	exhausted := checkedEvidenceSummary(t, contents+"- What was observed: omitted\n")
	if exhausted != full+"\n_Remaining fields of this exercise omitted._" {
		t.Fatal("expected the full outcome and the remaining fields marker")
	}

	multiline := "# Evidence\n\n## Exercise: multiline\n- Outcome: pass\n- How it was exercised: " + strings.Repeat("step ", 1500) + "\n  - " + strings.Repeat("continued ", 100) + "\n- What was observed: later field\n"
	got := checkedEvidenceSummary(t, multiline)
	if !strings.HasSuffix(got, " [2556 characters omitted]\n_Remaining fields of this exercise omitted._") {
		t.Fatalf("multiline truncation invalid: %q", got)
	}
}

func TestSummarizeEvidenceTruncatesOversizedExerciseFieldsInOrder(t *testing.T) {
	contents := "# Evidence\n\n## Exercise: large\n" +
		"- Outcome: pass\n" +
		"- What was exercised: " + strings.Repeat("work ", 1400) + "\n" +
		"- How it was exercised: " + strings.Repeat("step ", 1400) + "\n" +
		"- What was observed: done\n"
	got := checkedEvidenceSummary(t, contents)
	if !strings.HasPrefix(got, "- Outcome: pass\n  - Exercised:") || !strings.Contains(got, " [") ||
		!strings.Contains(got, " characters omitted]") || !strings.HasSuffix(got, "_Remaining fields of this exercise omitted._") {
		t.Fatalf("oversized exercise summary = %q", got)
	}
}

func TestSummarizeEvidenceTruncatesFieldOutsideCodeSpan(t *testing.T) {
	kept := strings.Repeat("plain ", 980) + "`complete span`"
	tail := " `" + strings.Repeat("code ", 220) + strings.Repeat("x", 7000-len(kept)-1103) + "`"
	value := kept + tail
	if len([]rune(value)) != 7000 {
		t.Fatal("How fixture must contain 7000 runes")
	}
	got := checkedEvidenceSummary(t, "- How it was exercised: "+value)
	want := "- How: " + kept + " [1105 characters omitted]"
	if got != want {
		t.Fatalf("unexpected cut or count, summary ends with %q", got[max(0, len(got)-60):])
	}
}

func TestSummarizeEvidenceKeepsLabelWhenNoFieldWordsFit(t *testing.T) {
	got := checkedEvidenceSummary(t, "- Outcome: pass\n- How it was exercised: "+strings.Repeat("x", 7000))
	if got != "- Outcome: pass\n  - How: [7000 characters omitted]" {
		t.Fatalf("unexpected label-only field: %q", got)
	}
}

func checkedEvidenceSummary(t *testing.T, contents string) string {
	t.Helper()
	summary := summarize(t, contents)
	assertEvidenceSummaryLinesAreSafe(t, summary)
	body, _, _ := strings.Cut(summary, "\n_Remaining fields of this exercise omitted._")
	body, _, _ = strings.Cut(body, "\n_1 more exercise(s) omitted.")
	body, _, _ = strings.Cut(body, "\n_2 more line(s) omitted.")
	if len([]rune(body)) > summaryRuneLimit(t) {
		t.Errorf("summary content exceeds rune limit: %d", len([]rune(body)))
	}
	return summary
}

func assertEvidenceSummaryLinesAreSafe(t *testing.T, summary string) {
	t.Helper()
	for _, line := range strings.Split(summary, "\n") {
		if strings.HasSuffix(line, "…") {
			t.Errorf("summary line ends with ellipsis: %q", line)
		}
		if strings.Count(line, "`")%2 != 0 {
			t.Errorf("summary line has an odd backtick count: %q", line)
		}
	}
}

func summaryRuneLimit(t *testing.T) int {
	t.Helper()
	low, high := 1, 1
	for summarize(t, strings.Repeat("x", high)) == strings.Repeat("x", high) {
		low = high
		high *= 2
	}
	for low+1 < high {
		mid := low + (high-low)/2
		if summarize(t, strings.Repeat("x", mid)) == strings.Repeat("x", mid) {
			low = mid
		} else {
			high = mid
		}
	}
	return low
}
