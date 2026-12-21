package initializer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/tui"
	"github.com/igorrochap/syl/internal/ui"
	"github.com/igorrochap/syl/scripts"
	vendoredskills "github.com/igorrochap/syl/skills"
)

const (
	gitignoreEntry     = ".syl/runs/"
	qualityScriptPath  = "scripts/quality.sh"
	configRelativePath = ".syl/config.toml"
	minimalAgents      = "# Project instructions\n\nThis project is managed with syl.\n"
	probeTimeout       = 5 * time.Second
	noGitPlanHint      = "no git repo — use syl plan --no-remote until you add one"
)

var (
	harnessChoices = []string{"claude", "codex", "opencode"}
	remoteTrackers = []struct{ name, binary string }{{"github", "gh"}, {"gitlab", "glab"}}
	trackerChoices = []string{"github", "local", "gitlab"}
)

// OtherModelOption is the final model choice that opens a free-text prompt.
const OtherModelOption = "other…"

type skillManifest struct {
	Version int             `json:"version"`
	Skills  []manifestSkill `json:"skills"`
}

type manifestSkill struct {
	Name           string `json:"name"`
	Classification string `json:"classification"`
}

type initPlan struct {
	root                 string
	config               config.Config
	manifest             skillManifest
	installedSkills      []string
	createAgents         bool
	claudeLink           linkPlan
	claudeFileLink       linkPlan
	writeConfig          bool
	configExists         bool
	configChange         string
	writeSkillsLock      bool
	writeQualityScript   bool
	updateGitignore      bool
	changes              []string
	initialized          bool
	requiresConfirmation bool
}

// Options controls project initialization.
type Options struct {
	Yes        bool
	DryRun     bool
	ConfigPath string
	Issues     *string
	Reviews    *string
	Skills     []string
	Probe      func(string) ProbeResults
	seed       *config.Config
}

// ProbeResults records the environment checks made before init prompts.
type ProbeResults struct {
	HarnessUnavailable map[string]string
	TrackerUnavailable map[string]string
	RemoteChecked      bool
	GitRepository      bool
	OriginRemote       bool
}

type linkPlan struct {
	linkPath string
	target   string
	label    string
	replace  bool
	needed   bool
}

func initPromptSpecs(manifest skillManifest, probes ProbeResults, seed *config.Config) []tui.PromptSpec {
	optional := optionalSkillNames(manifest)
	defaults := configForSeed(seed)
	if seed == nil {
		defaults = applyAvailableInitDefaults(defaults, probes)
	}
	roles := config.NamedRoles(&defaults.Roles)
	recommendedRolesConfig := config.RecommendedRoles()
	recommendedRoles := config.NamedRoles(&recommendedRolesConfig)
	roleOptions := make([]string, 0, len(roles))
	selectedRoles := make([]string, 0, len(roles))
	for index, role := range roles {
		roleOptions = append(roleOptions, role.Name)
		if seed != nil && *role.Config != *recommendedRoles[index].Config {
			selectedRoles = append(selectedRoles, role.Name)
		}
	}
	issuesPrompt := trackerPromptSpec("tracker.issues", "Issues tracker", defaults.Tracker.Issues, probes)
	reviewsPrompt := trackerPromptSpec("tracker.reviews", "Review log", defaults.Tracker.Reviews, probes)
	specs := make([]tui.PromptSpec, 0, 13)
	if len(optional) > 0 {
		specs = append(specs, tui.PromptSpec{Key: "optional", Label: "Optional skills", Kind: tui.MultiPrompt, Options: optional})
	}
	specs = append(specs,
		issuesPrompt,
		reviewsPrompt,
		tui.PromptSpec{Key: "roles", Label: "Which roles do you want to customize?", Kind: tui.MultiPrompt, Options: roleOptions, DefaultSelected: selectedRoles},
	)
	return append(specs, rolePromptSpecs(roles, probes)...)
}

func applyAvailableInitDefaults(defaults config.Config, probes ProbeResults) config.Config {
	unavailableTrackers := trackerUnavailableNotes(probes)
	defaults.Tracker.Issues = config.Tracker(passingDefault(string(defaults.Tracker.Issues), trackerChoices, unavailableTrackers))
	defaults.Tracker.Reviews = config.Tracker(passingDefault(string(defaults.Tracker.Reviews), trackerChoices, unavailableTrackers))
	for _, role := range config.NamedRoles(&defaults.Roles) {
		harness := config.Harness(passingDefault(string(role.Config.Harness), harnessChoices, probes.HarnessUnavailable))
		if harness != role.Config.Harness {
			role.Config.Harness = harness
			role.Config.Model = config.Models(harness)[0]
		}
	}
	return defaults
}

func trackerPromptSpec(key, label string, defaultValue config.Tracker, probes ProbeResults) tui.PromptSpec {
	unavailable := trackerUnavailableNotes(probes)
	labels, hints := annotatedChoices(trackerChoices, unavailable)
	return tui.PromptSpec{
		Key: key, Label: label, Kind: tui.ChoicePrompt, Options: trackerChoices,
		OptionLabels: labels, OptionHints: hints,
		DefaultValue: string(defaultValue),
	}
}

func rolePromptSpecs(roles []config.NamedRole, probes ProbeResults) []tui.PromptSpec {
	specs := make([]tui.PromptSpec, 0, len(roles)*4)
	for _, role := range roles {
		specs = append(specs, rolePromptSpecsFor(role, probes)...)
	}
	return specs
}

func rolePromptSpecsFor(role config.NamedRole, probes ProbeResults) []tui.PromptSpec {
	name := role.Name
	roleDefaults := role.Config
	harnessKey := name + ".harness"
	modelKey := name + ".model"
	skip := func(answers map[string]tui.Answer) bool { return skipRolePrompt(answers, name) }
	harnessLabels, harnessHints := annotatedChoices(harnessChoices, probes.HarnessUnavailable)
	return []tui.PromptSpec{
		{
			Key: harnessKey, Label: name + " harness", Kind: tui.ChoicePrompt,
			Options: harnessChoices, OptionLabels: harnessLabels, OptionHints: harnessHints,
			DefaultValue: string(roleDefaults.Harness), Skip: skip,
		},
		{
			Key: modelKey, Label: name + " model", Kind: tui.ChoicePrompt,
			OptionsFor: func(answers map[string]tui.Answer) []string {
				models := config.Models(config.Harness(answers[harnessKey].Value))
				return append(models, OtherModelOption)
			},
			DefaultFor: func(answers map[string]tui.Answer) string {
				harness := config.Harness(answers[harnessKey].Value)
				if harness == roleDefaults.Harness {
					if !config.IsKnownModel(harness, roleDefaults.Model) {
						return OtherModelOption
					}
					return roleDefaults.Model
				}
				models := config.Models(harness)
				return models[0]
			},
			Skip: skip,
		},
		{Key: modelKey + ".other", Label: name + " model", Kind: tui.TextPrompt, Required: true, DefaultFor: func(answers map[string]tui.Answer) string {
			if config.Harness(answers[harnessKey].Value) != roleDefaults.Harness || config.IsKnownModel(roleDefaults.Harness, roleDefaults.Model) {
				return ""
			}
			return roleDefaults.Model
		}, Skip: func(answers map[string]tui.Answer) bool {
			return skip(answers) || answers[modelKey].Value != OtherModelOption
		}},
		{Key: name + ".effort", Label: name + " effort", Kind: tui.ChoicePrompt, Options: []string{"low", "medium", "high", "xhigh"}, DefaultValue: string(roleDefaults.Effort), Skip: skip},
	}
}

func annotatedChoices(choices []string, unavailable map[string]string) (map[string]string, map[string]string) {
	labels := make(map[string]string)
	hints := make(map[string]string)
	for _, choice := range choices {
		note := unavailable[choice]
		if note == "" {
			continue
		}
		labels[choice] = choice + "  (" + note + ")"
		hints[choice] = note
	}
	return labels, hints
}

func passingDefault(defaultValue string, choices []string, unavailable map[string]string) string {
	if unavailable[defaultValue] == "" {
		return defaultValue
	}
	for _, choice := range choices {
		if unavailable[choice] == "" {
			return choice
		}
	}
	return defaultValue
}

// ProbeEnvironment checks local Harness, Tracker, and remote availability.
func ProbeEnvironment(projectRoot string) ProbeResults {
	results := ProbeResults{
		HarnessUnavailable: make(map[string]string),
		TrackerUnavailable: make(map[string]string),
	}
	probeHarnesses(&results)
	probeTrackers(&results)
	probeProjectRemote(projectRoot, &results)
	return results
}

func probeHarnesses(results *ProbeResults) {
	for _, harness := range harnessChoices {
		if _, err := exec.LookPath(harness); err != nil {
			results.HarnessUnavailable[harness] = "not found on PATH"
		}
	}
}

func probeTrackers(results *ProbeResults) {
	for _, tracker := range remoteTrackers {
		if _, err := exec.LookPath(tracker.binary); err != nil {
			results.TrackerUnavailable[tracker.name] = tracker.binary + " not found on PATH"
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
		err := exec.CommandContext(ctx, tracker.binary, "auth", "status").Run()
		contextErr := ctx.Err()
		cancel()
		if err != nil {
			results.TrackerUnavailable[tracker.name] = trackerAuthNote(contextErr)
		}
	}
}

func trackerAuthNote(contextErr error) string {
	if errors.Is(contextErr, context.DeadlineExceeded) {
		return "auth status timed out"
	}
	return "not authenticated"
}

func probeProjectRemote(projectRoot string, results *ProbeResults) {
	results.RemoteChecked = true
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	rootErr := exec.CommandContext(ctx, "git", "-C", projectRoot, "rev-parse", "--is-inside-work-tree").Run()
	cancel()
	if rootErr != nil {
		return
	}
	results.GitRepository = true
	ctx, cancel = context.WithTimeout(context.Background(), probeTimeout)
	err := exec.CommandContext(ctx, "git", "-C", projectRoot, "remote", "get-url", "origin").Run()
	cancel()
	if err == nil {
		results.OriginRemote = true
	}
}

func trackerUnavailableNotes(probes ProbeResults) map[string]string {
	notes := make(map[string]string, len(remoteTrackers))
	for _, tracker := range remoteTrackers {
		note := probes.TrackerUnavailable[tracker.name]
		if !probes.RemoteChecked {
			if note != "" {
				notes[tracker.name] = note
			}
			continue
		}
		if !probes.GitRepository {
			note = joinProbeNotes(note, noGitPlanHint)
		} else if !probes.OriginRemote {
			note = joinProbeNotes(note, "no origin remote")
		}
		if note != "" {
			notes[tracker.name] = note
		}
	}
	return notes
}

func joinProbeNotes(notes ...string) string {
	var joined []string
	for _, note := range notes {
		if note != "" {
			joined = append(joined, note)
		}
	}
	return strings.Join(joined, "; ")
}

func skipRolePrompt(answers map[string]tui.Answer, role string) bool {
	return !slices.Contains(answers["roles"].Selected, role)
}

func runInitWizard(projectRoot string, input io.Reader, output io.Writer, manifest skillManifest, options Options, probes ProbeResults) (initPlan, bool, error) {
	var plan initPlan
	finalizer := func(answers map[string]tui.Answer) (tui.PromptSpec, bool, error) {
		projectConfig, optional := configFromAnswers(answers, options.seed)
		var err error
		plan, err = makeInitPlan(projectRoot, projectConfig, manifest, optional)
		if err != nil {
			return tui.PromptSpec{}, false, err
		}
		spec, askForConfirmation := initConfirmationPrompt(plan, options)
		return spec, askForConfirmation, nil
	}
	specs := initPromptSpecs(manifest, probes, options.seed)
	answers, err := tui.RunWithRenderer(input, output, specs, finalizer, initPromptRenderer(output))
	if err != nil {
		return initPlan{}, false, err
	}
	confirmed := !plan.requiresConfirmation || answers["confirmation"].Value == "yes"
	return plan, confirmed, nil
}

func initConfirmationPrompt(plan initPlan, options Options) (tui.PromptSpec, bool) {
	if options.DryRun || len(plan.changes) == 0 || !plan.requiresConfirmation {
		return tui.PromptSpec{}, false
	}
	return tui.PromptSpec{
		Key: "confirmation", Label: changesPrompt(plan), Kind: tui.ChoicePrompt,
		Options: []string{"yes", "no"}, DefaultValue: "no",
	}, true
}

func initPromptRenderer(output io.Writer) tui.ViewRenderer {
	return promptRenderer(ui.DetectCaps(output))
}

func promptRenderer(caps ui.Caps) tui.ViewRenderer {
	return func(view tui.PromptView) string {
		options := make([]ui.PromptOption, 0, len(view.Options))
		for _, option := range view.Options {
			options = append(options, ui.PromptOption{
				Label:    option.Label,
				Cursor:   option.Cursor,
				Checkbox: option.Checkbox,
				Selected: option.Selected,
			})
		}
		var builder strings.Builder
		if err := ui.New(&builder, caps).Prompt(ui.Prompt{
			Step:         ui.Step{Number: view.Step, Total: view.Total, Label: view.Label},
			Options:      options,
			Input:        view.Input,
			DefaultValue: view.DefaultValue,
			Hint:         view.Hint,
			Message:      view.Message,
		}); err != nil {
			return ""
		}
		return builder.String()
	}
}

func configFromAnswers(answers map[string]tui.Answer, seed *config.Config) (config.Config, []string) {
	projectConfig := configForSeed(seed)
	rolesConfig := projectConfig.Roles
	recommendedRoles := config.RecommendedRoles()
	roles := config.NamedRoles(&rolesConfig)
	recommended := config.NamedRoles(&recommendedRoles)
	for index := range roles {
		role := &roles[index]
		if !slices.Contains(answers["roles"].Selected, role.Name) {
			*role.Config = *recommended[index].Config
			continue
		}
		if answer, exists := answers[role.Name+".harness"]; exists {
			role.Config.Harness = config.Harness(answer.Value)
		}
		if answer, exists := answers[role.Name+".model"]; exists {
			role.Config.Model = answer.Value
			if answer.Value == OtherModelOption {
				role.Config.Model = answers[role.Name+".model.other"].Value
			}
		}
		if answer, exists := answers[role.Name+".effort"]; exists {
			role.Config.Effort = config.Effort(answer.Value)
		}
	}
	projectConfig.Tracker = config.TrackerConfig{Issues: config.Tracker(answers["tracker.issues"].Value), Reviews: config.Tracker(answers["tracker.reviews"].Value)}
	projectConfig.Roles = rolesConfig
	return projectConfig, answers["optional"].Selected
}

func configForSeed(seed *config.Config) config.Config {
	if seed != nil {
		return *seed
	}
	return config.DefaultConfig()
}

func optionalSkillNames(manifest skillManifest) []string {
	optional := make([]string, 0)
	for _, skill := range manifest.Skills {
		if skill.Classification == "optional" {
			optional = append(optional, skill.Name)
		}
	}
	sort.Strings(optional)
	return optional
}

func changesPrompt(plan initPlan) string {
	var builder strings.Builder
	builder.WriteString("Changes:\n")
	for _, change := range plan.changes {
		fmt.Fprintf(&builder, "- %s\n", change)
	}
	builder.WriteString("\nApply these changes?")
	return builder.String()
}

// RunWithOptions initializes a project interactively or with explicit defaults.
func RunWithOptions(projectRoot string, input io.Reader, output io.Writer, options Options) error {
	if options.ConfigPath != "" {
		seed, err := config.LoadFile(options.ConfigPath)
		if err != nil {
			return err
		}
		options.seed = &seed
	}
	if err := rejectRealClaudePath(projectRoot); err != nil {
		return err
	}

	manifest, err := readSkillManifest()
	if err != nil {
		return err
	}
	var probes ProbeResults
	if options.Probe != nil {
		probes = options.Probe(projectRoot)
	}
	plan, confirmed, err := planInitialization(projectRoot, input, output, manifest, options, probes)
	if err != nil {
		return err
	}
	return finishInitPlan(output, plan, confirmed, options.DryRun, probes)
}

func finishInitPlan(output io.Writer, plan initPlan, confirmed, dryRun bool, probes ProbeResults) error {
	legacyRecords := hasLegacySkillRecords(plan.root)
	if legacyRecords {
		plan.changes = append(plan.changes, legacySkillsLockRelativePath)
		if !plan.writeSkillsLock {
			plan.writeSkillsLock = true
			plan.changes = append(plan.changes, skillsLockRelativePath)
		}
	}
	if len(plan.changes) == 0 {
		_, _ = fmt.Fprintln(output, "Project is already initialized; no changes needed.")
		return nil
	}
	if dryRun {
		return printInitDryRun(output, plan)
	}
	_ = writeChangeList(output, plan.changes)
	if plan.requiresConfirmation && !confirmed {
		_, _ = fmt.Fprintln(output, "No changes made.")
		return nil
	}

	moved, err := applyInitPlan(plan)
	if err != nil {
		return err
	}
	if moved {
		_, _ = fmt.Fprintln(output, legacySkillsLockMovedMessage)
	}
	caps := ui.DetectCaps(output)
	_ = ui.New(output, caps).InitSummary(buildInitSummary(plan, probes, caps))
	return nil
}

func buildInitSummary(plan initPlan, probes ProbeResults, caps ui.Caps) ui.InitSummary {
	checks, remediationSteps := checkSelectedEnvironment(plan, probes)
	nextSteps := remediationSteps
	nextSteps = append(nextSteps, initSummaryNextSteps(plan, probes)...)
	return ui.InitSummary{
		Title:       "Initialized syl in " + displayInitRoot(plan.root),
		Wrote:       initSummaryWrites(plan, caps),
		Environment: checks,
		NextSteps:   nextSteps,
	}
}

func initSummaryWrites(plan initPlan, caps ui.Caps) []string {
	var writes []string
	if plan.writeConfig {
		roles := config.NamedRoles(&plan.config.Roles)
		roleDescriptions := make([]string, 0, len(roles))
		for _, role := range roles {
			roleDescriptions = append(roleDescriptions, fmt.Sprintf("%s %s/%s (%s)", role.Name, role.Config.Harness, role.Config.Model, role.Config.Effort))
		}
		writes = append(writes, fmt.Sprintf("%-22s %s", configRelativePath, strings.Join(roleDescriptions, roleSeparator(caps))))
	}
	if len(plan.installedSkills) > 0 {
		optional := optionalSkillsWritten(plan)
		description := fmt.Sprintf("%d skills", len(plan.installedSkills))
		if len(optional) > 0 {
			description += fmt.Sprintf(" (%d optional: %s)", len(optional), strings.Join(optional, ", "))
		}
		writes = append(writes, fmt.Sprintf("%-22s %s", ".agents/skills/", description))
	}
	changedPaths := initSummaryChangedPaths(plan, caps)
	if len(changedPaths) > 0 {
		writes = append(writes, strings.Join(changedPaths, ", "))
	}
	return writes
}

func initSummaryChangedPaths(plan initPlan, caps ui.Caps) []string {
	var changedPaths []string
	if plan.createAgents {
		changedPaths = append(changedPaths, "AGENTS.md")
	}
	if plan.claudeFileLink.needed {
		changedPaths = append(changedPaths, "CLAUDE.md"+linkArrow(caps)+"AGENTS.md")
	}
	if plan.claudeLink.needed {
		changedPaths = append(changedPaths, ".claude"+linkArrow(caps)+".agents")
	}
	if plan.writeQualityScript {
		changedPaths = append(changedPaths, qualityScriptPath)
	}
	if plan.updateGitignore {
		changedPaths = append(changedPaths, ".gitignore")
	}
	if plan.writeSkillsLock {
		changedPaths = append(changedPaths, skillsLockRelativePath)
	}
	if slices.Contains(plan.changes, legacySkillsLockRelativePath) {
		changedPaths = append(changedPaths, legacySkillsLockRelativePath)
	}
	return changedPaths
}

func roleSeparator(caps ui.Caps) string {
	if caps.Unicode {
		return " · "
	}
	return " | "
}

func linkArrow(caps ui.Caps) string {
	if caps.Unicode {
		return " → "
	}
	return " -> "
}

func checkSelectedEnvironment(plan initPlan, probes ProbeResults) ([]ui.InitEnvironmentCheck, []string) {
	checks, remediationSteps := checkSelectedHarnesses(plan.config, probes)
	trackerChecks, trackerSteps := checkSelectedTrackers(plan.config, probes)
	checks = append(checks, trackerChecks...)
	return checks, append(remediationSteps, trackerSteps...)
}

func checkSelectedHarnesses(projectConfig config.Config, probes ProbeResults) ([]ui.InitEnvironmentCheck, []string) {
	roles := config.NamedRoles(&projectConfig.Roles)
	rolesByHarness := make(map[string][]string)
	harnessOrder := make([]string, 0, len(roles))
	for _, role := range roles {
		harness := string(role.Config.Harness)
		if _, seen := rolesByHarness[harness]; !seen {
			harnessOrder = append(harnessOrder, harness)
		}
		rolesByHarness[harness] = append(rolesByHarness[harness], role.Name)
	}
	var checks []ui.InitEnvironmentCheck
	var remediationSteps []string
	for _, harness := range harnessOrder {
		detail := probes.HarnessUnavailable[harness]
		checks = append(checks, ui.InitEnvironmentCheck{Name: harness, Detail: detail, Available: detail == ""})
		if detail != "" {
			roles := joinRoleNames(rolesByHarness[harness])
			remediationSteps = append(remediationSteps, fmt.Sprintf("Install %s or switch %s harness in %s", harness, roles, configRelativePath))
		}
	}
	return checks, remediationSteps
}

func joinRoleNames(roles []string) string {
	if len(roles) < 3 {
		return strings.Join(roles, " and ")
	}
	return strings.Join(roles[:len(roles)-1], ", ") + ", and " + roles[len(roles)-1]
}

func checkSelectedTrackers(projectConfig config.Config, probes ProbeResults) ([]ui.InitEnvironmentCheck, []string) {
	seenTrackers := make(map[config.Tracker]bool)
	var checks []ui.InitEnvironmentCheck
	var remediationSteps []string
	for _, tracker := range []config.Tracker{projectConfig.Tracker.Issues, projectConfig.Tracker.Reviews} {
		if tracker == config.TrackerLocal {
			continue
		}
		if seenTrackers[tracker] {
			continue
		}
		seenTrackers[tracker] = true
		name := trackerEnvironmentName(tracker)
		unavailable := probes.TrackerUnavailable[string(tracker)]
		detail := unavailable
		if detail == "" {
			detail = "authenticated"
		}
		checks = append(checks, ui.InitEnvironmentCheck{Name: name, Detail: detail, Available: unavailable == ""})
		if unavailable != "" {
			remediationSteps = append(remediationSteps, fmt.Sprintf("Install or authenticate %s, or choose another tracker in %s", name, configRelativePath))
		}
	}
	return checks, remediationSteps
}

func initSummaryNextSteps(plan initPlan, probes ProbeResults) []string {
	var nextSteps []string
	if plan.writeQualityScript {
		nextSteps = append(nextSteps, fmt.Sprintf("Fill in %s with your project's checks", qualityScriptPath))
	}
	if probes.RemoteChecked && !probes.OriginRemote {
		nextSteps = append(nextSteps, "syl plan --no-remote")
	}
	return append(nextSteps, `syl plan "<topic>"`)
}

func optionalSkillsWritten(plan initPlan) []string {
	optional := make(map[string]bool)
	for _, skill := range plan.manifest.Skills {
		if skill.Classification == "optional" {
			optional[skill.Name] = true
		}
	}
	var names []string
	for _, name := range plan.installedSkills {
		if optional[name] {
			names = append(names, name)
		}
	}
	return names
}

func trackerEnvironmentName(tracker config.Tracker) string {
	for _, remoteTracker := range remoteTrackers {
		if string(tracker) == remoteTracker.name {
			return remoteTracker.binary
		}
	}
	return string(tracker)
}

func displayInitRoot(root string) string {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return root
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return absRoot
	}
	if absRoot == filepath.Clean(home) {
		return "~"
	}
	relative, err := filepath.Rel(home, absRoot)
	if err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "~" + string(filepath.Separator) + relative
	}
	return absRoot
}

func planInitialization(projectRoot string, input io.Reader, output io.Writer, manifest skillManifest, options Options, probes ProbeResults) (initPlan, bool, error) {
	if options.Yes {
		plan, err := makeNonInteractiveInitPlan(projectRoot, manifest, options)
		return plan, true, err
	}
	return runInitWizard(projectRoot, input, output, manifest, options, probes)
}

func printInitDryRun(output io.Writer, plan initPlan) error {
	if err := writeChangeList(output, initDryRunChanges(plan)); err != nil {
		return err
	}
	if plan.configExists {
		return nil
	}
	return writeRenderedConfig(output, plan.config)
}

func initDryRunChanges(plan initPlan) []string {
	changes := make([]string, 0, len(plan.changes)+1)
	for _, change := range plan.changes {
		if plan.configExists && plan.writeConfig && change == plan.configChange {
			continue
		}
		changes = append(changes, change)
	}
	if !plan.configExists || !plan.writeConfig {
		return changes
	}
	keyChanges, err := configKeyChanges(config.Path(plan.root), config.Render(plan.config))
	if err != nil || len(keyChanges) == 0 {
		return append(changes, plan.configChange)
	}
	return append(changes, keyChanges...)
}

func writeRenderedConfig(output io.Writer, projectConfig config.Config) error {
	_, err := fmt.Fprintf(output, "\nConfig (%s):\n%s", filepath.ToSlash(configRelativePath), config.Render(projectConfig))
	return err
}

func writeChangeList(output io.Writer, changes []string) error {
	if _, err := fmt.Fprintln(output, "Changes:"); err != nil {
		return err
	}
	for _, change := range changes {
		if _, err := fmt.Fprintf(output, "- %s\n", change); err != nil {
			return err
		}
	}
	return nil
}

func configKeyChanges(configPath, rendered string) ([]string, error) {
	contents, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", configPath, err)
	}
	currentValues, err := decodeConfigValues(configPath, string(contents))
	if err != nil {
		return nil, err
	}
	plannedValues, err := decodeConfigValues("planned config", rendered)
	if err != nil {
		return nil, err
	}
	return diffConfigValues(currentValues, plannedValues), nil
}

func decodeConfigValues(name, contents string) (map[string]any, error) {
	var decoded map[string]any
	if _, err := toml.Decode(contents, &decoded); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", name, err)
	}
	values := make(map[string]any)
	flattenConfig(decoded, "", values)
	return values, nil
}

func diffConfigValues(currentValues, plannedValues map[string]any) []string {
	keys := make(map[string]struct{}, len(currentValues)+len(plannedValues))
	for key := range currentValues {
		keys[key] = struct{}{}
	}
	for key := range plannedValues {
		keys[key] = struct{}{}
	}

	sortedKeys := make([]string, 0, len(keys))
	for key := range keys {
		sortedKeys = append(sortedKeys, key)
	}
	sort.Strings(sortedKeys)
	var changes []string
	for _, key := range sortedKeys {
		oldValue, existed := currentValues[key]
		newValue, plannedExists := plannedValues[key]
		if existed && plannedExists && reflect.DeepEqual(oldValue, newValue) {
			continue
		}
		oldText, newText := "<missing>", "<missing>"
		if existed {
			oldText = formatConfigValue(oldValue)
		}
		if plannedExists {
			newText = formatConfigValue(newValue)
		}
		changes = append(changes, fmt.Sprintf("%s: %s → %s", key, oldText, newText))
	}
	return changes
}

func formatConfigValue(value any) string {
	text, isString := value.(string)
	if !isString {
		return fmt.Sprint(value)
	}
	if text == "" || text == "true" || text == "false" {
		return strconv.Quote(text)
	}
	if _, err := strconv.ParseFloat(text, 64); err == nil {
		return strconv.Quote(text)
	}
	return text
}

func flattenConfig(values map[string]any, prefix string, flattened map[string]any) {
	for key, value := range values {
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		if nested, ok := value.(map[string]any); ok {
			flattenConfig(nested, path, flattened)
			continue
		}
		flattened[path] = value
	}
}

func makeNonInteractiveInitPlan(projectRoot string, manifest skillManifest, options Options) (initPlan, error) {
	projectConfig := configForSeed(options.seed)
	issues, err := trackerOrDefault("issues tracker", projectConfig.Tracker.Issues, options.Issues)
	if err != nil {
		return initPlan{}, err
	}
	reviews, err := trackerOrDefault("review log", projectConfig.Tracker.Reviews, options.Reviews)
	if err != nil {
		return initPlan{}, err
	}
	acceptedSkills := optionalSkillNames(manifest)
	for _, skill := range options.Skills {
		if !slices.Contains(acceptedSkills, skill) {
			return initPlan{}, fmt.Errorf("unknown optional skill %q; accepted values: %s", skill, strings.Join(acceptedSkills, ", "))
		}
	}
	projectConfig.Tracker = config.TrackerConfig{Issues: issues, Reviews: reviews}
	return makeInitPlan(projectRoot, projectConfig, manifest, options.Skills)
}

func trackerOrDefault(label string, defaultValue config.Tracker, override *string) (config.Tracker, error) {
	if override == nil {
		return defaultValue, nil
	}
	trackerValue := config.Tracker(*override)
	acceptedTrackers := config.Trackers()
	if !slices.Contains(acceptedTrackers, trackerValue) {
		return "", fmt.Errorf("unknown %s %q; accepted values: %s", label, *override, trackerValues(acceptedTrackers))
	}
	return trackerValue, nil
}

func trackerValues(trackers []config.Tracker) string {
	values := make([]string, len(trackers))
	for index, tracker := range trackers {
		values[index] = string(tracker)
	}
	return strings.Join(values, ", ")
}

func readSkillManifest() (skillManifest, error) {
	contents, err := fs.ReadFile(vendoredskills.Assets, "manifest.json")
	if err != nil {
		return skillManifest{}, fmt.Errorf("read vendored skill manifest: %w", err)
	}
	var manifest skillManifest
	if err := json.Unmarshal(contents, &manifest); err != nil {
		return skillManifest{}, fmt.Errorf("parse vendored skill manifest: %w", err)
	}
	seen := make(map[string]bool, len(manifest.Skills))
	for _, skill := range manifest.Skills {
		if skill.Name == "" || seen[skill.Name] {
			return skillManifest{}, fmt.Errorf("invalid vendored skill manifest entry %q", skill.Name)
		}
		if skill.Classification != "core" && skill.Classification != "optional" {
			return skillManifest{}, fmt.Errorf("skill %q has invalid classification %q", skill.Name, skill.Classification)
		}
		if _, err := fs.Stat(vendoredskills.Assets, path.Join(skill.Name, "SKILL.md")); err != nil {
			return skillManifest{}, fmt.Errorf("skill %q is missing SKILL.md: %w", skill.Name, err)
		}
		seen[skill.Name] = true
	}
	return manifest, nil
}

func makeInitPlan(projectRoot string, projectConfig config.Config, manifest skillManifest, optional []string) (initPlan, error) {
	plan := initPlan{root: projectRoot, config: projectConfig, manifest: manifest}
	plan.initialized = hasInitMarker(projectRoot)
	if err := planSkillAssets(&plan, manifest, optional); err != nil {
		return initPlan{}, err
	}
	if err := planProjectAssets(&plan, projectConfig); err != nil {
		return initPlan{}, err
	}
	if err := planGitignore(&plan); err != nil {
		return initPlan{}, err
	}
	if plan.initialized && len(plan.changes) > 0 {
		plan.requiresConfirmation = true
	}
	return plan, nil
}

func planSkillAssets(plan *initPlan, manifest skillManifest, optional []string) error {
	projectRoot := plan.root
	installedSkills, skillChanges, err := planSkills(projectRoot, manifest, optional)
	if err != nil {
		return err
	}
	plan.installedSkills = installedSkills
	plan.changes = append(plan.changes, skillChanges...)
	plan.writeSkillsLock, err = needsSkillsLockUpdate(projectRoot, manifest, installedSkills)
	if err != nil {
		return err
	}
	if plan.writeSkillsLock {
		if _, exists, err := readSkillsLock(projectRoot); err != nil {
			return err
		} else if exists {
			plan.changes = append(plan.changes, "update "+skillsLockRelativePath)
		} else {
			plan.changes = append(plan.changes, "write "+skillsLockRelativePath)
		}
	}
	return nil
}

func planProjectAssets(plan *initPlan, projectConfig config.Config) error {
	projectRoot := plan.root
	var err error
	plan.createAgents, err = needsAgentsFile(projectRoot)
	if err != nil {
		return err
	}
	if plan.createAgents {
		plan.changes = append(plan.changes, "create AGENTS.md")
	}

	plan.writeQualityScript, err = needsQualityScript(projectRoot)
	if err != nil {
		return err
	}
	if plan.writeQualityScript {
		plan.changes = append(plan.changes, "write "+qualityScriptPath)
	}

	claudeLink, claudeFileLink, linkChanges, err := planLayout(projectRoot)
	if err != nil {
		return err
	}
	plan.claudeLink = claudeLink
	plan.claudeFileLink = claudeFileLink
	plan.changes = append(plan.changes, linkChanges...)
	plan.requiresConfirmation = claudeLink.replace || claudeFileLink.replace

	plannedConfig, err := planConfig(projectRoot, projectConfig)
	if err != nil {
		return err
	}
	plan.writeConfig = plannedConfig.write
	plan.configExists = plannedConfig.exists
	plan.configChange = plannedConfig.change
	if plannedConfig.change != "" {
		plan.changes = append(plan.changes, plannedConfig.change)
		plan.requiresConfirmation = plan.requiresConfirmation || plannedConfig.requiresConfirmation
	}
	return nil
}

func planGitignore(plan *initPlan) error {
	var err error
	plan.updateGitignore, err = gitignoreNeedsUpdate(plan.root)
	if err != nil {
		return err
	}
	if plan.updateGitignore {
		plan.changes = append(plan.changes, "ensure .syl/runs/ is gitignored")
	}
	return nil
}

func planSkills(projectRoot string, manifest skillManifest, optional []string) ([]string, []string, error) {
	selected := make(map[string]bool, len(optional))
	for _, name := range optional {
		selected[name] = true
	}
	var installed []string
	var changes []string
	for _, skill := range manifest.Skills {
		if skill.Classification != "core" && !selected[skill.Name] {
			continue
		}
		differs, err := installedSkillDiffers(projectRoot, skill.Name)
		if err != nil {
			return nil, nil, err
		}
		if !differs {
			continue
		}
		installed = append(installed, skill.Name)
		if skillExists(projectRoot, skill.Name) {
			changes = append(changes, "overwrite skill "+skill.Name)
		} else {
			changes = append(changes, "install skill "+skill.Name)
		}
	}
	return installed, changes, nil
}

func needsAgentsFile(projectRoot string) (bool, error) {
	agentsPath := filepath.Join(projectRoot, "AGENTS.md")
	_, err := os.Lstat(agentsPath)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect %s: %w", agentsPath, err)
	}
	return false, nil
}

func needsQualityScript(projectRoot string) (bool, error) {
	qualityPath := filepath.Join(projectRoot, filepath.FromSlash(qualityScriptPath))
	_, err := os.Lstat(qualityPath)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect %s: %w", qualityScriptPath, err)
	}
	return false, nil
}

func planLayout(projectRoot string) (linkPlan, linkPlan, []string, error) {
	claudeLink, err := planLink(projectRoot, ".claude", ".agents", ".claude symlink")
	if err != nil {
		return linkPlan{}, linkPlan{}, nil, err
	}
	claudeFileLink, err := planLink(projectRoot, "CLAUDE.md", "AGENTS.md", "CLAUDE.md symlink")
	if err != nil {
		return linkPlan{}, linkPlan{}, nil, err
	}
	var changes []string
	if claudeLink.needed {
		changes = append(changes, linkDescription(claudeLink))
	}
	if claudeFileLink.needed {
		changes = append(changes, linkDescription(claudeFileLink))
	}
	return claudeLink, claudeFileLink, changes, nil
}

type plannedConfig struct {
	write                bool
	exists               bool
	change               string
	requiresConfirmation bool
}

func planConfig(projectRoot string, projectConfig config.Config) (plannedConfig, error) {
	configPath := config.Path(projectRoot)
	configInfo, err := os.Lstat(configPath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return plannedConfig{write: true, change: "write " + filepath.ToSlash(configRelativePath)}, nil
	case err != nil:
		return plannedConfig{}, fmt.Errorf("inspect config %s: %w", configPath, err)
	case configInfo.IsDir():
		return plannedConfig{}, fmt.Errorf("config path %s is a directory", configPath)
	}
	contents, err := os.ReadFile(configPath)
	if err != nil {
		return plannedConfig{exists: true}, fmt.Errorf("read config %s: %w", configPath, err)
	}
	if bytes.Equal(contents, []byte(config.Render(projectConfig))) {
		return plannedConfig{exists: true}, nil
	}
	return plannedConfig{
		write: true, exists: true, change: "update " + filepath.ToSlash(configRelativePath), requiresConfirmation: true,
	}, nil
}

func applyInitPlan(plan initPlan) (bool, error) {
	if err := os.MkdirAll(filepath.Join(plan.root, ".agents", "skills"), 0o755); err != nil {
		return false, fmt.Errorf("create .agents/skills: %w", err)
	}
	for _, skill := range plan.installedSkills {
		if err := copySkill(plan.root, skill); err != nil {
			return false, err
		}
	}
	if err := applyInitProjectFiles(plan); err != nil {
		return false, err
	}
	if plan.updateGitignore {
		if err := ensureGitignore(plan.root); err != nil {
			return false, err
		}
	}
	if plan.writeSkillsLock {
		if err := writeInitSkillsLock(plan); err != nil {
			return false, err
		}
	}
	return removeLegacySkillRecords(plan.root)
}

func applyInitProjectFiles(plan initPlan) error {
	if plan.createAgents {
		if err := os.WriteFile(filepath.Join(plan.root, "AGENTS.md"), []byte(minimalAgents), 0o644); err != nil {
			return fmt.Errorf("create AGENTS.md: %w", err)
		}
	}
	if plan.writeQualityScript {
		if err := writeQualityScript(plan.root); err != nil {
			return err
		}
	}
	if err := applyLink(plan.claudeLink); err != nil {
		return err
	}
	if err := applyLink(plan.claudeFileLink); err != nil {
		return err
	}
	if plan.writeConfig {
		if _, err := config.Write(plan.root, plan.config, config.OverwriteExisting); err != nil {
			return err
		}
	}
	return nil
}

func writeQualityScript(projectRoot string) error {
	qualityPath := filepath.Join(projectRoot, filepath.FromSlash(qualityScriptPath))
	if err := os.MkdirAll(filepath.Dir(qualityPath), 0o755); err != nil {
		return fmt.Errorf("create quality script directory: %w", err)
	}
	file, err := os.OpenFile(qualityPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("create %s: %w", qualityScriptPath, err)
	}
	written, writeErr := file.Write(scripts.QualityScript)
	closeErr := file.Close()
	if writeErr != nil {
		return fmt.Errorf("write %s: %w", qualityScriptPath, writeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close %s: %w", qualityScriptPath, closeErr)
	}
	if written != len(scripts.QualityScript) {
		return fmt.Errorf("write %s: %w", qualityScriptPath, io.ErrShortWrite)
	}
	if err := os.Chmod(qualityPath, 0o755); err != nil {
		return fmt.Errorf("set permissions on %s: %w", qualityScriptPath, err)
	}
	return nil
}

func needsSkillsLockUpdate(projectRoot string, manifest skillManifest, installedSkills []string) (bool, error) {
	_, exists, err := readSkillsLock(projectRoot)
	if err != nil {
		return false, err
	}
	if !exists || len(installedSkills) > 0 {
		return true, nil
	}

	lock, _, err := readSkillsLock(projectRoot)
	if err != nil {
		return false, err
	}
	for _, skill := range manifest.Skills {
		installed, err := installedSkillSnapshot(projectRoot, skill.Name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		vendored, err := vendoredSkillSnapshot(skill.Name)
		if err != nil {
			return false, err
		}
		if snapshotsEqual(installed, vendored) && lock.Skills[skill.Name] != vendored.Hash {
			return true, nil
		}
	}
	return false, nil
}

func writeInitSkillsLock(plan initPlan) error {
	if plan.manifest.Skills == nil {
		return writeImportedSkillsLock(plan.root)
	}
	lock, sylLockExists, err := readSkillsLock(plan.root)
	if err != nil {
		return err
	}
	lock.Version = 1
	if lock.Skills == nil {
		lock.Skills = make(map[string]string)
	}
	known := make(map[string]bool, len(plan.manifest.Skills))
	for _, skill := range plan.manifest.Skills {
		known[skill.Name] = true
		installed, err := installedSkillSnapshot(plan.root, skill.Name)
		if errors.Is(err, os.ErrNotExist) {
			delete(lock.Skills, skill.Name)
			continue
		}
		if err != nil {
			return err
		}
		vendored, err := vendoredSkillSnapshot(skill.Name)
		if err != nil {
			return err
		}
		if snapshotsEqual(installed, vendored) {
			lock.Skills[skill.Name] = vendored.Hash
		}
	}
	if sylLockExists {
		removeUnknownSkillHashes(&lock, known)
	}
	return writeSkillsLock(plan.root, lock)
}

func writeImportedSkillsLock(projectRoot string) error {
	lock, _, err := readSkillsLock(projectRoot)
	if err != nil {
		return err
	}
	return writeSkillsLock(projectRoot, lock)
}

func removeUnknownSkillHashes(lock *skillsLock, known map[string]bool) {
	for name := range lock.Skills {
		if !known[name] {
			delete(lock.Skills, name)
		}
	}
}

func copySkill(projectRoot, name string) error {
	err := walkSkillFiles(projectRoot, name, func(sourcePath, destination string) error {
		contents, err := fs.ReadFile(vendoredskills.Assets, sourcePath)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
			return fmt.Errorf("create skill directory %s: %w", name, err)
		}
		if err := os.WriteFile(destination, contents, 0o644); err != nil {
			return fmt.Errorf("write skill %s: %w", name, err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("copy skill %s: %w", name, err)
	}
	return nil
}

func installedSkillDiffers(projectRoot, name string) (bool, error) {
	destinationRoot := filepath.Join(projectRoot, ".agents", "skills", name)
	info, err := os.Lstat(destinationRoot)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect installed skill %s: %w", name, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false, fmt.Errorf("installed skill %s is not a directory; resolve it manually", name)
	}
	differs := false
	err = walkSkillFiles(projectRoot, name, func(sourcePath, destination string) error {
		want, err := fs.ReadFile(vendoredskills.Assets, sourcePath)
		if err != nil {
			return err
		}
		got, err := os.ReadFile(destination)
		if errors.Is(err, os.ErrNotExist) {
			differs = true
			return fs.SkipAll
		}
		if err != nil {
			return err
		}
		if !bytes.Equal(got, want) {
			differs = true
			return fs.SkipAll
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.SkipAll) {
		return false, fmt.Errorf("compare installed skill %s: %w", name, err)
	}
	return differs, nil
}

func walkSkillFiles(projectRoot, name string, visit func(sourcePath, destination string) error) error {
	return fs.WalkDir(vendoredskills.Assets, name, func(sourcePath string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		relative := strings.TrimPrefix(sourcePath, name+"/")
		destination := filepath.Join(projectRoot, ".agents", "skills", name, filepath.FromSlash(relative))
		return visit(sourcePath, destination)
	})
}

func skillExists(projectRoot, name string) bool {
	_, err := os.Lstat(filepath.Join(projectRoot, ".agents", "skills", name))
	return err == nil
}

func rejectRealClaudePath(projectRoot string) error {
	claudePath := filepath.Join(projectRoot, ".claude")
	info, err := os.Lstat(claudePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect %s: %w", claudePath, err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		if info.IsDir() {
			return fmt.Errorf("%s already exists as a real directory; resolve it manually before running syl init", claudePath)
		}
		return fmt.Errorf("%s already exists and is not a symlink; resolve it manually before running syl init", claudePath)
	}
	return nil
}

func planLink(projectRoot, relativePath, target, label string) (linkPlan, error) {
	link := linkPlan{
		linkPath: filepath.Join(projectRoot, relativePath),
		target:   target,
		label:    label,
	}
	info, err := os.Lstat(link.linkPath)
	if errors.Is(err, os.ErrNotExist) {
		link.needed = true
		return link, nil
	}
	if err != nil {
		return linkPlan{}, fmt.Errorf("inspect %s: %w", link.linkPath, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		got, err := os.Readlink(link.linkPath)
		if err != nil {
			return linkPlan{}, fmt.Errorf("readlink %s: %w", link.linkPath, err)
		}
		if got == target {
			return link, nil
		}
		link.needed = true
		link.replace = true
		return link, nil
	}
	if info.IsDir() {
		return linkPlan{}, fmt.Errorf("%s is a real directory; resolve it manually before running syl init", link.linkPath)
	}
	link.needed = true
	link.replace = true
	return link, nil
}

func linkDescription(link linkPlan) string {
	if link.replace {
		return fmt.Sprintf("replace %s with symlink to %s", link.label, link.target)
	}
	return fmt.Sprintf("create %s -> %s", link.label, link.target)
}

func applyLink(link linkPlan) error {
	if !link.needed {
		return nil
	}
	if link.replace {
		if err := os.Remove(link.linkPath); err != nil {
			return fmt.Errorf("replace %s: %w", link.linkPath, err)
		}
	}
	if err := os.Symlink(link.target, link.linkPath); err != nil {
		return fmt.Errorf("create symlink %s: %w", link.linkPath, err)
	}
	return nil
}

func hasInitMarker(projectRoot string) bool {
	for _, relativePath := range []string{".syl/config.toml", ".claude", "CLAUDE.md", ".agents/skills"} {
		if _, err := os.Lstat(filepath.Join(projectRoot, filepath.FromSlash(relativePath))); err == nil {
			return true
		}
	}
	return false
}

func gitignoreNeedsUpdate(projectRoot string) (bool, error) {
	if _, err := os.Lstat(filepath.Join(projectRoot, ".git")); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("inspect .git: %w", err)
	}
	contents, err := os.ReadFile(filepath.Join(projectRoot, ".gitignore"))
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read .gitignore: %w", err)
	}
	count := 0
	for _, line := range strings.Split(strings.ReplaceAll(string(contents), "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) == gitignoreEntry {
			count++
		}
	}
	return count != 1, nil
}

func ensureGitignore(projectRoot string) error {
	gitignorePath := filepath.Join(projectRoot, ".gitignore")
	contents, err := os.ReadFile(gitignorePath)
	if errors.Is(err, os.ErrNotExist) {
		contents = nil
	} else if err != nil {
		return fmt.Errorf("read .gitignore: %w", err)
	}
	lines := strings.Split(strings.ReplaceAll(string(contents), "\r\n", "\n"), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	result := make([]string, 0, len(lines)+1)
	found := false
	for _, line := range lines {
		if strings.TrimSpace(line) == gitignoreEntry {
			if found {
				continue
			}
			found = true
		}
		result = append(result, line)
	}
	if !found {
		result = append(result, gitignoreEntry)
	}
	if err := os.WriteFile(gitignorePath, []byte(strings.Join(result, "\n")+"\n"), 0o644); err != nil {
		return fmt.Errorf("write .gitignore: %w", err)
	}
	return nil
}
