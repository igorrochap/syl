package initializer

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/igorrochap/syl/internal/tui"
	"github.com/igorrochap/syl/internal/ui"
)

type SyncOptions struct {
	Input          io.Reader
	Output         io.Writer
	DryRun         bool
	Check          bool
	All            bool
	OverwriteLocal bool
	Interactive    bool
	Only           []string
}

// ErrSyncDrift signals that check mode found at least one skill that needs action.
var ErrSyncDrift = errors.New("skill drift detected")

// SyncDiff prints Git diffs for the named skills, or every differing skill.
func SyncDiff(projectRoot string, names []string, output io.Writer) error {
	report, err := makeSyncReport(projectRoot)
	if err != nil {
		return err
	}
	selected, err := selectSyncSkills(report, names)
	if err != nil {
		return err
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return errSyncDiffGitUnavailable
	}
	return writeSyncDiffs(defaultSyncDiffOutput(output), git, report, selected)
}

func selectSyncSkills(report syncReport, names []string) (map[string]bool, error) {
	known := make(map[string]bool, len(report.skills))
	for _, skill := range report.skills {
		known[skill.manifest.Name] = true
	}
	selected := make(map[string]bool, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil, errors.New("skill name cannot be empty")
		}
		if !known[name] {
			return nil, fmt.Errorf("unknown skill %s", name)
		}
		selected[name] = true
	}
	return selected, nil
}

func defaultSyncDiffOutput(output io.Writer) io.Writer {
	if output == nil {
		return io.Discard
	}
	return output
}

func writeSyncDiffs(output io.Writer, git string, report syncReport, selected map[string]bool) error {
	for _, skill := range report.skills {
		if len(selected) > 0 && !selected[skill.manifest.Name] {
			continue
		}
		if err := writeSyncDiff(output, git, skill, len(selected) > 0); err != nil {
			return err
		}
	}
	return nil
}

func writeSyncDiff(output io.Writer, git string, skill syncSkill, named bool) error {
	if skill.status == syncMissingOptional && !named {
		return nil
	}
	if skill.status == syncUnchanged {
		if !named {
			return nil
		}
		_, err := fmt.Fprintf(output, "%s is unchanged.\n", skill.manifest.Name)
		return err
	}
	return writeGitSkillDiff(git, output, skill)
}

type syncSkill struct {
	manifest  manifestSkill
	status    string
	installed skillSnapshot
	vendored  skillSnapshot
	present   bool
}

type syncReport struct {
	skills     []syncSkill
	extra      []string
	lock       skillsLock
	lockExists bool
}

type syncReportCounts struct {
	unchanged       int
	safeUpdates     int
	locallyModified int
	missingOptional int
	extra           int
}

const (
	syncUnchanged            = "unchanged"
	syncMissingCore          = "missing core"
	syncMissingOptional      = "missing optional"
	syncVendoredMovedForward = "differing (vendored-moved-forward)"
	syncLocallyModified      = "differing (locally-modified)"
)

var errSyncDiffGitUnavailable = errors.New("git not found; diffs unavailable")

// Sync compares the project's installed skills with the embedded canonical set
// and applies only the decisions made for differing skills.
func Sync(projectRoot string, options SyncOptions) error {
	if options.Output == nil {
		options.Output = io.Discard
	}
	report, err := makeSyncReport(projectRoot)
	if err != nil {
		return err
	}
	if err := filterSyncReport(&report, options.Only); err != nil {
		return err
	}
	renderer := ui.New(options.Output, ui.DetectCaps(options.Output))
	if err := writeSyncReport(renderer, projectRoot, report); err != nil {
		return err
	}
	if options.Check {
		return checkSyncReport(report)
	}
	if options.DryRun {
		return finishSyncDryRun(renderer, report)
	}
	needsInteractiveTerminal := !options.All && !options.Interactive && len(actionableSyncSkills(report)) > 0
	if needsInteractiveTerminal {
		return errors.New("sync needs a terminal; use --check or --all")
	}
	return applySync(projectRoot, options, renderer, &report)
}

func checkSyncReport(report syncReport) error {
	if allSkillsUnchanged(report) {
		return nil
	}
	return ErrSyncDrift
}

func filterSyncReport(report *syncReport, names []string) error {
	if len(names) == 0 {
		return nil
	}
	selected, err := selectSyncSkills(*report, names)
	if err != nil {
		return err
	}
	filtered := make([]syncSkill, 0, len(selected))
	for _, skill := range report.skills {
		if selected[skill.manifest.Name] {
			filtered = append(filtered, skill)
		}
	}
	report.skills = filtered
	report.extra = nil
	return nil
}

func applySync(projectRoot string, options SyncOptions, renderer *ui.Renderer, report *syncReport) error {
	_, lockExists, err := readSkillsLock(projectRoot)
	if err != nil {
		return err
	}
	report.lockExists = lockExists
	changed, err := applySyncDecisions(projectRoot, options, renderer, report)
	if err != nil {
		return err
	}
	if err := reconcileSyncLock(projectRoot, report); err != nil {
		return err
	}
	moved, err := removeLegacySkillRecords(projectRoot)
	if err != nil {
		return err
	}
	if moved {
		if err := renderer.Text(legacySkillsLockMovedMessage); err != nil {
			return err
		}
	}
	if !changed && allSkillsUnchanged(*report) {
		if err := renderer.Text("Skills are up to date."); err != nil {
			return err
		}
	}
	return nil
}

func finishSyncDryRun(renderer *ui.Renderer, report syncReport) error {
	if !allSkillsUnchanged(report) {
		return nil
	}
	return renderer.Text("Skills are up to date.")
}

func applySyncDecisions(projectRoot string, options SyncOptions, renderer *ui.Renderer, report *syncReport) (bool, error) {
	if !options.All {
		return promptSyncDecisions(projectRoot, options, renderer, report)
	}
	changed := false
	for index := range report.skills {
		skill := &report.skills[index]
		if !requiresSyncDecision(*skill) {
			continue
		}
		update, err := decideAllSyncUpdate(options, renderer, *skill)
		if err != nil {
			return false, err
		}
		if !update {
			continue
		}
		if err := applySkillUpdate(projectRoot, renderer, report, skill); err != nil {
			return false, err
		}
		changed = true
	}
	return changed, nil
}

func promptSyncDecisions(projectRoot string, options SyncOptions, renderer *ui.Renderer, report *syncReport) (bool, error) {
	skills := actionableSyncSkills(*report)
	if len(skills) == 0 {
		return false, nil
	}
	answers, err := tui.RunWithRenderer(options.Input, options.Output, []tui.PromptSpec{syncSelectionPrompt(skills)}, nil, promptRenderer(ui.DetectCaps(options.Output)))
	if err != nil {
		return false, err
	}
	return applySyncSelection(projectRoot, renderer, report, answers["skills"].Selected)
}

func syncSelectionPrompt(skills []syncSkill) tui.PromptSpec {
	names := make([]string, 0, len(skills))
	labels := make(map[string]string, len(skills))
	var defaults []string
	for _, skill := range skills {
		name := skill.manifest.Name
		names = append(names, name)
		labels[name] = fmt.Sprintf("%s — %s", name, skill.status)
		if skill.status == syncMissingCore || skill.status == syncVendoredMovedForward {
			defaults = append(defaults, name)
		}
	}
	return tui.PromptSpec{
		Key: "skills", Label: "Select skills to update", Kind: tui.MultiPrompt,
		Options: names, OptionLabels: labels, DefaultSelected: defaults,
		Hint:          "Space toggles; d shows diff; Enter applies selected skills; arrows navigate.",
		CancelMessage: "sync cancelled",
		OnDiff:        func(name string) (string, error) { return syncSkillDiff(skills, name) },
	}
}

func syncSkillDiff(skills []syncSkill, name string) (string, error) {
	git, err := exec.LookPath("git")
	if err != nil {
		return errSyncDiffGitUnavailable.Error(), nil
	}
	var diff strings.Builder
	skill, err := syncSkillNamed(skills, name)
	if err != nil {
		return "", err
	}
	if err := writeGitSkillDiff(git, &diff, skill); err != nil {
		return "", err
	}
	return diff.String(), nil
}

func applySyncSelection(projectRoot string, renderer *ui.Renderer, report *syncReport, selectedNames []string) (bool, error) {
	selected := make(map[string]bool, len(selectedNames))
	for _, name := range selectedNames {
		selected[name] = true
	}
	changed := false
	for index := range report.skills {
		skill := &report.skills[index]
		if !selected[skill.manifest.Name] {
			continue
		}
		if err := applySkillUpdate(projectRoot, renderer, report, skill); err != nil {
			return false, err
		}
		changed = true
	}
	return changed, nil
}

func actionableSyncSkills(report syncReport) []syncSkill {
	var skills []syncSkill
	for _, skill := range report.skills {
		if skill.status != syncUnchanged {
			skills = append(skills, skill)
		}
	}
	return skills
}

func syncSkillNamed(skills []syncSkill, name string) (syncSkill, error) {
	for _, skill := range skills {
		if skill.manifest.Name == name {
			return skill, nil
		}
	}
	return syncSkill{}, fmt.Errorf("unknown skill %s", name)
}

func requiresSyncDecision(skill syncSkill) bool {
	return skill.status != syncUnchanged && skill.status != syncMissingOptional
}

func decideAllSyncUpdate(options SyncOptions, renderer *ui.Renderer, skill syncSkill) (bool, error) {
	if skill.status == syncLocallyModified {
		if options.OverwriteLocal {
			return true, nil
		}
		return false, renderer.Text(fmt.Sprintf("Kept local edits in %s (use --overwrite-local to replace)", skill.manifest.Name))
	}
	return true, nil
}

func applySkillUpdate(projectRoot string, renderer *ui.Renderer, report *syncReport, skill *syncSkill) error {
	if err := updateSkill(projectRoot, *skill); err != nil {
		return err
	}
	message := fmt.Sprintf("Updated skill %s to the vendored version.", skill.manifest.Name)
	if !skill.present {
		message = fmt.Sprintf("Installed skill %s from the vendored version.", skill.manifest.Name)
	}
	if err := renderer.Text(message); err != nil {
		return err
	}
	skill.installed = skill.vendored
	skill.present = true
	skill.status = syncUnchanged
	report.lock.Skills[skill.manifest.Name] = skill.vendored.Hash
	if err := writeSkillsLock(projectRoot, report.lock); err != nil {
		return err
	}
	report.lockExists = true
	return nil
}

func reconcileSyncLock(projectRoot string, report *syncReport) error {
	lockDirty := !report.lockExists
	for _, skill := range report.skills {
		if syncLockNeedsVendoredHash(report.lock, skill) {
			report.lock.Skills[skill.manifest.Name] = skill.vendored.Hash
			lockDirty = true
		}
		if syncLockNeedsRemoval(report.lock, skill) {
			delete(report.lock.Skills, skill.manifest.Name)
			lockDirty = true
		}
	}
	if !lockDirty {
		return nil
	}
	if err := writeSkillsLock(projectRoot, report.lock); err != nil {
		return err
	}
	report.lockExists = true
	return nil
}

func syncLockNeedsVendoredHash(lock skillsLock, skill syncSkill) bool {
	return skill.status == syncUnchanged && lock.Skills[skill.manifest.Name] != skill.vendored.Hash
}

func syncLockNeedsRemoval(lock skillsLock, skill syncSkill) bool {
	if skill.present {
		return false
	}
	_, ok := lock.Skills[skill.manifest.Name]
	return ok
}

func makeSyncReport(projectRoot string) (syncReport, error) {
	manifest, err := readSkillManifest()
	if err != nil {
		return syncReport{}, err
	}
	lock, _, err := readSkillsLock(projectRoot)
	if err != nil {
		return syncReport{}, err
	}
	installedNames, err := installedSkillNames(projectRoot)
	if err != nil {
		return syncReport{}, err
	}
	installed := make(map[string]bool, len(installedNames))
	for _, name := range installedNames {
		installed[name] = true
	}

	report := syncReport{lock: lock}
	vendoredNames := make(map[string]bool, len(manifest.Skills))
	for _, manifestSkill := range manifest.Skills {
		vendoredNames[manifestSkill.Name] = true
		vendored, err := vendoredSkillSnapshot(manifestSkill.Name)
		if err != nil {
			return syncReport{}, err
		}
		skill := syncSkill{manifest: manifestSkill, vendored: vendored}
		if !installed[manifestSkill.Name] {
			if manifestSkill.Classification == "core" {
				skill.status = syncMissingCore
			} else {
				skill.status = syncMissingOptional
			}
			report.skills = append(report.skills, skill)
			continue
		}

		installedSnapshot, err := installedSkillSnapshot(projectRoot, manifestSkill.Name)
		if err != nil {
			return syncReport{}, err
		}
		skill.installed = installedSnapshot
		skill.present = true
		switch {
		case snapshotsEqual(installedSnapshot, vendored):
			skill.status = syncUnchanged
		case lock.Skills[manifestSkill.Name] != "" && installedSnapshot.Hash == lock.Skills[manifestSkill.Name] && installedSnapshot.Hash != vendored.Hash:
			skill.status = syncVendoredMovedForward
		default:
			skill.status = syncLocallyModified
		}
		report.skills = append(report.skills, skill)
	}
	for _, name := range installedNames {
		if !vendoredNames[name] {
			report.extra = append(report.extra, name)
		}
	}
	return report, nil
}

func writeSyncReport(renderer *ui.Renderer, projectRoot string, report syncReport) error {
	counts, safeUpdates, locallyModified := summarizeSyncReport(report)
	if err := renderer.Text(formatSyncCounts(counts)); err != nil {
		return err
	}
	if err := writeSafeSyncUpdates(renderer, safeUpdates); err != nil {
		return err
	}
	return writeLocallyModifiedSyncSkills(renderer, projectRoot, locallyModified)
}

func summarizeSyncReport(report syncReport) (syncReportCounts, []syncSkill, []syncSkill) {
	var counts syncReportCounts
	var safeUpdates, locallyModified []syncSkill
	for _, skill := range report.skills {
		switch skill.status {
		case syncUnchanged:
			counts.unchanged++
		case syncMissingCore, syncVendoredMovedForward:
			counts.safeUpdates++
			safeUpdates = append(safeUpdates, skill)
		case syncLocallyModified:
			counts.locallyModified++
			locallyModified = append(locallyModified, skill)
		case syncMissingOptional:
			counts.missingOptional++
		}
	}
	counts.extra = len(report.extra)
	return counts, safeUpdates, locallyModified
}

func writeSafeSyncUpdates(renderer *ui.Renderer, skills []syncSkill) error {
	if len(skills) == 0 {
		return nil
	}
	if err := renderer.Text("  Safe updates (vendored moved forward)"); err != nil {
		return err
	}
	return renderer.Text("    " + syncSkillNames(skills))
}

func writeLocallyModifiedSyncSkills(renderer *ui.Renderer, projectRoot string, skills []syncSkill) error {
	if len(skills) == 0 {
		return nil
	}
	if err := renderer.Text("  Locally modified (your edits would be overwritten)"); err != nil {
		return err
	}
	for _, skill := range skills {
		files, err := syncChangedFiles(projectRoot, skill)
		if err != nil {
			return err
		}
		for _, file := range files {
			if err := renderer.Text("    " + skill.manifest.Name + "  " + file); err != nil {
				return err
			}
		}
	}
	return nil
}

func formatSyncCounts(counts syncReportCounts) string {
	var values []string
	if counts.unchanged > 0 {
		values = append(values, fmt.Sprintf("%d unchanged", counts.unchanged))
	}
	if counts.safeUpdates > 0 {
		values = append(values, fmt.Sprintf("%d safe updates", counts.safeUpdates))
	}
	if counts.locallyModified > 0 {
		values = append(values, fmt.Sprintf("%d locally modified", counts.locallyModified))
	}
	if counts.missingOptional > 0 {
		values = append(values, fmt.Sprintf("%d missing optional (not installed)", counts.missingOptional))
	}
	if counts.extra > 0 {
		values = append(values, fmt.Sprintf("%d extra (untouched)", counts.extra))
	}
	if len(values) == 0 {
		return "Skills: no skills"
	}
	return "Skills: " + strings.Join(values, " · ")
}

func syncSkillNames(skills []syncSkill) string {
	names := make([]string, 0, len(skills))
	for _, skill := range skills {
		names = append(names, skill.manifest.Name)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

func syncChangedFiles(projectRoot string, skill syncSkill) (files []string, err error) {
	paths := changedSyncPaths(skill)
	git, err := exec.LookPath("git")
	if err != nil {
		return paths, nil
	}
	temporary, err := writeVendoredSyncTemp(skill)
	if err != nil {
		return nil, err
	}
	defer func() {
		if cleanupErr := os.RemoveAll(temporary); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("remove temporary vendored skill: %w", cleanupErr))
		}
	}()
	installed := filepath.Join(projectRoot, ".agents", "skills", skill.manifest.Name)
	output, err := runSyncNumstat(git, installed, temporary, skill.manifest.Name)
	if err != nil {
		return nil, err
	}
	lineCounts := parseSyncNumstat(output, installed, temporary)
	files = make([]string, 0, len(paths))
	for _, path := range paths {
		counts, hasLineCounts := lineCounts[path]
		if !hasLineCounts {
			files = append(files, path)
			continue
		}
		files = append(files, fmt.Sprintf("%s (+%d −%d)", path, counts.added, counts.removed))
	}
	return files, nil
}

func changedSyncPaths(skill syncSkill) []string {
	paths := make(map[string]bool, len(skill.installed.Files)+len(skill.vendored.Files))
	for path := range skill.installed.Files {
		paths[path] = true
	}
	for path := range skill.vendored.Files {
		paths[path] = true
	}
	orderedPaths := make([]string, 0, len(paths))
	for path := range paths {
		installed, installedOK := skill.installed.Files[path]
		vendored, vendoredOK := skill.vendored.Files[path]
		if installedOK != vendoredOK || !bytes.Equal(installed, vendored) {
			orderedPaths = append(orderedPaths, path)
		}
	}
	sort.Strings(orderedPaths)
	return orderedPaths
}

func writeVendoredSyncTemp(skill syncSkill) (string, error) {
	directory, err := os.MkdirTemp("", "syl-sync-report-")
	if err != nil {
		return "", fmt.Errorf("create temporary vendored skill: %w", err)
	}
	if err := writeSkillSnapshotFiles(directory, skill.vendored.Files); err != nil {
		cleanupErr := os.RemoveAll(directory)
		if cleanupErr != nil {
			return "", errors.Join(fmt.Errorf("write temporary vendored skill: %w", err), fmt.Errorf("remove incomplete temporary vendored skill: %w", cleanupErr))
		}
		return "", fmt.Errorf("write temporary vendored skill: %w", err)
	}
	return directory, nil
}

func writeSkillSnapshotFiles(directory string, files map[string][]byte) error {
	for relative, contents := range files {
		path := filepath.Join(directory, filepath.FromSlash(relative))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return fmt.Errorf("create snapshot directory for %s: %w", relative, err)
		}
		if err := os.WriteFile(path, contents, 0o644); err != nil {
			return fmt.Errorf("write snapshot file %s: %w", relative, err)
		}
	}
	return nil
}

func runSyncNumstat(git, installed, temporary, skillName string) ([]byte, error) {
	command := exec.Command(git, "-c", "core.autocrlf=false", "diff", "--no-index", "--numstat", "-z", "--no-renames", installed, temporary)
	output, err := command.Output()
	if err != nil {
		var exitError *exec.ExitError
		if !errors.As(err, &exitError) || exitError.ExitCode() != 1 {
			return nil, fmt.Errorf("count changed lines for skill %s: %w", skillName, err)
		}
	}
	return output, nil
}

type syncLineCounts struct {
	added   int
	removed int
}

func parseSyncNumstat(output []byte, installed, vendored string) map[string]syncLineCounts {
	parts := bytes.Split(output, []byte{0})
	lineCounts := make(map[string]syncLineCounts)
	for index := 0; index+2 < len(parts); index += 3 {
		counts, valid := parseNumstatCounts(string(parts[index]))
		if !valid {
			continue
		}
		path := syncNumstatRelativePath(parts[index+1], installed)
		if path == "" {
			path = syncNumstatRelativePath(parts[index+2], vendored)
		}
		if path != "" {
			lineCounts[path] = counts
		}
	}
	return lineCounts
}

func parseNumstatCounts(header string) (syncLineCounts, bool) {
	fields := strings.SplitN(strings.TrimSuffix(header, "\t"), "\t", 3)
	if len(fields) != 2 {
		return syncLineCounts{}, false
	}
	added, addedErr := strconv.Atoi(fields[0])
	removed, removedErr := strconv.Atoi(fields[1])
	if addedErr != nil || removedErr != nil {
		return syncLineCounts{}, false
	}
	return syncLineCounts{added: added, removed: removed}, true
}

func syncNumstatRelativePath(path []byte, root string) string {
	if string(path) == os.DevNull || string(path) == "/dev/null" {
		return ""
	}
	relative, err := filepath.Rel(root, filepath.FromSlash(string(path)))
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return ""
	}
	return filepath.ToSlash(relative)
}

func allSkillsUnchanged(report syncReport) bool {
	for _, skill := range report.skills {
		if skill.status != syncUnchanged && skill.status != syncMissingOptional {
			return false
		}
	}
	return true
}

func updateSkill(projectRoot string, skill syncSkill) error {
	destination, err := prepareSkillDestination(projectRoot, skill.manifest.Name)
	if err != nil {
		return err
	}
	staging, err := os.MkdirTemp(filepath.Dir(destination), ".sync-")
	if err != nil {
		return fmt.Errorf("stage skill %s: %w", skill.manifest.Name, err)
	}
	defer os.RemoveAll(staging)
	if err := writeSkillSnapshotFiles(staging, skill.vendored.Files); err != nil {
		return fmt.Errorf("stage skill %s: %w", skill.manifest.Name, err)
	}
	if err := os.RemoveAll(destination); err != nil {
		return fmt.Errorf("replace skill %s: %w", skill.manifest.Name, err)
	}
	if err := os.Rename(staging, destination); err != nil {
		return fmt.Errorf("install skill %s: %w", skill.manifest.Name, err)
	}
	return nil
}

func prepareSkillDestination(projectRoot, skillName string) (string, error) {
	if err := validateSkillsRoot(projectRoot); err != nil {
		return "", err
	}
	skillsRoot := filepath.Join(projectRoot, ".agents", "skills")
	if err := os.MkdirAll(skillsRoot, 0o755); err != nil {
		return "", fmt.Errorf("create .agents/skills: %w", err)
	}
	destination := filepath.Join(skillsRoot, skillName)
	if info, err := os.Lstat(destination); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", fmt.Errorf("installed skill %s is not a directory; resolve it manually", skillName)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("inspect installed skill %s: %w", skillName, err)
	}
	return destination, nil
}

func writeGitSkillDiff(git string, output io.Writer, skill syncSkill) (err error) {
	workspace, err := os.MkdirTemp("", "syl-sync-diff-")
	if err != nil {
		return fmt.Errorf("create temporary diff workspace: %w", err)
	}
	defer func() {
		if cleanupErr := os.RemoveAll(workspace); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("remove temporary diff workspace: %w", cleanupErr))
		}
	}()
	if err := prepareSyncDiffSides(workspace, skill); err != nil {
		return err
	}
	return runGitSyncDiff(git, workspace, output, skill.manifest.Name)
}

func prepareSyncDiffSides(workspace string, skill syncSkill) error {
	installed := filepath.Join(workspace, "a", skill.manifest.Name)
	if err := os.MkdirAll(installed, 0o755); err != nil {
		return fmt.Errorf("create temporary installed skill: %w", err)
	}
	if err := writeSkillSnapshotFiles(installed, skill.installed.Files); err != nil {
		return fmt.Errorf("write temporary installed skill: %w", err)
	}
	vendored := filepath.Join(workspace, "b", skill.manifest.Name)
	if err := os.MkdirAll(vendored, 0o755); err != nil {
		return fmt.Errorf("create temporary vendored skill: %w", err)
	}
	if err := writeSkillSnapshotFiles(vendored, skill.vendored.Files); err != nil {
		return fmt.Errorf("write temporary vendored skill: %w", err)
	}
	return nil
}

func runGitSyncDiff(git, workspace string, output io.Writer, skillName string) error {
	command := exec.Command(git, "--paginate", "-c", "core.autocrlf=false", "diff", "--no-index", "--unified=3", "--no-ext-diff", "--src-prefix=", "--dst-prefix=", "--", "a/"+skillName, "b/"+skillName)
	command.Dir = workspace
	command.Stdout = output
	command.Stderr = output
	err := command.Run()
	if err == nil {
		return nil
	}
	var exitError *exec.ExitError
	if errors.As(err, &exitError) {
		if exitError.ExitCode() == 1 || isGitDiffPagerPipeClose(exitError) {
			return nil
		}
	}
	return fmt.Errorf("diff skill %s: %w", skillName, err)
}

func isGitDiffPagerPipeClose(exitError *exec.ExitError) bool {
	status, ok := exitError.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() {
		return false
	}
	return status.Signal() == syscall.SIGPIPE
}
