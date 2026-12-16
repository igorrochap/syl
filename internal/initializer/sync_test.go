package initializer

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/igorrochap/syl/internal/ui"
)

func TestSyncReportHasPlainAndStyledGoldens(t *testing.T) {
	root := t.TempDir()
	writeLocalSyncSkillFiles(t, root, map[string][]byte{"SKILL.md": []byte("old\n")})
	report := syncReport{
		skills: []syncSkill{
			{manifest: manifestSkill{Name: "core-skill", Classification: "core"}, status: syncMissingCore},
			{manifest: manifestSkill{Name: "optional-skill", Classification: "optional"}, status: syncMissingOptional},
			{manifest: manifestSkill{Name: "moved-skill"}, status: syncVendoredMovedForward},
			{
				manifest:  manifestSkill{Name: "local-skill"},
				status:    syncLocallyModified,
				installed: skillSnapshot{Files: map[string][]byte{"SKILL.md": []byte("old\n")}},
				vendored:  skillSnapshot{Files: map[string][]byte{"SKILL.md": []byte("new\n")}},
			},
		},
		extra: []string{"project-skill"},
	}

	for _, test := range []struct {
		name  string
		color bool
	}{
		{name: "plain"},
		{name: "styled", color: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			renderer := ui.New(&output, ui.Caps{Color: test.color, Width: 120, Unicode: true})
			if err := writeSyncReport(renderer, root, report); err != nil {
				t.Fatal(err)
			}
			assertInitializerGolden(t, "sync-"+test.name+".golden", output.Bytes())
		})
	}
}

func TestSyncDecisionPromptHasPlainAndStyledGoldens(t *testing.T) {
	skill := syncSkill{
		manifest:  manifestSkill{Name: "local-skill"},
		status:    syncLocallyModified,
		installed: skillSnapshot{Files: map[string][]byte{"SKILL.md": []byte("old\n")}},
		vendored:  skillSnapshot{Files: map[string][]byte{"SKILL.md": []byte("new\n")}},
	}

	for _, test := range syncGoldenModes() {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			renderer := ui.New(&output, ui.Caps{Color: test.color, Width: 120, Unicode: true})
			decision, err := promptSyncDecision(bufio.NewReader(strings.NewReader("keep\n")), renderer, &output, skill)
			if err != nil {
				t.Fatal(err)
			}
			if decision != syncKeep {
				t.Fatalf("decision = %q, want %q", decision, syncKeep)
			}
			assertInitializerGolden(t, "sync-decision-"+test.name+".golden", output.Bytes())
		})
	}
}

func TestSyncReportForNoInstalledSkillsHasPlainAndStyledGoldens(t *testing.T) {
	for _, test := range syncGoldenModes() {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			renderer := ui.New(&output, ui.Caps{Color: test.color, Width: 120, Unicode: true})
			if err := writeSyncReport(renderer, t.TempDir(), syncReport{}); err != nil {
				t.Fatal(err)
			}
			assertInitializerGolden(t, "sync-empty-"+test.name+".golden", output.Bytes())
		})
	}
}

func TestSyncCompletionMessagesHavePlainAndStyledGoldens(t *testing.T) {
	for _, test := range syncGoldenModes() {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			renderer := ui.New(&output, ui.Caps{Color: test.color, Width: 120, Unicode: true})
			if err := renderer.Text("Skills are up to date."); err != nil {
				t.Fatal(err)
			}
			assertInitializerGolden(t, "sync-up-to-date-"+test.name+".golden", output.Bytes())
		})
	}

	for _, test := range syncGoldenModes() {
		t.Run("updated/"+test.name, func(t *testing.T) {
			var output bytes.Buffer
			renderer := ui.New(&output, ui.Caps{Color: test.color, Width: 120, Unicode: true})
			root := t.TempDir()
			report := syncReport{lock: skillsLock{Version: 1, Skills: make(map[string]string)}}
			skill := syncSkill{
				manifest: manifestSkill{Name: "updated-skill"},
				vendored: makeSkillSnapshot(map[string][]byte{"SKILL.md": []byte("vendored\n")}),
			}
			if err := applySkillUpdate(root, renderer, &report, &skill); err != nil {
				t.Fatal(err)
			}
			assertInitializerGolden(t, "sync-updated-"+test.name+".golden", output.Bytes())
		})
	}
}

func TestSyncRunsReportAndAppliesCoreSkills(t *testing.T) {
	root := t.TempDir()
	var output bytes.Buffer
	if err := Sync(root, SyncOptions{Output: &output, All: true}); err != nil {
		t.Fatal(err)
	}

	output.Reset()
	if err := Sync(root, SyncOptions{Output: &output}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Skills are up to date.") {
		t.Fatalf("sync output = %q, want up-to-date message", output.String())
	}
	output.Reset()
	if err := Sync(root, SyncOptions{Output: &output, DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Skills: ") || !strings.Contains(output.String(), "Skills are up to date.") {
		t.Fatalf("sync --dry-run output = %q, want report and up-to-date message", output.String())
	}
}

func TestSyncCheckReturnsDriftAfterSkillChanges(t *testing.T) {
	root := fullySyncedProject(t)
	var output bytes.Buffer
	if err := Sync(root, SyncOptions{Output: &output, Check: true}); err != nil {
		t.Fatalf("Sync(check) on unchanged skills = %v, want nil", err)
	}
	if !strings.Contains(output.String(), "Skills: ") {
		t.Fatalf("Sync(check) output = %q, want sync report", output.String())
	}

	path := filepath.Join(root, ".agents", "skills", "implement", "SKILL.md")
	if err := os.WriteFile(path, []byte("local edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Sync(root, SyncOptions{Output: io.Discard, Check: true}); !errors.Is(err, ErrSyncDrift) {
		t.Fatalf("Sync(check) on changed skill = %v, want %v", err, ErrSyncDrift)
	}
}

func TestSyncPreservesProjectVerifyRecipe(t *testing.T) {
	root := t.TempDir()
	recipePath := writeProjectVerifyRecipe(t, root)

	if err := Sync(root, SyncOptions{Output: io.Discard, All: true}); err != nil {
		t.Fatalf("Sync() error = %v", err)
	}
	assertProjectVerifyRecipeUnchanged(t, recipePath)
}

func TestSyncPromptsForLocallyModifiedSkill(t *testing.T) {
	root, skillName := locallyModifiedSyncProject(t)
	var output bytes.Buffer
	if err := Sync(root, SyncOptions{Input: strings.NewReader("keep\n"), Output: &output}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Decision for "+skillName) {
		t.Fatalf("sync output = %q, want decision prompt", output.String())
	}
}

func TestSyncAllHandlesLocallyModifiedSkillsWithoutPrompt(t *testing.T) {
	for _, overwriteLocal := range []bool{false, true} {
		name := "keep"
		if overwriteLocal {
			name = "overwrite"
		}
		t.Run(name, func(t *testing.T) {
			root, _ := locallyModifiedSyncProject(t)
			if err := Sync(root, SyncOptions{
				Input: syncReadError{}, Output: io.Discard, All: true, OverwriteLocal: overwriteLocal,
			}); err != nil {
				t.Fatalf("Sync(--all) error = %v, want no prompt", err)
			}
		})
	}
}

func TestSyncAllReportsKeptLocalEditWriteErrors(t *testing.T) {
	root, skillName := locallyModifiedSyncProject(t)
	writer := &syncFailOnWriter{needle: "Kept local edits in " + skillName}
	if err := Sync(root, SyncOptions{Output: writer, All: true}); err == nil {
		t.Fatal("Sync(--all) error = nil, want kept-line write error")
	}
}

func TestSyncRequiresADecisionForLocallyModifiedSkill(t *testing.T) {
	root, _ := locallyModifiedSyncProject(t)
	var output bytes.Buffer
	if err := Sync(root, SyncOptions{Input: strings.NewReader(""), Output: &output}); err == nil {
		t.Fatal("Sync() error = nil, want missing decision error")
	}
}

func TestSyncPropagatesRendererErrors(t *testing.T) {
	t.Run("report", func(t *testing.T) {
		writer := &syncFailAtWriter{failAt: 1}
		if err := Sync(t.TempDir(), SyncOptions{Output: writer, DryRun: true}); err == nil {
			t.Fatal("Sync() error = nil, want report write error")
		}
	})

	t.Run("up to date", func(t *testing.T) {
		root := fullySyncedProject(t)
		writer := &syncFailOnWriter{needle: "Skills are up to date."}
		if err := Sync(root, SyncOptions{Output: writer}); err == nil {
			t.Fatal("Sync() error = nil, want completion write error")
		}
	})
}

func TestReconcileSyncLockUpdatesAndRemovesEntries(t *testing.T) {
	root := t.TempDir()
	report := syncReport{
		lock: skillsLock{Version: 1, Skills: map[string]string{
			"changed": "old-hash",
			"missing": "missing-hash",
			"present": "present-hash",
		}},
		skills: []syncSkill{
			{manifest: manifestSkill{Name: "changed"}, status: syncUnchanged, present: true, vendored: skillSnapshot{Hash: "new-hash"}},
			{manifest: manifestSkill{Name: "missing"}, status: syncMissingCore},
			{manifest: manifestSkill{Name: "present"}, status: syncLocallyModified, present: true},
		},
	}

	if err := reconcileSyncLock(root, &report); err != nil {
		t.Fatal(err)
	}
	if err := reconcileSyncLock(root, &report); err != nil {
		t.Fatal(err)
	}
	lock, _, err := readSkillsLock(root)
	if err != nil {
		t.Fatal(err)
	}
	if lock.Skills["changed"] != "new-hash" {
		t.Fatalf("changed lock hash = %q, want new-hash", lock.Skills["changed"])
	}
	if _, ok := lock.Skills["missing"]; ok {
		t.Fatal("missing skill lock entry was not removed")
	}
	if lock.Skills["present"] != "present-hash" {
		t.Fatalf("present lock hash = %q, want present-hash", lock.Skills["present"])
	}
}

func TestApplySkillUpdatePropagatesErrors(t *testing.T) {
	skill := syncSkill{
		manifest: manifestSkill{Name: "updated-skill"},
		vendored: makeSkillSnapshot(map[string][]byte{"SKILL.md": []byte("vendored\n")}),
	}

	t.Run("update", func(t *testing.T) {
		root := t.TempDir()
		if err := os.Symlink("target", filepath.Join(root, ".agents")); err != nil {
			t.Fatal(err)
		}
		report := syncReport{lock: skillsLock{Version: 1, Skills: make(map[string]string)}}
		renderer := ui.New(io.Discard, ui.Caps{Width: 120, Unicode: true})
		if err := applySkillUpdate(root, renderer, &report, &skill); err == nil {
			t.Fatal("applySkillUpdate() error = nil, want update error")
		}
	})

	t.Run("render", func(t *testing.T) {
		root := t.TempDir()
		writer := &syncFailAtWriter{failAt: 1}
		renderer := ui.New(writer, ui.Caps{Width: 120, Unicode: true})
		report := syncReport{lock: skillsLock{Version: 1, Skills: make(map[string]string)}}
		if err := applySkillUpdate(root, renderer, &report, &skill); err == nil {
			t.Fatal("applySkillUpdate() error = nil, want renderer error")
		}
	})
}

func TestWriteSyncReportPropagatesErrors(t *testing.T) {
	root := t.TempDir()
	writeLocalSyncSkillFiles(t, root, map[string][]byte{"SKILL.md": []byte("old\n")})
	localSkill := syncSkill{
		manifest:  manifestSkill{Name: "local-skill"},
		status:    syncLocallyModified,
		installed: skillSnapshot{Files: map[string][]byte{"SKILL.md": []byte("old\n")}},
		vendored:  skillSnapshot{Files: map[string][]byte{"SKILL.md": []byte("new\n")}},
	}
	tests := []struct {
		name   string
		report syncReport
		failAt int
	}{
		{name: "counts", failAt: 1},
		{name: "safe updates", report: syncReport{skills: []syncSkill{{manifest: manifestSkill{Name: "skill"}, status: syncMissingCore}}}, failAt: 2},
		{name: "local group", report: syncReport{skills: []syncSkill{localSkill}}, failAt: 2},
		{name: "local skill", report: syncReport{skills: []syncSkill{localSkill}}, failAt: 3},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			writer := &syncFailAtWriter{failAt: test.failAt}
			renderer := ui.New(writer, ui.Caps{Width: 120, Unicode: true})
			if err := writeSyncReport(renderer, root, test.report); err == nil {
				t.Fatalf("writeSyncReport() error = nil, want write failure at call %d", test.failAt)
			}
		})
	}
}

func TestSyncReportUsesNumstatAndRemovesTemporaryDirectory(t *testing.T) {
	root := t.TempDir()
	tempRoot := t.TempDir()
	t.Setenv("TMPDIR", tempRoot)
	writeLocalSyncSkillFiles(t, root, map[string][]byte{"SKILL.md": []byte("old\n")})
	skill := syncSkill{
		manifest:  manifestSkill{Name: "local-skill"},
		status:    syncLocallyModified,
		installed: skillSnapshot{Files: map[string][]byte{"SKILL.md": []byte("old\n")}},
		vendored:  skillSnapshot{Files: map[string][]byte{"SKILL.md": []byte("new\nadded\n")}},
	}
	var output bytes.Buffer
	renderer := ui.New(&output, ui.Caps{Width: 120, Unicode: true})
	if err := writeSyncReport(renderer, root, syncReport{skills: []syncSkill{skill}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "SKILL.md (+2 −1)") {
		t.Fatalf("sync report = %q, want git numstat line counts", output.String())
	}
	entries, err := os.ReadDir(tempRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("temporary directory entries = %v, want none", entries)
	}
}

func TestSyncReportWithoutGitListsChangedFilesWithoutCounts(t *testing.T) {
	root, skillName := locallyModifiedSyncProject(t)
	t.Setenv("PATH", t.TempDir())
	var output bytes.Buffer
	if err := Sync(root, SyncOptions{Output: &output, DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), skillName) || !strings.Contains(output.String(), "SKILL.md") || strings.Contains(output.String(), "+1") || strings.Contains(output.String(), "−1") {
		t.Fatalf("sync report = %q, want filename without line counts", output.String())
	}
}

func TestSyncReportUsesGitNumstatForAddedDeletedAndRenamedFiles(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is unavailable")
	}
	root := t.TempDir()
	installed := map[string][]byte{
		"SKILL.md":        []byte("before\n"),
		"refs/removed.md": []byte("removed\n"),
		"refs/old.md":     []byte("identical\n"),
		"refs/changed.md": []byte("old line\n"),
		"refs/crlf.md":    []byte("line\r\n"),
		"refs/não.md":     []byte("local file\n"),
	}
	vendored := map[string][]byte{
		"SKILL.md":        []byte("after\nadded\n"),
		"refs/added.md":   []byte("line one\nline two\n"),
		"refs/renamed.md": []byte("identical\n"),
		"refs/changed.md": []byte("new line\nextra line\n"),
		"refs/crlf.md":    []byte("line\n"),
	}
	writeLocalSyncSkillFiles(t, root, installed)
	skill := syncSkill{
		manifest:  manifestSkill{Name: "local-skill"},
		status:    syncLocallyModified,
		installed: makeSkillSnapshot(installed),
		vendored:  makeSkillSnapshot(vendored),
	}
	var output bytes.Buffer
	renderer := ui.New(&output, ui.Caps{Width: 160, Unicode: true})
	if err := writeSyncReport(renderer, root, syncReport{skills: []syncSkill{skill}}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"SKILL.md (+2 −1)",
		"refs/added.md (+2 −0)",
		"refs/removed.md (+0 −1)",
		"refs/old.md (+0 −1)",
		"refs/renamed.md (+1 −0)",
		"refs/changed.md (+2 −1)",
		"refs/crlf.md (+1 −1)",
		"refs/não.md (+0 −1)",
	} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("sync report = %q, want %q", output.String(), want)
		}
	}
}

func writeLocalSyncSkillFiles(t *testing.T, projectRoot string, files map[string][]byte) {
	t.Helper()
	root := filepath.Join(projectRoot, ".agents", "skills", "local-skill")
	for relative, contents := range files {
		path := filepath.Join(root, filepath.FromSlash(relative))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, contents, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPromptSyncDecisionHandlesInvalidAndDiffInputs(t *testing.T) {
	skill := syncSkill{
		manifest:  manifestSkill{Name: "local-skill"},
		status:    syncLocallyModified,
		installed: skillSnapshot{Files: map[string][]byte{"SKILL.md": []byte("old\n")}},
		vendored:  skillSnapshot{Files: map[string][]byte{"SKILL.md": []byte("new\n")}},
	}
	var output bytes.Buffer
	renderer := ui.New(&output, ui.Caps{Width: 120, Unicode: true})
	decision, err := promptSyncDecision(bufio.NewReader(strings.NewReader("invalid\ndiff\nkeep\n")), renderer, &output, skill)
	if err != nil {
		t.Fatal(err)
	}
	if decision != syncKeep {
		t.Fatalf("decision = %q, want %q", decision, syncKeep)
	}
	if !strings.Contains(output.String(), "Choose update") || !strings.Contains(output.String(), "@@ -1 +1 @@") {
		t.Fatalf("prompt output = %q, want invalid-choice message and diff", output.String())
	}
}

func TestPromptSyncDecisionPropagatesRendererErrors(t *testing.T) {
	tests := []struct {
		name   string
		skill  syncSkill
		failAt int
	}{
		{name: "warning", skill: syncSkill{manifest: manifestSkill{Name: "local"}, status: syncLocallyModified}, failAt: 1},
		{name: "prompt", skill: syncSkill{manifest: manifestSkill{Name: "missing"}, status: syncMissingCore}, failAt: 1},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			writer := &syncFailAtWriter{failAt: test.failAt}
			renderer := ui.New(writer, ui.Caps{Width: 120, Unicode: true})
			if _, err := promptSyncDecision(bufio.NewReader(strings.NewReader("keep\n")), renderer, writer, test.skill); err == nil {
				t.Fatal("promptSyncDecision() error = nil, want renderer error")
			}
		})
	}
}

func TestReadSyncDecisionHandlesReadOutcomes(t *testing.T) {
	skill := syncSkill{
		manifest:  manifestSkill{Name: "local-skill"},
		installed: skillSnapshot{Files: map[string][]byte{"SKILL.md": []byte("old\n")}},
		vendored:  skillSnapshot{Files: map[string][]byte{"SKILL.md": []byte("new\n")}},
	}
	tests := []struct {
		name       string
		input      io.Reader
		output     io.Writer
		want       syncDecision
		handled    bool
		wantErr    bool
		wantOutput string
	}{
		{name: "diff", input: strings.NewReader("diff\n"), wantOutput: "@@ -1 +1 @@"},
		{name: "diff eof", input: strings.NewReader("diff"), wantErr: true, wantOutput: "@@ -1 +1 @@"},
		{name: "update", input: strings.NewReader("update\n"), want: syncUpdate, handled: true},
		{name: "keep", input: strings.NewReader("keep\n"), want: syncKeep, handled: true},
		{name: "invalid", input: strings.NewReader("invalid\n")},
		{name: "eof", input: strings.NewReader(""), wantErr: true},
		{name: "read error", input: syncReadError{}, wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			output := test.output
			if output == nil {
				output = &bytes.Buffer{}
			}
			decision, handled, err := readSyncDecision(bufio.NewReader(test.input), output, skill)
			if (err != nil) != test.wantErr {
				t.Fatalf("readSyncDecision() error = %v, want error %t", err, test.wantErr)
			}
			if decision != test.want || handled != test.handled {
				t.Fatalf("readSyncDecision() = (%q, %t), want (%q, %t)", decision, handled, test.want, test.handled)
			}
			if test.wantOutput != "" {
				if got := output.(*bytes.Buffer).String(); !strings.Contains(got, test.wantOutput) {
					t.Fatalf("diff output = %q, want %q", got, test.wantOutput)
				}
			}
		})
	}
}

func TestWriteGitSkillDiffUsesUnifiedHunksAndRelativePaths(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is unavailable")
	}
	skill := syncSkill{
		manifest:  manifestSkill{Name: "local-skill"},
		installed: skillSnapshot{Files: map[string][]byte{"SKILL.md": []byte("old\n")}},
		vendored:  skillSnapshot{Files: map[string][]byte{"SKILL.md": []byte("new\n")}},
	}
	var output bytes.Buffer
	if err := writeGitSkillDiff(git, &output, skill); err != nil {
		t.Fatal(err)
	}
	plain := output.String()
	for _, color := range []string{"\x1b[1m", "\x1b[m", "\x1b[36m", "\x1b[31m", "\x1b[32m"} {
		plain = strings.ReplaceAll(plain, color, "")
	}
	for _, want := range []string{"diff --git a/local-skill/SKILL.md b/local-skill/SKILL.md", "@@ -1 +1 @@", "-old", "+new"} {
		if !strings.Contains(plain, want) {
			t.Errorf("git diff = %q, want %q", output.String(), want)
		}
	}
	if strings.Contains(plain, "syl-sync-") {
		t.Fatalf("git diff contains a temporary or project path: %q", output.String())
	}
}

func TestSyncDiffFiltersSkillsAndReportsUnchangedNames(t *testing.T) {
	root := fullySyncedProject(t)
	implementPath := filepath.Join(root, ".agents", "skills", "implement", "SKILL.md")
	if err := os.WriteFile(implementPath, []byte("local implement change\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := SyncDiff(root, []string{"implement"}, &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "@@") || strings.Contains(output.String(), "grilling") {
		t.Fatalf("named diff output = %q", output.String())
	}
	output.Reset()
	if err := SyncDiff(root, []string{"close-issue"}, &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "close-issue is unchanged") {
		t.Fatalf("unchanged diff output = %q", output.String())
	}
	if err := SyncDiff(root, []string{"does-not-exist"}, &output); err == nil || !strings.Contains(err.Error(), "does-not-exist") {
		t.Fatalf("unknown skill error = %v", err)
	}
	output.Reset()
	if err := SyncDiff(root, nil, &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "local implement change") || strings.Count(output.String(), "diff --git a/implement/") != 1 || strings.Contains(output.String(), "name: go-style") {
		t.Fatalf("all diff output = %q", output.String())
	}
}

func TestSyncDiffReportsMissingGit(t *testing.T) {
	root, _ := locallyModifiedSyncProject(t)
	t.Setenv("PATH", t.TempDir())
	var output bytes.Buffer
	err := SyncDiff(root, nil, &output)
	if !errors.Is(err, errSyncDiffGitUnavailable) || output.Len() != 0 {
		t.Fatalf("SyncDiff() error = %v, output = %q", err, output.String())
	}
}

func TestSyncDiffPromptWithoutGitRePrompts(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	skill := syncSkill{manifest: manifestSkill{Name: "local-skill"}, status: syncLocallyModified}
	var output bytes.Buffer
	renderer := ui.New(&output, ui.Caps{Width: 120, Unicode: true})
	decision, err := promptSyncDecision(bufio.NewReader(strings.NewReader("d\nkeep\n")), renderer, &output, skill)
	if err != nil || decision != syncKeep {
		t.Fatalf("promptSyncDecision() = (%q, %v), want keep with no error", decision, err)
	}
	if strings.Count(output.String(), "git not found; diffs unavailable") != 1 || strings.Count(output.String(), "Decision for local-skill") != 2 {
		t.Fatalf("prompt output = %q, want one notice and a second prompt", output.String())
	}
}

func TestWriteGitSkillDiffPreservesCRLFDifferences(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is unavailable")
	}
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "core.autocrlf")
	t.Setenv("GIT_CONFIG_VALUE_0", "true")
	skill := syncSkill{
		manifest:  manifestSkill{Name: "local-skill"},
		installed: skillSnapshot{Files: map[string][]byte{"SKILL.md": []byte("line\r\n")}},
		vendored:  skillSnapshot{Files: map[string][]byte{"SKILL.md": []byte("line\n")}},
	}
	var output bytes.Buffer
	if err := writeGitSkillDiff(git, &output, skill); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "@@") {
		t.Fatalf("CRLF-only diff has no hunk: %q", output.String())
	}
}

func TestGitSyncDiffAcceptsPagerPipeCloseOnly(t *testing.T) {
	for _, test := range []struct {
		signal  string
		wantErr bool
	}{{signal: "PIPE"}, {signal: "TERM", wantErr: true}} {
		t.Run(test.signal, func(t *testing.T) {
			workspace := t.TempDir()
			git := filepath.Join(t.TempDir(), "git")
			if err := os.WriteFile(git, []byte("#!/bin/sh\nkill -"+test.signal+" $$\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			err := runGitSyncDiff(git, workspace, io.Discard, "local-skill")
			if (err != nil) != test.wantErr {
				t.Fatalf("runGitSyncDiff() error = %v, want error %t", err, test.wantErr)
			}
		})
	}
}

func fullySyncedProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := Sync(root, SyncOptions{Output: io.Discard, All: true}); err != nil {
		t.Fatal(err)
	}
	return root
}

func locallyModifiedSyncProject(t *testing.T) (string, string) {
	t.Helper()
	root := fullySyncedProject(t)
	manifest, err := readSkillManifest()
	if err != nil {
		t.Fatal(err)
	}
	var skillName string
	for _, skill := range manifest.Skills {
		if skill.Classification == "core" {
			skillName = skill.Name
			break
		}
	}
	if skillName == "" {
		t.Fatal("manifest has no core skill")
	}
	path := filepath.Join(root, ".agents", "skills", skillName, "SKILL.md")
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(contents, []byte("\nlocal change\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	return root, skillName
}

type syncFailAtWriter struct {
	failAt int
	writes int
	output bytes.Buffer
}

func (w *syncFailAtWriter) Write(value []byte) (int, error) {
	w.writes++
	if w.writes == w.failAt {
		return 0, errors.New("write failed")
	}
	return w.output.Write(value)
}

type syncFailOnWriter struct {
	needle string
	output bytes.Buffer
}

func (w *syncFailOnWriter) Write(value []byte) (int, error) {
	if bytes.Contains(value, []byte(w.needle)) {
		return 0, errors.New("write failed")
	}
	return w.output.Write(value)
}

type syncReadError struct{}

func (syncReadError) Read([]byte) (int, error) {
	return 0, errors.New("read failed")
}

func syncGoldenModes() []struct {
	name  string
	color bool
} {
	return []struct {
		name  string
		color bool
	}{
		{name: "plain"},
		{name: "styled", color: true},
	}
}
