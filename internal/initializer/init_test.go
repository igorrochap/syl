package initializer

import (
	"bytes"
	"context"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/tui"
	"github.com/igorrochap/syl/internal/ui"
)

var updateInitializerGolden = flag.Bool("update-initializer-golden", false, "rewrite initializer golden files")

func TestFinishInitPlanCleansLegacyRootSkillsLock(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, legacySkillsLockRelativePath), []byte(`{"version":2,"skills":{"syl":"old-hash","external":{"source":"vendor"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	plan := initPlan{root: root, changes: []string{legacySkillsLockRelativePath}}
	if err := finishInitPlan(io.Discard, plan, true, false, ProbeResults{}); err != nil {
		t.Fatalf("finishInitPlan() error = %v", err)
	}
	if hasLegacySkillRecords(root) {
		t.Fatal("legacy syl record remains in root lock")
	}
	contents, err := os.ReadFile(filepath.Join(root, legacySkillsLockRelativePath))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(contents, []byte(`"syl"`)) || !bytes.Contains(contents, []byte(`"external"`)) {
		t.Fatalf("root skills lock = %s, want external record only", contents)
	}
	if _, err := os.Stat(skillsLockPath(root)); err != nil {
		t.Fatalf("init did not write syl lock: %v", err)
	}
}

func failingProbe(string) ProbeResults {
	return ProbeResults{
		HarnessUnavailable: map[string]string{"claude": "not found on PATH", "codex": "not found on PATH", "opencode": "not found on PATH"},
		TrackerUnavailable: map[string]string{"github": "gh not found on PATH", "gitlab": "glab not found on PATH"},
		RemoteChecked:      true,
	}
}

func TestInitPromptSpecsOfferGitLabForIssues(t *testing.T) {
	spec := initPromptSpec(t, skillManifest{}, "tracker.issues")

	if !reflect.DeepEqual(spec.Options, []string{"github", "local", "gitlab"}) {
		t.Fatalf("issues tracker options = %#v, want github, local, gitlab", spec.Options)
	}
	if spec.DefaultValue != "github" {
		t.Fatalf("issues tracker default = %q, want github", spec.DefaultValue)
	}
}

func TestInitWizardFinalizerSkipsConfirmationForDryRun(t *testing.T) {
	plan := initPlan{
		changes:              []string{"update .syl/config.toml"},
		requiresConfirmation: true,
	}
	if prompt, shouldAsk := initConfirmationPrompt(plan, Options{DryRun: true}); shouldAsk || prompt.Key != "" {
		t.Fatalf("dry-run finalizer prompt = %#v, shouldAsk = %t; want no confirmation", prompt, shouldAsk)
	}
	prompt, shouldAsk := initConfirmationPrompt(plan, Options{})
	if !shouldAsk || prompt.Key != "confirmation" || !strings.Contains(prompt.Label, "Apply these changes?") {
		t.Fatalf("normal finalizer prompt = %#v, shouldAsk = %t; want confirmation prompt", prompt, shouldAsk)
	}
}

func TestRunWithOptionsDryRunPreviewsExistingConfigChanges(t *testing.T) {
	root := t.TempDir()
	configPath := config.Path(root)
	if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
		t.Fatal(err)
	}
	original := []byte("[roles.implement]\nmodel = \"legacy-model\"\ncustom = \"remove-me\"\n")
	if err := os.WriteFile(configPath, original, 0o644); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := RunWithOptions(root, strings.NewReader(""), &output, Options{Yes: true, DryRun: true, Probe: failingProbe}); err != nil {
		t.Fatalf("RunWithOptions() error = %v", err)
	}
	for _, change := range []string{
		"roles.implement.model: legacy-model → gpt-6-luna",
		"roles.implement.custom: remove-me → <missing>",
	} {
		if !strings.Contains(output.String(), change) {
			t.Errorf("output = %q, want %q", output.String(), change)
		}
	}
	after, err := os.ReadFile(configPath)
	if err != nil || !bytes.Equal(after, original) {
		t.Fatalf("config after dry-run = %q, error = %v; want original %q", after, err, original)
	}
}

func TestRunWithOptionsDryRunShowsConfigRewriteWhenKeysMatch(t *testing.T) {
	root := t.TempDir()
	configPath := config.Path(root)
	contents := []byte("# user's local note\n" + config.Render(config.DefaultConfig()))
	if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, contents, 0o644); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := RunWithOptions(root, strings.NewReader(""), &output, Options{Yes: true, DryRun: true, Probe: failingProbe}); err != nil {
		t.Fatalf("RunWithOptions() error = %v", err)
	}
	if !strings.Contains(output.String(), "update .syl/config.toml") {
		t.Fatalf("output = %q, want config rewrite entry", output.String())
	}
	if strings.Contains(output.String(), "roles.") {
		t.Fatalf("output = %q, want no config key differences", output.String())
	}
	if strings.Contains(output.String(), "Next steps") {
		t.Fatalf("dry-run output = %q, want no init summary", output.String())
	}
}

func TestRunWithOptionsDryRunPreviewsMalformedConfigRewrite(t *testing.T) {
	root := t.TempDir()
	configPath := config.Path(root)
	if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
		t.Fatal(err)
	}
	original := []byte("not = [valid TOML")
	if err := os.WriteFile(configPath, original, 0o644); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := RunWithOptions(root, strings.NewReader(""), &output, Options{Yes: true, DryRun: true}); err != nil {
		t.Fatalf("RunWithOptions() error = %v; output = %q", err, output.String())
	}
	if !strings.Contains(output.String(), "update .syl/config.toml") {
		t.Fatalf("output = %q, want config rewrite entry", output.String())
	}
	after, err := os.ReadFile(configPath)
	if err != nil || !bytes.Equal(after, original) {
		t.Fatalf("config after dry-run = %q, error = %v; want original %q", after, err, original)
	}
}

func TestRunWithOptionsDryRunDisplaysAmbiguousValuesClearly(t *testing.T) {
	root := t.TempDir()
	configPath := config.Path(root)
	if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte("[worktree]\nsetup = \"npm ci\"\nroot = \"\"\n[notifications]\nenabled = \"true\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := RunWithOptions(root, strings.NewReader(""), &output, Options{Yes: true, DryRun: true}); err != nil {
		t.Fatalf("RunWithOptions() error = %v", err)
	}
	for _, change := range []string{
		"worktree.setup: npm ci → \"\"",
		"worktree.root: \"\" → ~/.syl/worktrees",
		"notifications.enabled: \"true\" → true",
	} {
		if !strings.Contains(output.String(), change) {
			t.Errorf("output = %q, want %q", output.String(), change)
		}
	}
}

func TestRunWithOptionsDryRunFullyInitializedProject(t *testing.T) {
	root := t.TempDir()
	if err := RunWithOptions(root, strings.NewReader(""), &bytes.Buffer{}, Options{Yes: true}); err != nil {
		t.Fatalf("initial RunWithOptions() error = %v", err)
	}
	var output bytes.Buffer
	if err := RunWithOptions(root, strings.NewReader(""), &output, Options{Yes: true, DryRun: true, Probe: failingProbe}); err != nil {
		t.Fatalf("dry-run RunWithOptions() error = %v", err)
	}
	if !strings.Contains(output.String(), "Project is already initialized; no changes needed.") {
		t.Fatalf("output = %q, want already-initialized message", output.String())
	}
	if strings.Contains(output.String(), "Next steps") {
		t.Fatalf("already-initialized output = %q, want no init summary", output.String())
	}
}

func TestRunWithOptionsIgnoresInitOutputWriteErrors(t *testing.T) {
	for _, test := range []struct {
		name   string
		output io.Writer
	}{
		{name: "change list", output: &syncFailAtWriter{failAt: 1}},
		{name: "completion summary", output: &syncFailOnWriter{needle: "Initialized syl"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			if err := RunWithOptions(root, strings.NewReader(""), test.output, Options{Yes: true}); err != nil {
				t.Fatalf("RunWithOptions() error = %v, want output error ignored", err)
			}
			if _, err := os.Stat(config.Path(root)); err != nil {
				t.Fatalf("config stat error = %v, want initialized Project", err)
			}
		})
	}
}

func TestRunWithOptionsReportsDryRunOutputErrors(t *testing.T) {
	err := RunWithOptions(t.TempDir(), strings.NewReader(""), &syncFailAtWriter{failAt: 1}, Options{Yes: true, DryRun: true})
	if err == nil {
		t.Fatal("RunWithOptions() error = nil, want dry-run output error")
	}
}

func TestInitPromptSpecsOfferGitLabForReviews(t *testing.T) {
	spec := initPromptSpec(t, skillManifest{}, "tracker.reviews")

	if !reflect.DeepEqual(spec.Options, []string{"github", "local", "gitlab"}) {
		t.Fatalf("review log options = %#v, want github, local, gitlab", spec.Options)
	}
	if spec.DefaultValue != "local" {
		t.Fatalf("review log default = %q, want local", spec.DefaultValue)
	}
}

func TestInitWizardHighlightsSeededAnswers(t *testing.T) {
	seed := config.DefaultConfig()
	seed.Tracker = config.TrackerConfig{Issues: config.TrackerGitLab, Reviews: config.TrackerGitHub}
	seed.Roles.Plan = config.RoleConfig{Harness: config.HarnessCodex, Model: "custom-plan", Effort: config.EffortLow}
	seed.Roles.Implement = config.RoleConfig{Harness: config.HarnessOpenCode, Model: "openai/gpt-6-luna", Effort: config.EffortMedium}
	seed.Roles.Review = config.RoleConfig{Harness: config.HarnessClaude, Model: "claude-haiku-5-5", Effort: config.EffortXHigh}
	seedPath := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(seedPath, []byte(config.Render(seed)), 0o644); err != nil {
		t.Fatalf("write seed config: %v", err)
	}
	loadedSeed, err := config.LoadFile(seedPath)
	if err != nil {
		t.Fatalf("LoadFile() error = %v", err)
	}
	manifest, err := readSkillManifest()
	if err != nil {
		t.Fatalf("readSkillManifest() error = %v", err)
	}
	var views []tui.PromptView
	renderer := func(view tui.PromptView) string {
		views = append(views, view)
		return ""
	}
	probes := ProbeResults{
		HarnessUnavailable: map[string]string{"codex": "not found on PATH", "opencode": "not found on PATH"},
		TrackerUnavailable: map[string]string{"github": "not authenticated", "gitlab": "not authenticated"},
		RemoteChecked:      true,
		GitRepository:      true,
		OriginRemote:       true,
	}
	specs := initPromptSpecs(manifest, probes, &loadedSeed)
	answersBySpec := make([]string, len(specs))
	var answers map[string]tui.Answer
	_, err = tui.RunWithRenderer(strings.NewReader(strings.Join(answersBySpec, "\n")+"\n"), &bytes.Buffer{}, specs, func(got map[string]tui.Answer) (tui.PromptSpec, bool, error) {
		answers = got
		return tui.PromptSpec{}, false, nil
	}, renderer)
	if err != nil {
		t.Fatalf("RunWithRenderer() error = %v", err)
	}

	assertCursor := func(label, value string) {
		t.Helper()
		for _, view := range views {
			if view.Label != label {
				continue
			}
			for _, option := range view.Options {
				if strings.HasPrefix(option.Label, value) && option.Cursor {
					return
				}
			}
			t.Fatalf("prompt %q did not highlight %q: %#v", label, value, view.Options)
		}
		t.Fatalf("prompt %q was not shown", label)
	}
	assertCursor("Issues tracker", "gitlab")
	assertCursor("Review log", "github")
	assertCursor("plan harness", "codex")
	assertCursor("plan model", OtherModelOption)
	assertCursor("plan effort", "low")
	assertCursor("implement harness", "opencode")
	assertCursor("implement model", "openai/gpt-6-luna")
	assertCursor("implement effort", "medium")
	assertCursor("review harness", "claude")
	assertCursor("review model", "claude-haiku-5-5")
	assertCursor("review effort", "xhigh")
	for _, view := range views {
		if view.Label == "Which roles do you want to customize?" {
			for _, option := range view.Options {
				if !option.Selected {
					t.Fatalf("role %q not preselected: %#v", option.Label, view.Options)
				}
			}
		}
		if view.Label == "plan model" && len(view.Options) == 0 && view.DefaultValue != "custom-plan" {
			t.Fatalf("plan other model default = %q, want custom-plan", view.DefaultValue)
		}
	}
	got, _ := configFromAnswers(answers, &loadedSeed)
	if got.Roles != loadedSeed.Roles || got.Tracker != loadedSeed.Tracker {
		t.Fatalf("wizard defaults produced tracker %#v and roles %#v, want seed values", got.Tracker, got.Roles)
	}
}

func TestRunWithOptionsWizardUsesConfigFileDefaults(t *testing.T) {
	seed := config.DefaultConfig()
	seed.Tracker = config.TrackerConfig{Issues: config.TrackerLocal, Reviews: config.TrackerGitLab}
	seed.Roles.Plan.MCP = false
	seed.Roles.Plan.SandboxMode = config.SandboxModeReadOnly
	seed.Loop.MaxIterations = 8
	seedPath := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(seedPath, []byte(config.Render(seed)), 0o644); err != nil {
		t.Fatalf("write seed config: %v", err)
	}
	loadedSeed, err := config.LoadFile(seedPath)
	if err != nil {
		t.Fatalf("LoadFile() error = %v", err)
	}
	manifest, err := readSkillManifest()
	if err != nil {
		t.Fatalf("readSkillManifest() error = %v", err)
	}
	input := strings.Repeat("\n", len(initPromptSpecs(manifest, ProbeResults{}, &loadedSeed)))
	root := t.TempDir()
	var output bytes.Buffer
	err = RunWithOptions(root, strings.NewReader(input), &output, Options{ConfigPath: seedPath, Probe: func(string) ProbeResults { return ProbeResults{} }})
	if err != nil {
		t.Fatalf("RunWithOptions() error = %v; output = %q", err, output.String())
	}
	got, err := config.Load(root)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	if !reflect.DeepEqual(got, loadedSeed) {
		t.Fatalf("interactive config = %#v, want seed config %#v", got, loadedSeed)
	}
}

func TestOtherModelPromptDefaultsOnlyForSeededUncataloguedModels(t *testing.T) {
	defaultPrompt := initPromptSpec(t, skillManifest{}, "plan.model.other")
	if got := defaultPrompt.DefaultFor(map[string]tui.Answer{"plan.harness": {Value: "claude"}}); got != "" {
		t.Fatalf("unseeded other model default = %q, want empty", got)
	}

	seed := config.DefaultConfig()
	seed.Roles.Plan.Harness = config.HarnessCodex
	seed.Roles.Plan.Model = "custom-codex"
	seededPrompt := promptSpecFrom(t, initPromptSpecs(skillManifest{}, ProbeResults{}, &seed), "plan.model.other")
	if got := seededPrompt.DefaultFor(map[string]tui.Answer{"plan.harness": {Value: "codex"}}); got != "custom-codex" {
		t.Fatalf("seeded same-harness other model default = %q, want custom-codex", got)
	}
	if got := seededPrompt.DefaultFor(map[string]tui.Answer{"plan.harness": {Value: "claude"}}); got != "" {
		t.Fatalf("other model default after Harness change = %q, want empty", got)
	}
}

func TestInitPreflightAnnotatesChoicesAndMovesUnavailableDefaults(t *testing.T) {
	probes := ProbeResults{
		HarnessUnavailable: map[string]string{"codex": "not found on PATH"},
		TrackerUnavailable: map[string]string{"github": "not authenticated"},
		GitRepository:      true,
		OriginRemote:       true,
	}
	harness := promptSpecFrom(t, initPromptSpecs(skillManifest{}, probes, nil), "implement.harness")
	if harness.DefaultValue != "claude" {
		t.Fatalf("implement harness default = %q, want available claude", harness.DefaultValue)
	}
	if harness.OptionLabels["codex"] != "codex  (not found on PATH)" || harness.OptionLabels["claude"] != "" {
		t.Fatalf("harness labels = %#v, want only codex annotated", harness.OptionLabels)
	}
	tracker := promptSpecFrom(t, initPromptSpecs(skillManifest{}, probes, nil), "tracker.issues")
	if tracker.DefaultValue != "local" || tracker.OptionLabels["github"] != "github  (not authenticated)" {
		t.Fatalf("tracker spec = %#v, want github annotated and local default", tracker)
	}
}

func TestInitPreflightRepeatsNoteAfterAcceptingAnnotatedChoiceAndWritesConfig(t *testing.T) {
	root := t.TempDir()
	manifest := skillManifest{}
	probes := ProbeResults{
		HarnessUnavailable: map[string]string{"codex": "not found on PATH"},
		TrackerUnavailable: map[string]string{"github": "not authenticated"},
		GitRepository:      true,
		OriginRemote:       true,
	}
	var views []tui.PromptView
	renderer := func(view tui.PromptView) string {
		views = append(views, view)
		return ""
	}
	finalizer := func(answers map[string]tui.Answer) (tui.PromptSpec, bool, error) {
		projectConfig, _ := configFromAnswers(answers, nil)
		_, err := config.Write(root, projectConfig, config.NoOverwrite)
		return tui.PromptSpec{}, false, err
	}
	input := strings.NewReader("github\n\nimplement\ncodex\n\n\n")
	answers, err := tui.RunWithRenderer(input, &bytes.Buffer{}, initPromptSpecs(manifest, probes, nil), finalizer, renderer)
	if err != nil {
		t.Fatalf("RunWithRenderer() error = %v", err)
	}
	if answers["tracker.issues"].Value != "github" || answers["implement.harness"].Value != "codex" {
		t.Fatalf("selected values = %#v, want github tracker and codex harness", answers)
	}
	var claudeDefault, codexAnnotated, repeatedTrackerNote, repeatedHarnessNote bool
	for _, view := range views {
		if view.Label == "implement harness" {
			for _, option := range view.Options {
				if option.Label == "claude" && option.Cursor {
					claudeDefault = true
				}
				if option.Label == "codex  (not found on PATH)" {
					codexAnnotated = true
				}
			}
		}
		if view.Label == "Review log" && view.Message == "not authenticated" {
			repeatedTrackerNote = true
		}
		if view.Label == "implement model" && view.Message == "not found on PATH" {
			repeatedHarnessNote = true
		}
	}
	if !claudeDefault || !codexAnnotated || !repeatedTrackerNote || !repeatedHarnessNote {
		t.Fatalf("prompt views = %#v, want defaults, annotated choices, and repeated Tracker and Harness notes", views)
	}
	got, err := config.Load(root)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	if got.Tracker.Issues != config.TrackerGitHub || got.Roles.Implement.Harness != config.HarnessCodex {
		t.Fatalf("written config = %#v, want selected github/codex values", got)
	}
}

func TestRunWithOptionsProbesOnceAndInitializesWizardWhenEveryProbeFails(t *testing.T) {
	root := t.TempDir()
	probes := ProbeResults{
		HarnessUnavailable: map[string]string{"claude": "not found on PATH", "codex": "not found on PATH", "opencode": "not found on PATH"},
		TrackerUnavailable: map[string]string{"github": "not authenticated", "gitlab": "not authenticated"},
		RemoteChecked:      true,
	}
	probeCount := 0
	var output bytes.Buffer
	manifest, err := readSkillManifest()
	if err != nil {
		t.Fatalf("readSkillManifest() error = %v", err)
	}
	answers := make([]string, 0)
	for _, spec := range initPromptSpecs(manifest, probes, nil) {
		if spec.Key == "roles" {
			answers = append(answers, "implement")
			continue
		}
		answers = append(answers, "")
	}
	if err := RunWithOptions(root, strings.NewReader(strings.Join(answers, "\n")+"\n"), &output, Options{Probe: func(string) ProbeResults {
		probeCount++
		return probes
	}}); err != nil {
		t.Fatalf("RunWithOptions() error = %v", err)
	}
	if probeCount != 1 {
		t.Fatalf("probe calls = %d, want one", probeCount)
	}
	if _, err := os.Stat(config.Path(root)); err != nil {
		t.Fatalf("config was not written: %v", err)
	}
	if !strings.Contains(output.String(), "Environment") || !strings.Contains(output.String(), "✗ codex (not found on PATH)") {
		t.Fatalf("output = %q, want selected environment summary", output.String())
	}
	got, err := config.Load(root)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	if got.Roles.Implement.Harness != config.HarnessCodex {
		t.Fatalf("implement harness = %q, want built-in codex default when all fail", got.Roles.Implement.Harness)
	}
}

func TestProbeEnvironmentMapsAuthAndMissingOriginFailures(t *testing.T) {
	root := t.TempDir()
	path := probeCommandDirectory(t)
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("LookPath(git) error = %v", err)
	}
	if err := os.Symlink(gitPath, filepath.Join(path, "git")); err != nil {
		t.Fatalf("symlink git: %v", err)
	}
	if err := exec.Command(gitPath, "-C", root, "init", "--quiet").Run(); err != nil {
		t.Fatalf("git init: %v", err)
	}
	t.Setenv("PATH", path)

	probes := ProbeEnvironment(root)
	if !probes.GitRepository || probes.OriginRemote {
		t.Fatalf("git probe = %#v, want repository without origin", probes)
	}
	if probes.HarnessUnavailable["codex"] != "not found on PATH" {
		t.Fatalf("codex probe = %q, want missing PATH note", probes.HarnessUnavailable["codex"])
	}
	if probes.TrackerUnavailable["github"] != "not authenticated" || probes.TrackerUnavailable["gitlab"] != "" {
		t.Fatalf("tracker CLI probes = %#v, want only GitHub unauthenticated", probes.TrackerUnavailable)
	}
	notes := trackerUnavailableNotes(probes)
	if !strings.Contains(notes["github"], "not authenticated") || !strings.Contains(notes["github"], "no origin remote") || !strings.Contains(notes["gitlab"], "no origin remote") {
		t.Fatalf("tracker notes = %#v, want auth and missing-origin notes", notes)
	}
	plan := initPlan{config: config.DefaultConfig()}
	caps := ui.Caps{Unicode: true}
	summary := buildInitSummary(plan, probes, caps)
	if !slices.Contains(summary.NextSteps, "syl plan --no-remote") {
		t.Fatalf("next steps = %#v, want missing-origin planning step", summary.NextSteps)
	}
	if err := exec.Command(gitPath, "-C", root, "remote", "add", "origin", "https://example.invalid/project.git").Run(); err != nil {
		t.Fatalf("git remote add: %v", err)
	}
	probes = ProbeEnvironment(root)
	if !probes.OriginRemote || strings.Contains(trackerUnavailableNotes(probes)["gitlab"], "no origin remote") {
		t.Fatalf("origin probe = %#v, want origin available", probes)
	}
	summary = buildInitSummary(plan, probes, caps)
	if slices.Contains(summary.NextSteps, "syl plan --no-remote") {
		t.Fatalf("next steps with origin = %#v, want no missing-origin planning step", summary.NextSteps)
	}
}

func TestProbeEnvironmentKeepsCLIWarningsWithNoGitHint(t *testing.T) {
	path := probeCommandDirectory(t)
	t.Setenv("PATH", path)
	root := t.TempDir()
	probes := ProbeEnvironment(root)
	if probes.GitRepository {
		t.Fatal("GitRepository = true, want no repository")
	}
	githubNote := trackerUnavailableNotes(probes)["github"]
	if !strings.Contains(githubNote, "not authenticated") || !strings.Contains(githubNote, noGitPlanHint) {
		t.Fatalf("github note = %q, want auth failure and no-git hint", githubNote)
	}
	plan := initPlan{config: config.DefaultConfig()}
	if summary := buildInitSummary(plan, probes, ui.Caps{Unicode: true}); !slices.Contains(summary.NextSteps, "syl plan --no-remote") {
		t.Fatalf("next steps = %#v, want no-remote step for non-Git project", summary.NextSteps)
	}
	if err := os.Remove(filepath.Join(path, "gh")); err != nil {
		t.Fatalf("remove gh stub: %v", err)
	}
	probes = ProbeEnvironment(root)
	githubNote = trackerUnavailableNotes(probes)["github"]
	if !strings.Contains(githubNote, "gh not found on PATH") || !strings.Contains(githubNote, noGitPlanHint) {
		t.Fatalf("github note = %q, want missing CLI and no-git hint", githubNote)
	}
	if summary := buildInitSummary(plan, probes, ui.Caps{Unicode: true}); !slices.Contains(summary.NextSteps, "Install or authenticate gh, or choose another tracker in .syl/config.toml") {
		t.Fatalf("next steps = %#v, want selected tracker probe failure", summary.NextSteps)
	}
}

func TestBuildInitSummaryNamesEveryRoleWithAnUnavailableSharedHarness(t *testing.T) {
	projectConfig := config.DefaultConfig()
	projectConfig.Roles.Implement.Harness = config.HarnessClaude
	plan := initPlan{config: projectConfig}
	probes := ProbeResults{HarnessUnavailable: map[string]string{"claude": "not on PATH"}}
	summary := buildInitSummary(plan, probes, ui.Caps{Unicode: true})
	want := "Install claude or switch plan, implement, and review harness in .syl/config.toml"
	if !slices.Contains(summary.NextSteps, want) {
		t.Fatalf("next steps = %#v, want shared-Harness remediation %q", summary.NextSteps, want)
	}
}

func TestInitSummaryWritesOnlyChangedFilesAndListsOptionalSkills(t *testing.T) {
	plan := initPlan{
		config: config.DefaultConfig(),
		manifest: skillManifest{Skills: []manifestSkill{
			{Name: "core", Classification: "core"},
			{Name: "alpha", Classification: "optional"},
			{Name: "beta", Classification: "optional"},
		}},
		installedSkills: []string{"core", "alpha", "beta"},
		writeConfig:     true,
	}
	writes := initSummaryWrites(plan, ui.Caps{Unicode: true})
	if len(writes) != 2 {
		t.Fatalf("writes = %#v, want only changed config and skills", writes)
	}
	if !strings.Contains(writes[0], ".syl/config.toml") || !strings.Contains(writes[1], ".agents/skills/") || !strings.Contains(writes[1], "3 skills (2 optional: alpha, beta)") {
		t.Fatalf("writes = %#v, want exact skills count and optional names", writes)
	}
	for _, unchanged := range []string{"AGENTS.md", "scripts/quality.sh", ".gitignore", skillsLockRelativePath} {
		if strings.Contains(strings.Join(writes, "\n"), unchanged) {
			t.Errorf("writes = %#v, includes unchanged path %q", writes, unchanged)
		}
	}
}

func TestDisplayInitRootShortensHomeAndHomeChildren(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if got := displayInitRoot(home); got != "~" {
		t.Fatalf("displayInitRoot(home) = %q, want ~", got)
	}
	if got := displayInitRoot(filepath.Join(home, "project")); got != filepath.Join("~", "project") {
		t.Fatalf("displayInitRoot(home child) = %q, want ~/project", got)
	}
}

func TestInitSummaryUsesASCIISeparatorsWhenUnicodeIsUnavailable(t *testing.T) {
	plan := initPlan{
		config:         config.DefaultConfig(),
		writeConfig:    true,
		claudeLink:     linkPlan{needed: true},
		claudeFileLink: linkPlan{needed: true},
	}
	writes := initSummaryWrites(plan, ui.Caps{Unicode: false})
	if !strings.Contains(writes[0], "plan claude/claude-opus-5-5 (high) | implement codex/gpt-6-luna") {
		t.Fatalf("config write = %q, want ASCII Role separator", writes[0])
	}
	if !strings.Contains(writes[1], "CLAUDE.md -> AGENTS.md, .claude -> .agents") {
		t.Fatalf("asset write = %q, want ASCII link arrows", writes[1])
	}
}

func TestTrackerAuthNoteDistinguishesTimeout(t *testing.T) {
	if got := trackerAuthNote(context.DeadlineExceeded); got != "auth status timed out" {
		t.Fatalf("trackerAuthNote(timeout) = %q, want timeout note", got)
	}
	if got := trackerAuthNote(nil); got != "not authenticated" {
		t.Fatalf("trackerAuthNote(auth failure) = %q, want authentication note", got)
	}
}

func TestFinishInitPlanOmitsSummaryWithoutSuccessfulChanges(t *testing.T) {
	probes := ProbeResults{
		HarnessUnavailable: map[string]string{"codex": "not found on PATH"},
		TrackerUnavailable: map[string]string{"github": "not authenticated"},
	}
	tests := []struct {
		name      string
		plan      initPlan
		confirmed bool
		dryRun    bool
	}{
		{name: "dry run", plan: initPlan{root: t.TempDir(), changes: []string{"write config"}}, confirmed: true, dryRun: true},
		{name: "already initialized", plan: initPlan{}},
		{name: "confirmation declined", plan: initPlan{changes: []string{"replace config"}, requiresConfirmation: true}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var output strings.Builder
			if err := finishInitPlan(&output, test.plan, test.confirmed, test.dryRun, probes); err != nil {
				t.Fatalf("finishInitPlan() error = %v", err)
			}
			if strings.Contains(output.String(), "Next steps") || strings.Contains(output.String(), "✓ Initialized syl") {
				t.Fatalf("output = %q, want no init summary", output.String())
			}
		})
	}
}

func probeCommandDirectory(t *testing.T) string {
	t.Helper()
	path := t.TempDir()
	commands := map[string]string{"gh": "exit 1", "glab": "exit 0"}
	for name, body := range commands {
		commandPath := filepath.Join(path, name)
		if err := os.WriteFile(commandPath, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatalf("write %s stub: %v", name, err)
		}
	}
	return path
}

func TestInitWithoutGitShowsPlanningHintAndCompletes(t *testing.T) {
	root := t.TempDir()
	manifest, err := readSkillManifest()
	if err != nil {
		t.Fatalf("readSkillManifest() error = %v", err)
	}
	answers := make([]string, len(initPromptSpecs(manifest, ProbeResults{}, nil)))
	const hint = noGitPlanHint
	probes := ProbeResults{
		HarnessUnavailable: map[string]string{},
		TrackerUnavailable: map[string]string{},
		RemoteChecked:      true,
	}
	specs := initPromptSpecs(manifest, probes, nil)
	for _, key := range []string{"tracker.issues", "tracker.reviews"} {
		spec := promptSpecFrom(t, specs, key)
		if !strings.Contains(spec.OptionLabels["github"], hint) || !strings.Contains(spec.OptionLabels["gitlab"], hint) {
			t.Fatalf("%s labels = %#v, want no-git hint", key, spec.OptionLabels)
		}
	}
	var output bytes.Buffer
	input := strings.NewReader(strings.Join(answers, "\n") + "\n")
	if err := RunWithOptions(root, input, &output, Options{Probe: func(string) ProbeResults { return probes }}); err != nil {
		t.Fatalf("RunWithOptions() error = %v; output = %q", err, output.String())
	}
	got, err := config.Load(root)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	if got.Tracker.Issues != config.TrackerLocal || got.Tracker.Reviews != config.TrackerLocal {
		t.Fatalf("tracker config = %#v, want local/local defaults", got.Tracker)
	}
}

func TestInitPromptSpecsRoleMultiSelectSkipsUncheckedRoles(t *testing.T) {
	specs := initPromptSpecs(skillManifest{}, ProbeResults{}, nil)
	if len(specs) != 15 {
		t.Fatalf("prompt count without optional skills = %d, want 15", len(specs))
	}
	roleSpec := initPromptSpec(t, skillManifest{}, "roles")
	if roleSpec.Kind != tui.MultiPrompt || roleSpec.Label != "Which roles do you want to customize?" {
		t.Fatalf("role prompt = %#v, want a role multi-select", roleSpec)
	}
	if !reflect.DeepEqual(roleSpec.Options, []string{"plan", "implement", "review"}) {
		t.Fatalf("role options = %#v, want plan, implement, review", roleSpec.Options)
	}

	answers := map[string]tui.Answer{"roles": {Selected: []string{"implement"}}}
	recommended := config.RecommendedRoles()
	for _, spec := range specs {
		if strings.HasSuffix(spec.Key, ".model.other") {
			continue
		}
		isRolePrompt := false
		for _, role := range config.NamedRoles(&recommended) {
			isRolePrompt = isRolePrompt || strings.HasPrefix(spec.Key, role.Name+".")
		}
		if isRolePrompt {
			wantSkipped := !strings.HasPrefix(spec.Key, "implement.")
			if got := spec.Skip == nil || spec.Skip(answers); got != wantSkipped {
				t.Fatalf("role prompt %q skipped = %t, want %t", spec.Key, got, wantSkipped)
			}
		}
	}
}

func TestModelPromptOptionsAndDefaultsFollowSelectedHarness(t *testing.T) {
	for _, test := range []struct {
		name        string
		role        string
		harness     config.Harness
		wantDefault string
		wantModels  []string
	}{
		{name: "claude recommendation", role: "plan", harness: config.HarnessClaude, wantDefault: "claude-opus-5-5", wantModels: []string{"claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5", "claude-fable-5-2", OtherModelOption}},
		{name: "codex first model", role: "plan", harness: config.HarnessCodex, wantDefault: "gpt-6-luna", wantModels: append(config.Models(config.HarnessCodex), OtherModelOption)},
	} {
		t.Run(test.name, func(t *testing.T) {
			spec := initPromptSpec(t, skillManifest{}, test.role+".model")
			answers := map[string]tui.Answer{test.role + ".harness": {Value: string(test.harness)}}
			if got := spec.OptionsFor(answers); !reflect.DeepEqual(got, test.wantModels) {
				t.Fatalf("model options = %#v, want %#v", got, test.wantModels)
			}
			if got := spec.DefaultFor(answers); got != test.wantDefault {
				t.Fatalf("model default = %q, want %q", got, test.wantDefault)
			}
		})
	}
}

func TestOtherModelAnswerIsWrittenAsRoleModel(t *testing.T) {
	answers := map[string]tui.Answer{
		"roles":             {Selected: []string{"plan", "implement", "review"}},
		"plan.harness":      {Value: "codex"},
		"plan.model":        {Value: OtherModelOption},
		"plan.model.other":  {Value: "custom-model"},
		"implement.harness": {Value: "codex"},
		"implement.model":   {Value: "gpt-6-luna"},
		"review.harness":    {Value: "claude"},
		"review.model":      {Value: "claude-sonnet-5-5"},
	}
	got, _ := configFromAnswers(answers, nil)
	if got.Roles.Plan.Model != "custom-model" {
		t.Fatalf("plan model = %q, want typed other model", got.Roles.Plan.Model)
	}
	root := t.TempDir()
	if _, err := config.Write(root, got, config.NoOverwrite); err != nil {
		t.Fatalf("config.Write() error = %v", err)
	}
	contents, err := os.ReadFile(config.Path(root))
	if err != nil {
		t.Fatalf("read written config: %v", err)
	}
	if !strings.Contains(string(contents), `model = "custom-model"`) {
		t.Fatalf("written config = %q, want custom model", contents)
	}
}

func TestRecommendedRoleDefaultsWriteTheSameConfigAsAcceptingEachDefault(t *testing.T) {
	manifest, err := readSkillManifest()
	if err != nil {
		t.Fatalf("readSkillManifest() error = %v", err)
	}
	recommended := runInitForRoleSelection(t, manifest, "none")
	configured := runInitForRoleSelection(t, manifest, "plan,implement,review")
	if !bytes.Equal(recommended, configured) {
		t.Fatalf("recommended config differs from configured defaults:\nrecommended:\n%s\nconfigured:\n%s", recommended, configured)
	}
}

func TestRunWithOptionsUsesDefaultsWithoutReadingInput(t *testing.T) {
	root := t.TempDir()
	var output bytes.Buffer
	if err := RunWithOptions(root, strings.NewReader(""), &output, Options{Yes: true}); err != nil {
		t.Fatalf("RunWithOptions() error = %v; output = %q", err, output.String())
	}
	got, err := config.Load(root)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	if got.Tracker.Issues != config.TrackerGitHub || got.Tracker.Reviews != config.TrackerLocal || got.Roles != config.RecommendedRoles() {
		t.Fatalf("config defaults = %#v, want recommended roles and github/local trackers", got)
	}
	assertOptionalSkillSelection(t, root)
	if !strings.Contains(output.String(), "✓ Initialized syl") || !strings.Contains(output.String(), "Next steps") {
		t.Fatalf("output = %q, want initialization summary", output.String())
	}
	if err := RunWithOptions(root, strings.NewReader(""), &output, Options{Yes: true}); err != nil {
		t.Fatalf("RunWithOptions() on initialized project error = %v", err)
	}
	if !strings.Contains(output.String(), "no changes needed") {
		t.Fatalf("output = %q, want already initialized message", output.String())
	}
}

func TestRunWithOptionsAppliesTrackerAndSkillOverrides(t *testing.T) {
	root := t.TempDir()
	issues := "local"
	reviews := "github"
	options := Options{
		Yes: true, Issues: &issues, Reviews: &reviews,
		Skills: []string{"go-style"},
	}
	if err := RunWithOptions(root, strings.NewReader(""), &bytes.Buffer{}, options); err != nil {
		t.Fatalf("RunWithOptions() error = %v", err)
	}
	got, err := config.Load(root)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	if got.Tracker.Issues != config.TrackerLocal || got.Tracker.Reviews != config.TrackerGitHub {
		t.Fatalf("tracker = %#v, want local/github", got.Tracker)
	}
	assertOptionalSkillSelection(t, root, "go-style")
}

func assertOptionalSkillSelection(t *testing.T, root string, selected ...string) {
	t.Helper()
	manifest, err := readSkillManifest()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range optionalSkillNames(manifest) {
		selectedSkill := slices.Contains(selected, name)
		_, err := os.Stat(filepath.Join(root, ".agents", "skills", name, "SKILL.md"))
		if selectedSkill && err != nil {
			t.Errorf("selected optional skill %q missing: %v", name, err)
		}
		if !selectedSkill && !os.IsNotExist(err) {
			t.Errorf("unselected optional skill %q exists; err = %v", name, err)
		}
	}
}

func TestRunWithOptionsRejectsUnknownValuesBeforeWriting(t *testing.T) {
	unknownTracker := "jira"
	for _, test := range []struct {
		name    string
		options Options
		want    []string
	}{
		{name: "issues tracker", options: Options{Yes: true, Issues: &unknownTracker}, want: []string{"jira", "github", "local", "gitlab"}},
		{name: "reviews tracker", options: Options{Yes: true, Reviews: &unknownTracker}, want: []string{"jira", "github", "local", "gitlab"}},
		{name: "optional skill", options: Options{Yes: true, Skills: []string{"does-not-exist"}}, want: []string{"does-not-exist", "go-style"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			var output bytes.Buffer
			err := RunWithOptions(root, strings.NewReader(""), &output, test.options)
			if err == nil {
				t.Fatal("RunWithOptions() error = nil, want invalid option error")
			}
			for _, value := range test.want {
				if !strings.Contains(err.Error(), value) {
					t.Errorf("error = %q, want %q", err, value)
				}
			}
			entries, readErr := os.ReadDir(root)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if len(entries) != 0 {
				t.Fatalf("project entries = %#v, want no files", entries)
			}
		})
	}
}

func TestRunWithOptionsOverwritesConfigWithoutConfirmation(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".syl"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.Path(root), []byte("old config\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := RunWithOptions(root, strings.NewReader(""), &output, Options{Yes: true}); err != nil {
		t.Fatalf("RunWithOptions() error = %v", err)
	}
	got, err := config.Load(root)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	if got.Tracker.Issues != config.TrackerGitHub || got.Tracker.Reviews != config.TrackerLocal {
		t.Fatalf("tracker = %#v, want github/local defaults", got.Tracker)
	}
	if !strings.Contains(output.String(), "update .syl/config.toml") || !strings.Contains(output.String(), "✓ Initialized syl") {
		t.Fatalf("output = %q, want overwrite plan and successful initialization", output.String())
	}
}

func TestInitCustomizesOnlySelectedRolesThroughTUI(t *testing.T) {
	manifest := skillManifest{}
	for _, test := range []struct {
		name      string
		selected  string
		want      []string
		wantRoles config.RolesConfig
	}{
		{name: "none selected", selected: "none", want: []string{"Issues tracker", "Review log", "Which roles do you want to customize?"}, wantRoles: config.RecommendedRoles()},
		{name: "implement only", selected: "implement", want: []string{"Issues tracker", "Review log", "Which roles do you want to customize?", "implement harness", "implement model", "implement effort"}, wantRoles: config.RecommendedRoles()},
		{name: "all roles", selected: "plan,implement,review", want: []string{"Issues tracker", "Review log", "Which roles do you want to customize?", "plan harness", "plan model", "plan effort", "implement harness", "implement model", "implement effort", "review harness", "review model", "review effort"}, wantRoles: config.RecommendedRoles()},
		{name: "go back and change selection", selected: "back-review", want: []string{"Issues tracker", "Review log", "Which roles do you want to customize?", "implement harness", "Which roles do you want to customize?", "review harness", "review model", "review effort"}, wantRoles: config.RecommendedRoles()},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			var labels []string
			finalizer := func(answers map[string]tui.Answer) (tui.PromptSpec, bool, error) {
				projectConfig, optional := configFromAnswers(answers, nil)
				if len(optional) != 0 {
					t.Fatalf("unexpected optional skills: %v", optional)
				}
				_, err := config.Write(root, projectConfig, config.NoOverwrite)
				return tui.PromptSpec{}, false, err
			}
			renderer := func(view tui.PromptView) string {
				if len(labels) == 0 || labels[len(labels)-1] != view.Label {
					labels = append(labels, view.Label)
				}
				return ""
			}
			input := initTUIInput(t, test.selected)
			if _, err := tui.RunWithRenderer(strings.NewReader(input), &bytes.Buffer{}, initPromptSpecs(manifest, ProbeResults{}, nil), finalizer, renderer); err != nil {
				t.Fatalf("RunWithRenderer() error = %v", err)
			}
			if !reflect.DeepEqual(labels, test.want) {
				t.Fatalf("prompt labels = %#v, want %#v", labels, test.want)
			}
			got, err := config.Load(root)
			if err != nil {
				t.Fatalf("config.Load() error = %v", err)
			}
			if got.Roles != test.wantRoles {
				t.Fatalf("Roles = %#v, want %#v", got.Roles, test.wantRoles)
			}
		})
	}
}

func TestInitPromptRendererHasPlainAndStyledGoldens(t *testing.T) {
	view := tui.PromptView{
		Step: 2, Total: 5, Label: "Issues tracker",
		Options: []tui.PromptOption{
			{Label: "github", Cursor: true},
			{Label: "local"},
			{Label: "gitlab"},
		},
		Hint: "Enter accepts github; arrows navigate; Esc goes back.",
	}
	for _, test := range []struct {
		name  string
		color bool
	}{
		{name: "plain"},
		{name: "styled", color: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			actual := []byte(promptRenderer(ui.Caps{Color: test.color, Width: 48, Unicode: true})(view))
			assertInitializerGolden(t, test.name+"-wizard.golden", actual)
		})
	}
}

func TestRunWithGitLabTrackersWritesLoadableConfig(t *testing.T) {
	root := t.TempDir()
	manifest, err := readSkillManifest()
	if err != nil {
		t.Fatalf("readSkillManifest() error = %v", err)
	}
	answers := make([]string, 0, len(initPromptSpecs(manifest, ProbeResults{}, nil)))
	for _, spec := range initPromptSpecs(manifest, ProbeResults{}, nil) {
		answer := ""
		if spec.Key == "tracker.issues" || spec.Key == "tracker.reviews" {
			answer = "gitlab"
		}
		answers = append(answers, answer)
	}

	var output strings.Builder
	input := strings.NewReader(strings.Join(answers, "\n") + "\n")
	if err := RunWithOptions(root, input, &output, Options{}); err != nil {
		t.Fatalf("Run() error = %v; output = %q", err, output.String())
	}

	got, err := config.Load(root)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	contents, err := os.ReadFile(config.Path(root))
	if err != nil || !strings.Contains(string(contents), "nit_budget = 5") {
		t.Fatalf("init config = %q, error %v", contents, err)
	}
	wantRollover := "# Implementer Rollover: off or iteration-boundary (default: off).\nrollover = \"off\"\n\n[gate]"
	if !strings.Contains(string(contents), wantRollover) {
		t.Fatalf("init config = %q, want the [loop] table to end with %q", contents, wantRollover)
	}
	if got.Loop.RolloverMode() != config.RolloverOff {
		t.Fatalf("Loop.Rollover = %q, want off", got.Loop.Rollover)
	}
	if got.Tracker.Issues != config.TrackerGitLab || got.Tracker.Reviews != config.TrackerGitLab {
		t.Fatalf("tracker = %#v, want gitlab/gitlab", got.Tracker)
	}
}

func TestInitInstallsVerifySkillAndPreservesProjectRecipe(t *testing.T) {
	root := t.TempDir()
	recipePath := writeProjectVerifyRecipe(t, root)

	manifest, err := readSkillManifest()
	if err != nil {
		t.Fatalf("readSkillManifest() error = %v", err)
	}
	answers := make([]string, 0, len(initPromptSpecs(manifest, ProbeResults{}, nil)))
	for range initPromptSpecs(manifest, ProbeResults{}, nil) {
		answers = append(answers, "")
	}
	var output strings.Builder
	if err := RunWithOptions(root, strings.NewReader(strings.Join(answers, "\n")+"\n"), &output, Options{}); err != nil {
		t.Fatalf("Run() error = %v; output = %q", err, output.String())
	}

	installedSkill := filepath.Join(root, ".agents", "skills", "verify", "SKILL.md")
	if _, err := os.Stat(installedSkill); err != nil {
		t.Fatalf("verify skill was not installed: %v", err)
	}
	assertProjectVerifyRecipeUnchanged(t, recipePath)
}

func initPromptSpec(t *testing.T, manifest skillManifest, key string) tui.PromptSpec {
	t.Helper()
	return promptSpecFrom(t, initPromptSpecs(manifest, ProbeResults{}, nil), key)
}

func promptSpecFrom(t *testing.T, specs []tui.PromptSpec, key string) tui.PromptSpec {
	t.Helper()
	for _, spec := range specs {
		if spec.Key == key {
			return spec
		}
	}
	t.Fatalf("prompt spec %q not found", key)
	return tui.PromptSpec{}
}

func runInitForRoleSelection(t *testing.T, manifest skillManifest, selection string) []byte {
	t.Helper()
	answers := make([]string, 0, len(initPromptSpecs(manifest, ProbeResults{}, nil)))
	for _, spec := range initPromptSpecs(manifest, ProbeResults{}, nil) {
		if spec.Key == "roles" {
			answers = append(answers, selection)
			continue
		}
		answers = append(answers, "")
	}
	root := t.TempDir()
	var output strings.Builder
	if err := RunWithOptions(root, strings.NewReader(strings.Join(answers, "\n")+"\n"), &output, Options{}); err != nil {
		t.Fatalf("Run(%s) error = %v; output = %q", selection, err, output.String())
	}
	contents, err := os.ReadFile(config.Path(root))
	if err != nil {
		t.Fatalf("read config after %s init: %v", selection, err)
	}
	return contents
}

func initTUIInput(t *testing.T, selection string) string {
	t.Helper()
	input := "\n\n"
	switch selection {
	case "none":
		return input + "\n"
	case "implement":
		input += "\x1b[B \n"
		return input + strings.Repeat("\n", 3)
	case "plan,implement,review":
		input += " \x1b[B \x1b[B \n"
		return input + strings.Repeat("\n", 9)
	case "back-review":
		input += "\x1b[B \n\x1b[D\x1b[B \x1b[B \n"
		return input + strings.Repeat("\n", 3)
	}
	t.Fatalf("unknown TUI input selection %q", selection)
	return ""
}

func assertInitializerGolden(t *testing.T, name string, actual []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *updateInitializerGolden {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, actual, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(actual, want) {
		t.Fatalf("golden %s mismatch:\n got: %q\nwant: %q", name, actual, want)
	}
}
