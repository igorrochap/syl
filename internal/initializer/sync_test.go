package initializer

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/igorrochap/syl/internal/tui"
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
				present:  true,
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
	if err := Sync(root, SyncOptions{Input: strings.NewReader("\n"), Output: &output, Interactive: true}); err != nil {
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
	makeSyncSkillStale(t, root, "tdd")
	var output bytes.Buffer
	if err := Sync(root, SyncOptions{Input: strings.NewReader("\n"), Output: &output, Interactive: true}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "Decision for ") {
		t.Fatalf("sync output = %q, want no line-based prompt", output.String())
	}
	contents, err := os.ReadFile(filepath.Join(root, ".agents", "skills", skillName, "SKILL.md"))
	if err != nil || !strings.Contains(string(contents), "local change") {
		t.Fatalf("locally modified skill contents = %q, err = %v; want local edit kept", contents, err)
	}
	assertInstalledSkillMatchesVendored(t, root, "tdd")
	if _, err := os.Stat(filepath.Join(root, ".agents", "skills", "go-style")); !os.IsNotExist(err) {
		t.Fatalf("unchecked missing optional skill was installed: err = %v", err)
	}
}

func TestSyncMultiSelectAppliesSafeUpdatesAndSelectedOptionalSkill(t *testing.T) {
	root, locallyModifiedName := locallyModifiedSyncProject(t)
	optionalPath := filepath.Join(root, ".agents", "skills", "go-style")
	if err := os.RemoveAll(optionalPath); err != nil {
		t.Fatal(err)
	}
	makeSyncSkillStale(t, root, "tdd")

	report, err := makeSyncReport(root)
	if err != nil {
		t.Fatal(err)
	}
	actionable := actionableSyncSkills(report)
	optionalIndex := -1
	localIndex := -1
	for index, skill := range actionable {
		if skill.status == syncMissingOptional {
			optionalIndex = index
		}
		if skill.manifest.Name == locallyModifiedName {
			localIndex = index
		}
	}
	if optionalIndex < 0 || localIndex < 0 {
		t.Fatalf("test setup missing actionable skills: optional index %d, local index %d", optionalIndex, localIndex)
	}
	keys := strings.Repeat("\x1b[B", localIndex) + " "
	if optionalIndex > localIndex {
		keys += strings.Repeat("\x1b[B", optionalIndex-localIndex)
	} else {
		keys += strings.Repeat("\x1b[A", localIndex-optionalIndex)
	}
	input := strings.NewReader(keys + " \n")
	var output bytes.Buffer
	if err := Sync(root, SyncOptions{Input: input, Output: &output, Interactive: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(optionalPath, "SKILL.md")); err != nil {
		t.Fatalf("missing optional skill was not installed: %v", err)
	}
	if !strings.Contains(output.String(), "Installed skill go-style from the vendored version.") {
		t.Fatalf("sync output = %q, want installed optional skill message", output.String())
	}
	assertInstalledSkillMatchesVendored(t, root, locallyModifiedName)
	assertInstalledSkillMatchesVendored(t, root, "tdd")
	updatedLock, _, err := readSkillsLock(root)
	if err != nil || updatedLock.Skills["go-style"] == "" {
		t.Fatal("missing optional skill hash was not recorded in skills.lock")
	}
}

func TestSyncCancellingMultiSelectChangesNoFiles(t *testing.T) {
	root, _ := locallyModifiedSyncProject(t)
	path := filepath.Join(root, ".agents", "skills", "implement", "SKILL.md")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lockBefore, err := os.ReadFile(skillsLockPath(root))
	if err != nil {
		t.Fatal(err)
	}
	err = Sync(root, SyncOptions{Input: strings.NewReader("\x03"), Output: io.Discard, Interactive: true})
	if err == nil || err.Error() != "sync cancelled" {
		t.Fatalf("Sync() error = %v, want sync cancelled", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("cancelled sync changed project files")
	}
	lockAfter, err := os.ReadFile(skillsLockPath(root))
	if err != nil || !bytes.Equal(lockBefore, lockAfter) {
		t.Fatal("cancelled sync changed skills.lock")
	}
}

func TestSyncWithoutTerminalRequiresAllOrReadOnlyMode(t *testing.T) {
	root, _ := locallyModifiedSyncProject(t)
	path := filepath.Join(root, ".agents", "skills", "implement", "SKILL.md")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	err = Sync(root, SyncOptions{Output: io.Discard})
	if err == nil || err.Error() != "sync needs a terminal; use --check or --all" {
		t.Fatalf("Sync() error = %v, want terminal guidance", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("non-terminal sync changed project files")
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

func TestSyncOnlyLimitsInteractiveMultiSelect(t *testing.T) {
	root := fullySyncedProject(t)
	if err := os.RemoveAll(filepath.Join(root, ".agents", "skills", "grilling")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(root, ".agents", "skills", "tdd")); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := Sync(root, SyncOptions{Input: strings.NewReader("\n"), Output: &output, Interactive: true, Only: []string{"grilling"}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "grilling") || strings.Contains(output.String(), "tdd") {
		t.Fatalf("sync output = %q, want only grilling in report and prompt", output.String())
	}
	assertInstalledSkillMatchesVendored(t, root, "grilling")
	if _, err := os.Stat(filepath.Join(root, ".agents", "skills", "tdd")); !os.IsNotExist(err) {
		t.Fatalf("unnamed tdd skill was installed: err = %v", err)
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

func TestSyncSelectionDiffReportsMissingGitWithoutError(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	diff, err := syncSkillDiff([]syncSkill{{manifest: manifestSkill{Name: "local-skill"}}}, "local-skill")
	if err != nil || diff != "git not found; diffs unavailable" {
		t.Fatalf("syncSkillDiff() = (%q, %v), want unavailable message and no error", diff, err)
	}
}

func TestSyncSelectionDiffShowsGitDiffForHighlightedSkill(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is unavailable")
	}
	skill := syncSkill{
		manifest:  manifestSkill{Name: "highlighted-skill"},
		status:    syncLocallyModified,
		installed: makeSkillSnapshot(map[string][]byte{"SKILL.md": []byte("local version\n")}),
		vendored:  makeSkillSnapshot(map[string][]byte{"SKILL.md": []byte("vendored version\n")}),
		present:   true,
	}
	var views []tui.PromptView
	renderer := func(view tui.PromptView) string {
		views = append(views, view)
		return ""
	}
	answers, err := tui.RunWithRenderer(strings.NewReader("d\n"), &bytes.Buffer{}, []tui.PromptSpec{syncSelectionPrompt([]syncSkill{skill})}, nil, renderer)
	if err != nil {
		t.Fatal(err)
	}
	if len(answers["skills"].Selected) != 0 {
		t.Fatalf("selected skills after diff = %v, want no selection", answers["skills"].Selected)
	}
	var diffView *tui.PromptView
	for index := range views {
		if strings.Contains(views[index].Message, "diff --git a/highlighted-skill/SKILL.md") {
			diffView = &views[index]
			break
		}
	}
	if diffView == nil {
		t.Fatalf("prompt views = %#v, want real git diff for highlighted skill", views)
	}
	if len(diffView.Options) != 1 || !diffView.Options[0].Cursor || diffView.Options[0].Selected {
		t.Fatalf("option after diff = %#v, want same cursor and selection", diffView.Options)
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

func makeSyncSkillStale(t *testing.T, root, name string) {
	t.Helper()
	path := filepath.Join(root, ".agents", "skills", name, "SKILL.md")
	if err := os.WriteFile(path, []byte("previous vendored version\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lock, _, err := readSkillsLock(root)
	if err != nil {
		t.Fatal(err)
	}
	skill, err := installedSkillSnapshot(root, name)
	if err != nil {
		t.Fatal(err)
	}
	lock.Skills[name] = skill.Hash
	if err := writeSkillsLock(root, lock); err != nil {
		t.Fatal(err)
	}
}

func assertInstalledSkillMatchesVendored(t *testing.T, root, name string) {
	t.Helper()
	installed, err := installedSkillSnapshot(root, name)
	if err != nil {
		t.Fatalf("installedSkillSnapshot(%s): %v", name, err)
	}
	vendored, err := vendoredSkillSnapshot(name)
	if err != nil {
		t.Fatalf("vendoredSkillSnapshot(%s): %v", name, err)
	}
	if !snapshotsEqual(installed, vendored) {
		t.Fatalf("installed %s does not match vendored version", name)
	}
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
