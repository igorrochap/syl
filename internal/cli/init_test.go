package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/initializer"
	vendoredskills "github.com/igorrochap/syl/skills"
)

const defaultInitPromptCount = 16

func TestInitUsesInjectedProbeResultsOnce(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	probeCalls := 0
	probe := initializer.ProbeResults{
		HarnessUnavailable: map[string]string{"codex": "not found on PATH"},
		TrackerUnavailable: map[string]string{"github": "not authenticated"},
		RemoteChecked:      true,
		GitRepository:      true,
		OriginRemote:       true,
	}
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{
		Input: defaultInitInput(),
		InitProbe: func(string) initializer.ProbeResults {
			probeCalls++
			return probe
		},
	})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"init"}, &stdout, &stderr); code != 0 {
		t.Fatalf("init code = %d, stderr = %q", code, stderr.String())
	}
	if probeCalls != 1 {
		t.Fatalf("probe calls = %d, want one", probeCalls)
	}
	if !strings.Contains(stdout.String(), "Environment") || !strings.Contains(stdout.String(), "Next steps") || strings.Contains(stdout.String(), "✓ local") {
		t.Fatalf("stdout = %q, want probed environment summary without an unprobed local tracker", stdout.String())
	}
	if _, err := config.Load(root); err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
}

func TestInitSummaryReportsWrittenFilesEnvironmentAndNextSteps(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	probe := initializer.ProbeResults{
		HarnessUnavailable: map[string]string{"claude": "not on PATH", "codex": "not on PATH"},
		TrackerUnavailable: map[string]string{"github": "not authenticated"},
		RemoteChecked:      true,
	}
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{
		InitProbe: func(string) initializer.ProbeResults { return probe },
	})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"init", "--yes", "--skills", "go-style"}, &stdout, &stderr); code != 0 {
		t.Fatalf("init code = %d, stderr = %q", code, stderr.String())
	}
	got := stdout.String()
	for _, want := range []string{
		"✓ Initialized syl in ",
		"Wrote",
		".syl/config.toml",
		"plan claude/claude-opus-5-5 (high)",
		"implement codex/gpt-6-luna (xhigh)",
		"review claude/claude-sonnet-5-5 (medium)",
		"19 skills (1 optional: go-style)",
		"Environment",
		"✗ claude (not on PATH)",
		"✗ codex (not on PATH)",
		"✗ gh (not authenticated)",
		"1. Install claude or switch plan and review harness",
		"2. Install codex or switch implement harness",
		"3. Install or authenticate gh",
		"4. Fill in scripts/quality.sh",
		"5. syl plan --no-remote",
		"6. syl plan \"<topic>\"",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("init output missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "glab (") || strings.Contains(got, "✓ local") {
		t.Errorf("environment includes unselected probes: %q", got)
	}
}

func TestInitWritesSylLockAndLeavesExternalRootLockUntouched(t *testing.T) {
	t.Parallel()
	root := initProjectForSync(t, defaultInitInput())
	rootLock := legacySkillsLock(t, 2, `{"legacy-extra":"retain-me","code-review":{"source":"external/source","sourceType":"github","computedHash":"external-hash"}}`)
	if err := os.Remove(sylLockPath(root)); err != nil {
		t.Fatal(err)
	}
	writeLegacyLockBytes(t, root, rootLock)

	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: unreadableInput{}})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"init", "--yes"}, &stdout, &stderr); code != 0 {
		t.Fatalf("init code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), ".syl/skills-lock.json") {
		t.Fatalf("init output = %q, want .syl/skills-lock.json in the changes", stdout.String())
	}
	if _, err := os.Stat(sylLockPath(root)); err != nil {
		t.Fatalf("init did not write .syl/skills-lock.json: %v", err)
	}
	if lock := readTestSkillsLock(t, root); lock.Skills["legacy-extra"] != "retain-me" {
		t.Fatalf("syl lock records = %#v, want the imported legacy record", lock.Skills)
	}
	if after, err := os.ReadFile(filepath.Join(root, "skills-lock.json")); err != nil || bytes.Contains(after, []byte(`"legacy-extra"`)) || !bytes.Contains(after, []byte(`"code-review"`)) {
		t.Fatalf("root skills-lock.json = %q, %v, want only the external record", after, err)
	}
	if !strings.Contains(stdout.String(), "Moved syl skill records from skills-lock.json to .syl/skills-lock.json.") {
		t.Fatalf("init output = %q, want migration message", stdout.String())
	}
}

func TestInitCleansLegacyRootLockWhenProjectNeedsNoOtherChange(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		rootLock   []byte
		wantExists bool
	}{
		{
			name:       "mixed records",
			rootLock:   legacySkillsLock(t, 2, `{"legacy-extra":"remove-me","code-review":{"source":"external/source","sourceType":"external"}}`),
			wantExists: true,
		},
		{
			name:       "syl only",
			rootLock:   legacySkillsLock(t, 2, `{"legacy-extra":"remove-me"}`),
			wantExists: false,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := initProjectForSync(t, defaultInitInput())
			writeLegacyLockBytes(t, root, test.rootLock)

			app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: unreadableInput{}})
			var stdout, stderr strings.Builder
			if code := app.Run(context.Background(), []string{"init", "--yes"}, &stdout, &stderr); code != 0 {
				t.Fatalf("init code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
			}
			if !strings.Contains(stdout.String(), "Moved syl skill records from skills-lock.json to .syl/skills-lock.json.") {
				t.Fatalf("init output = %q, want migration message", stdout.String())
			}
			path := filepath.Join(root, "skills-lock.json")
			_, err := os.Stat(path)
			if test.wantExists {
				if err != nil {
					t.Fatalf("stat root skills-lock.json: %v", err)
				}
				var document struct {
					Skills map[string]json.RawMessage `json:"skills"`
				}
				contents, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(contents, &document); err != nil {
					t.Fatal(err)
				}
				if document.Skills["legacy-extra"] != nil || document.Skills["code-review"] == nil {
					t.Fatalf("root lock records = %#v, want only external record", document.Skills)
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("root skills-lock.json stat error = %v, want deleted", err)
			}
		})
	}
}

func TestInitSummaryWithOriginOmitsNoRemoteStep(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{
		InitProbe: func(string) initializer.ProbeResults {
			return initializer.ProbeResults{RemoteChecked: true, GitRepository: true, OriginRemote: true}
		},
	})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"init", "--yes"}, &stdout, &stderr); code != 0 {
		t.Fatalf("init code = %d, stderr = %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Next steps") || strings.Contains(stdout.String(), "syl plan --no-remote") {
		t.Fatalf("init output = %q, want summary without no-remote step", stdout.String())
	}
}

func TestInitSummaryOmitsQualityStepWhenScriptExists(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "scripts", "quality.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"init", "--yes"}, &stdout, &stderr); code != 0 {
		t.Fatalf("init code = %d, stderr = %q", code, stderr.String())
	}
	if strings.Contains(stdout.String(), "Fill in scripts/quality.sh") {
		t.Fatalf("init output includes quality step for existing script:\n%s", stdout.String())
	}
	wrote := initSummaryText(stdout.String())
	if strings.Contains(wrote, "scripts/quality.sh") {
		t.Fatalf("Wrote section lists unchanged quality script:\n%s", wrote)
	}
}

func TestInitSummaryWroteListsOnlyFilesChangedByPartialRerun(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	first := New(root, root, testSylHome(t, t.TempDir()), Dependencies{})
	var firstOutput, firstError strings.Builder
	if code := first.Run(context.Background(), []string{"init", "--yes"}, &firstOutput, &firstError); code != 0 {
		t.Fatalf("initial init code = %d, stderr = %q", code, firstError.String())
	}
	if err := os.Remove(filepath.Join(root, "scripts", "quality.sh")); err != nil {
		t.Fatal(err)
	}

	rerun := New(root, root, testSylHome(t, t.TempDir()), Dependencies{})
	var stdout, stderr strings.Builder
	if code := rerun.Run(context.Background(), []string{"init", "--yes"}, &stdout, &stderr); code != 0 {
		t.Fatalf("rerun code = %d, stderr = %q", code, stderr.String())
	}
	wrote := initSummaryText(stdout.String())
	if !strings.Contains(wrote, "scripts/quality.sh") {
		t.Fatalf("Wrote section = %q, want recreated quality script", wrote)
	}
	for _, unchanged := range []string{".syl/config.toml", ".agents/skills/", "AGENTS.md", ".gitignore", "skills-lock.json"} {
		if strings.Contains(wrote, unchanged) {
			t.Errorf("Wrote section = %q, includes unchanged path %q", wrote, unchanged)
		}
	}
}

func defaultInitInput() *strings.Reader {
	return strings.NewReader(strings.Repeat("\n", defaultInitPromptCount))
}

func initInputWithConfirmation(answer string) *strings.Reader {
	lines := make([]string, defaultInitPromptCount+1)
	lines[4] = answer
	return strings.NewReader(strings.Join(lines, "\n") + "\n")
}

func TestInitBlankDirectoryScaffoldsProject(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	input := strings.NewReader(strings.Join([]string{
		"go-style",
		"github",
		"local",
		"plan,implement,review",
		"claude",
		"",
		"high",
		"codex",
		"",
		"xhigh",
		"opencode",
		initializer.OtherModelOption,
		"reviewer",
		"medium",
	}, "\n") + "\n")
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: input})
	var stdout, stderr strings.Builder

	code := app.Run(context.Background(), []string{"init"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("Run() code = %d, want 0; stderr = %q", code, stderr.String())
	}

	for _, skill := range []string{"close-issue", "code-quality", "implement", "refactoring", "tdd"} {
		assertFileExists(t, filepath.Join(root, ".agents", "skills", skill, "SKILL.md"))
	}
	assertFileExists(t, filepath.Join(root, ".agents", "skills", "tdd", "tests.md"))
	assertFileExists(t, filepath.Join(root, ".agents", "skills", "code-quality", "references", "gate-contract.md"))
	assertFileExists(t, filepath.Join(root, ".agents", "skills", "go-style", "SKILL.md"))
	lock := readTestSkillsLock(t, root)
	if lock.Version != 1 || lock.Skills["close-issue"] == "" || lock.Skills["go-style"] == "" {
		t.Fatalf("skills lock = %#v, want hashes for installed core and optional skills", lock)
	}
	for _, skill := range optionalInitSkills(t) {
		if skill == "go-style" {
			continue
		}
		if _, ok := lock.Skills[skill]; ok {
			t.Errorf("skills lock contains unselected optional skill %q", skill)
		}
	}

	assertSymlink(t, filepath.Join(root, ".claude"), ".agents")
	assertSymlink(t, filepath.Join(root, "CLAUDE.md"), "AGENTS.md")
	assertFileExists(t, filepath.Join(root, "AGENTS.md"))
	assertExecutableFile(t, filepath.Join(root, "scripts", "quality.sh"))

	got, err := config.Load(root)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	if got.Tracker.Issues != config.TrackerGitHub || got.Tracker.Reviews != config.TrackerLocal {
		t.Fatalf("tracker = %#v, want github/local", got.Tracker)
	}
	if got.Roles.Plan.Harness != config.HarnessClaude || got.Roles.Plan.Model != "claude-opus-5-5" || got.Roles.Plan.Effort != config.EffortHigh {
		t.Fatalf("plan role = %#v, want configured values", got.Roles.Plan)
	}
	if !got.Roles.Plan.MCP {
		t.Fatal("plan role MCP = false, want true in generated config")
	}
	if got.Roles.Implement.Harness != config.HarnessCodex || got.Roles.Implement.Model != "gpt-6-luna" || got.Roles.Implement.Effort != config.EffortXHigh {
		t.Fatalf("implement role = %#v, want configured values", got.Roles.Implement)
	}
	if !got.Roles.Implement.MCP {
		t.Fatal("implement role MCP = false, want true in generated config")
	}
	if got.Roles.Review.Harness != config.HarnessOpenCode || got.Roles.Review.Model != "reviewer" || got.Roles.Review.Effort != config.EffortMedium {
		t.Fatalf("review role = %#v, want configured values", got.Roles.Review)
	}
	if got.Roles.Review.MCP {
		t.Fatal("review role MCP = true, want false in generated config")
	}
	for name, role := range map[string]config.RoleConfig{
		"plan": got.Roles.Plan, "implement": got.Roles.Implement, "review": got.Roles.Review,
	} {
		if role.SandboxMode != config.SandboxModeFullAccess {
			t.Errorf("%s role sandbox = %q, want full-access", name, role.SandboxMode)
		}
	}
	generated, err := os.ReadFile(config.Path(root))
	if err != nil {
		t.Fatalf("read generated config: %v", err)
	}
	for _, expected := range []string{
		"mcp = true",
		"mcp = false",
		"user/project MCP configuration",
		"Codex ignores this field",
		"blocked-then-retried tool call",
		`sandbox = "full-access"`,
		"Sandbox mode: full-access, workspace-write, or read-only (default: full-access).",
		"Claude ignores this field. syl applies this value over ~/.codex/config.toml.",
	} {
		if !strings.Contains(string(generated), expected) {
			t.Fatalf("generated config = %q, want %q", generated, expected)
		}
	}
}

func TestInitYesUsesDefaultsWithoutReadingInput(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: strings.NewReader("")})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"init", "--yes"}, &stdout, &stderr); code != 0 {
		t.Fatalf("Run() code = %d, stderr = %q", code, stderr.String())
	}
	assertFileExists(t, filepath.Join(root, "AGENTS.md"))
	assertFileExists(t, filepath.Join(root, "scripts", "quality.sh"))
	assertSymlink(t, filepath.Join(root, ".claude"), ".agents")
	assertSymlink(t, filepath.Join(root, "CLAUDE.md"), "AGENTS.md")
	if _, err := os.Stat(filepath.Join(root, ".agents", "skills", "go-style", "SKILL.md")); !os.IsNotExist(err) {
		t.Fatalf("optional go-style skill exists, want no optional skills; err = %v", err)
	}
	got, err := config.Load(root)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	if got.Tracker.Issues != config.TrackerGitHub || got.Tracker.Reviews != config.TrackerLocal || got.Roles != config.RecommendedRoles() {
		t.Fatalf("config defaults = %#v, want recommended roles and github/local trackers", got)
	}
	if !strings.Contains(stdout.String(), "✓ Initialized syl") || !strings.Contains(stdout.String(), "Next steps") {
		t.Fatalf("stdout = %q, want initialization summary", stdout.String())
	}

	wizardRoot := t.TempDir()
	wizard := New(wizardRoot, wizardRoot, testSylHome(t, t.TempDir()), Dependencies{Input: defaultInitInput()})
	var wizardOutput, wizardError strings.Builder
	if code := wizard.Run(context.Background(), []string{"init"}, &wizardOutput, &wizardError); code != 0 {
		t.Fatalf("wizard Run() code = %d, stderr = %q", code, wizardError.String())
	}
	wizardConfig, err := config.Load(wizardRoot)
	if err != nil {
		t.Fatalf("wizard config.Load() error = %v", err)
	}
	got.Tracker = wizardConfig.Tracker
	if !reflect.DeepEqual(got, wizardConfig) {
		t.Fatalf("--yes config differs from wizard defaults apart from Tracker:\n--yes: %#v\nwizard: %#v", got, wizardConfig)
	}
	if gotTree, wizardTree := projectTreeSnapshot(t, root), projectTreeSnapshot(t, wizardRoot); !reflect.DeepEqual(gotTree, wizardTree) {
		t.Fatalf("--yes project tree differs from wizard defaults:\n--yes: %#v\nwizard: %#v", gotTree, wizardTree)
	}
}

func TestInitYesSeedsConfigAndAppliesOverrides(t *testing.T) {
	t.Parallel()
	seed := config.DefaultConfig()
	seed.Tracker = config.TrackerConfig{Issues: config.TrackerGitLab, Reviews: config.TrackerGitHub}
	seed.Roles.Plan = config.RoleConfig{Harness: config.HarnessOpenCode, Model: "custom-plan", Effort: config.EffortLow, MCP: false}
	seed.Roles.Implement = config.RoleConfig{Harness: config.HarnessClaude, Model: "claude-haiku-5-5", Effort: config.EffortMedium, MCP: true}
	seed.Roles.Review = config.RoleConfig{Harness: config.HarnessCodex, Model: "custom-review", Effort: config.EffortHigh, MCP: true}
	seed.Loop.MaxIterations = 9
	seed.Notifications.Enabled = false
	seed.Worktree.Setup = "make setup"
	seed.Publish.Language = "pt_br"
	seed.Gate.ProtectedPaths = []string{"internal/secure"}
	seedPath := writeInitSeedConfig(t, seed)
	parsedSeed, err := config.LoadFile(seedPath)
	if err != nil {
		t.Fatalf("load seed config: %v", err)
	}

	for _, test := range []struct {
		name string
		args []string
		want config.Tracker
	}{
		{name: "seed values", args: []string{"init", "--yes", "--config", seedPath}, want: config.TrackerGitLab},
		{name: "explicit issue override", args: []string{"init", "--yes", "--config", seedPath, "--issues", "local"}, want: config.TrackerLocal},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: strings.NewReader("")})
			var stdout, stderr strings.Builder
			if code := app.Run(context.Background(), test.args, &stdout, &stderr); code != 0 {
				t.Fatalf("Run() code = %d, stderr = %q", code, stderr.String())
			}
			got, err := config.Load(root)
			if err != nil {
				t.Fatalf("config.Load() error = %v", err)
			}
			want := parsedSeed
			want.Tracker.Issues = test.want
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("config = %#v, want seeded config %#v", got, want)
			}
		})
	}
}

func TestInitConfigSeedErrorsBeforePromptOrWrite(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		seedPath  func(*testing.T) string
		wantError string
	}{
		{name: "empty", seedPath: func(*testing.T) string { return "" }, wantError: "--config requires a file path"},
		{name: "missing", seedPath: func(t *testing.T) string { return filepath.Join(t.TempDir(), "missing.toml") }, wantError: "config file"},
		{name: "invalid", seedPath: func(t *testing.T) string {
			path := filepath.Join(t.TempDir(), "invalid.toml")
			if err := os.WriteFile(path, []byte("[tracker]\nissues = \"jira\"\nreviews = \"local\"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			return path
		}, wantError: "tracker.issues: invalid value \"jira\""},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			seedPath := test.seedPath(t)
			app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: strings.NewReader("")})
			var stdout, stderr strings.Builder
			if code := app.Run(context.Background(), []string{"init", "--config", seedPath}, &stdout, &stderr); code == 0 {
				t.Fatalf("Run() code = 0, want failure; stdout = %q", stdout.String())
			}
			wantValues := []string{test.wantError}
			if seedPath != "" {
				wantValues = append(wantValues, seedPath)
			}
			for _, want := range wantValues {
				if !strings.Contains(stderr.String(), want) {
					t.Errorf("stderr = %q, want %q", stderr.String(), want)
				}
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want no prompt output", stdout.String())
			}
			if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
				t.Fatalf("root entries = %#v, error %v; want no writes", entries, err)
			}
		})
	}
}

func writeInitSeedConfig(t *testing.T, seed config.Config) string {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "config.toml")
	if err := os.WriteFile(path, []byte(config.Render(seed)), 0o644); err != nil {
		t.Fatalf("write seed config: %v", err)
	}
	return path
}

func TestInitDryRunYesPrintsPlanWithoutChangingDirectoryOrRegistry(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	sylHome := t.TempDir()
	app := New(root, root, testSylHome(t, sylHome), Dependencies{Input: strings.NewReader("")})
	var stdout, stderr strings.Builder

	if code := app.Run(context.Background(), []string{"init", "--yes", "--dry-run"}, &stdout, &stderr); code != 0 {
		t.Fatalf("Run() code = %d, want 0; stderr = %q", code, stderr.String())
	}
	if got := projectTreeSnapshot(t, root); len(got) != 0 {
		t.Fatalf("project tree after dry-run = %#v, want empty", got)
	}
	if !strings.Contains(stdout.String(), "Changes:\n") || !strings.Contains(stdout.String(), "write .syl/config.toml") {
		t.Fatalf("stdout = %q, want planned change list", stdout.String())
	}
	if !strings.Contains(stdout.String(), "Config (.syl/config.toml):\n") || !strings.Contains(stdout.String(), config.Render(config.DefaultConfig())) {
		t.Fatalf("stdout = %q, want rendered config", stdout.String())
	}
	if strings.Contains(stdout.String(), "Next steps") {
		t.Fatalf("stdout = %q, dry-run must not print the closing summary", stdout.String())
	}
	if _, err := os.Stat(filepath.Join(sylHome, "projects.json")); !os.IsNotExist(err) {
		t.Fatalf("registry stat error = %v, want no project registry", err)
	}
}

func TestInitDryRunWizardSkipsConfirmationAndWritesNothing(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	sylHome := t.TempDir()
	setup := New(root, root, testSylHome(t, sylHome), Dependencies{Input: strings.NewReader("")})
	var setupOutput, setupError strings.Builder
	if code := setup.Run(context.Background(), []string{"init", "--yes"}, &setupOutput, &setupError); code != 0 {
		t.Fatalf("setup init code = %d, stderr = %q", code, setupError.String())
	}
	projectConfig, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	projectConfig.Roles.Implement.Model = "legacy-model"
	if _, err := config.Write(root, projectConfig, config.OverwriteExisting); err != nil {
		t.Fatal(err)
	}
	before := projectTreeSnapshot(t, root)
	app := New(root, root, testSylHome(t, sylHome), Dependencies{Input: defaultInitInput()})
	var stdout, stderr strings.Builder

	if code := app.Run(context.Background(), []string{"init", "--dry-run"}, &stdout, &stderr); code != 0 {
		t.Fatalf("Run() code = %d, want 0; stderr = %q", code, stderr.String())
	}
	if strings.Contains(stdout.String(), "Apply these changes?") {
		t.Fatalf("stdout = %q, must not prompt for confirmation", stdout.String())
	}
	if !strings.Contains(stdout.String(), "Changes:\n") {
		t.Fatalf("stdout = %q, want wizard change list", stdout.String())
	}
	if !strings.Contains(stdout.String(), "roles.implement.model: legacy-model → gpt-6-luna") {
		t.Fatalf("stdout = %q, want planned Role model change", stdout.String())
	}
	if after := projectTreeSnapshot(t, root); !reflect.DeepEqual(after, before) {
		t.Fatalf("project tree changed after dry-run:\nbefore: %#v\nafter: %#v", before, after)
	}
}

func TestInitDryRunWizardConfirmationWithPTY(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	sylHome := t.TempDir()
	setup := New(root, root, testSylHome(t, sylHome), Dependencies{Input: strings.NewReader("")})
	var setupOutput, setupError strings.Builder
	if code := setup.Run(context.Background(), []string{"init", "--yes"}, &setupOutput, &setupError); code != 0 {
		t.Fatalf("setup init code = %d, stderr = %q", code, setupError.String())
	}
	projectConfig, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	projectConfig.Roles.Implement.Model = "legacy-model"
	if _, err := config.Write(root, projectConfig, config.OverwriteExisting); err != nil {
		t.Fatal(err)
	}
	before := projectTreeSnapshot(t, root)

	master, terminal, err := pty.Open()
	if err != nil {
		t.Fatalf("open PTY: %v", err)
	}
	defer func() {
		if err := master.Close(); err != nil {
			t.Errorf("close PTY master: %v", err)
		}
	}()
	terminalClosed := false
	defer func() {
		if !terminalClosed {
			if err := terminal.Close(); err != nil {
				t.Errorf("close PTY terminal: %v", err)
			}
		}
	}()
	if err := pty.Setsize(terminal, &pty.Winsize{Rows: 30, Cols: 120}); err != nil {
		t.Fatalf("size PTY: %v", err)
	}
	app := New(root, root, testSylHome(t, sylHome), Dependencies{Input: terminal})
	var stderr strings.Builder
	terminalOutput := make(chan []byte, 8)
	terminalReadError := make(chan error, 1)
	go func() {
		buffer := make([]byte, 4096)
		for {
			count, err := master.Read(buffer)
			if count > 0 {
				terminalOutput <- append([]byte(nil), buffer[:count]...)
			}
			if err != nil {
				terminalReadError <- err
				return
			}
		}
	}()
	var visible bytes.Buffer
	readUntil := func(markers ...string) (string, error) {
		timeout := time.NewTimer(10 * time.Second)
		defer timeout.Stop()
		for {
			for _, marker := range markers {
				if strings.Contains(visible.String(), marker) {
					return marker, nil
				}
			}
			select {
			case chunk := <-terminalOutput:
				_, _ = visible.Write(chunk)
			case err := <-terminalReadError:
				return "", err
			case <-timeout.C:
				return "", fmt.Errorf("timed out waiting for %q", markers)
			}
		}
	}
	commandDone := make(chan int, 1)
	go func() {
		commandDone <- app.Run(context.Background(), []string{"init", "--dry-run"}, terminal, &stderr)
	}()
	for step := 1; step <= 4; step++ {
		marker := fmt.Sprintf("Step %d of 4:", step)
		if _, err := readUntil(marker); err != nil {
			t.Fatalf("wait for wizard prompt %d: %v; output = %q", step, err, visible.String())
		}
		if _, err := master.Write([]byte{'\r'}); err != nil {
			t.Fatalf("answer wizard prompt %d: %v", step, err)
		}
	}
	marker, err := readUntil("Apply these changes?", "roles.implement.model: legacy-model → gpt-6-luna")
	if err != nil {
		t.Fatalf("wait for finalizer result: %v; output = %q", err, visible.String())
	}
	if marker == "Apply these changes?" {
		t.Fatalf("PTY output = %q, want no confirmation prompt", visible.String())
	}
	select {
	case code := <-commandDone:
		if code != 0 {
			t.Fatalf("PTY init code = %d, stderr = %q", code, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("PTY init did not finish after wizard answers")
	}
	if err := terminal.Close(); err != nil {
		t.Fatalf("close PTY terminal: %v", err)
	}
	terminalClosed = true
	if !strings.Contains(visible.String(), "roles.implement.model: legacy-model → gpt-6-luna") {
		t.Fatalf("PTY output = %q, want planned Role model change", visible.String())
	}
	if after := projectTreeSnapshot(t, root); !reflect.DeepEqual(after, before) {
		t.Fatalf("project tree changed after PTY dry-run:\nbefore: %#v\nafter: %#v", before, after)
	}
}

func TestInitDryRunFullyInitializedProjectReportsNoChanges(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	sylHome := t.TempDir()
	setup := New(root, root, testSylHome(t, sylHome), Dependencies{Input: strings.NewReader("")})
	var setupOutput, setupError strings.Builder
	if code := setup.Run(context.Background(), []string{"init", "--yes"}, &setupOutput, &setupError); code != 0 {
		t.Fatalf("setup init code = %d, stderr = %q", code, setupError.String())
	}
	app := New(root, root, testSylHome(t, sylHome), Dependencies{Input: strings.NewReader("")})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"init", "--yes", "--dry-run"}, &stdout, &stderr); code != 0 {
		t.Fatalf("dry-run code = %d, stderr = %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Project is already initialized; no changes needed.") {
		t.Fatalf("stdout = %q, want already-initialized message", stdout.String())
	}
	if strings.Contains(stdout.String(), "roles.") || strings.Contains(stdout.String(), "update .syl/config.toml") {
		t.Fatalf("stdout = %q, want no planned changes", stdout.String())
	}
}

func TestInitRerunWithNoChangesPrintsNoSummary(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for iteration := 0; iteration < 2; iteration++ {
		app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{})
		var stdout, stderr strings.Builder
		if code := app.Run(context.Background(), []string{"init", "--yes"}, &stdout, &stderr); code != 0 {
			t.Fatalf("init code = %d, stderr = %q", code, stderr.String())
		}
		if iteration == 0 {
			if !strings.Contains(stdout.String(), "✓ Initialized syl") || !strings.Contains(stdout.String(), "Next steps") {
				t.Fatalf("initial init output = %q, want summary", stdout.String())
			}
			continue
		}
		if !strings.Contains(stdout.String(), "Project is already initialized; no changes needed.") || strings.Contains(stdout.String(), "Next steps") {
			t.Fatalf("rerun output = %q, want already-initialized message", stdout.String())
		}
	}
}

func initSummaryText(output string) string {
	start := strings.Index(output, "Wrote\n")
	if start == -1 {
		return ""
	}
	section := output[start+len("Wrote\n"):]
	if end := strings.Index(section, "Environment\n"); end >= 0 {
		return section[:end]
	}
	return section
}

func TestInitDryRunShowsOnlyChangedConfigKeys(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		model     string
		wantLine  string
		wantNoKey bool
	}{
		{name: "one changed key", model: "legacy-model", wantLine: "roles.implement.model: legacy-model → gpt-6-luna"},
		{name: "matching config", model: config.RecommendedRoles().Implement.Model, wantNoKey: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			projectConfig := config.DefaultConfig()
			projectConfig.Roles.Implement.Model = test.model
			if _, err := config.Write(root, projectConfig, config.NoOverwrite); err != nil {
				t.Fatal(err)
			}
			before := projectTreeSnapshot(t, root)
			sylHome := t.TempDir()
			app := New(root, root, testSylHome(t, sylHome), Dependencies{Input: strings.NewReader("")})
			var stdout, stderr strings.Builder

			if code := app.Run(context.Background(), []string{"init", "--yes", "--dry-run"}, &stdout, &stderr); code != 0 {
				t.Fatalf("Run() code = %d, want 0; stderr = %q", code, stderr.String())
			}
			if test.wantNoKey {
				if strings.Contains(stdout.String(), "roles.") {
					t.Fatalf("stdout = %q, want no config key lines", stdout.String())
				}
			} else if strings.Count(stdout.String(), "roles.") != 1 || !strings.Contains(stdout.String(), test.wantLine) {
				t.Fatalf("stdout = %q, want exactly %q", stdout.String(), test.wantLine)
			}
			if after := projectTreeSnapshot(t, root); !reflect.DeepEqual(after, before) {
				t.Fatalf("project tree changed after dry-run:\nbefore: %#v\nafter: %#v", before, after)
			}
			if _, err := os.Stat(filepath.Join(sylHome, "projects.json")); !os.IsNotExist(err) {
				t.Fatalf("registry stat error = %v, want no project registry", err)
			}
		})
	}
}

func projectTreeSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	snapshot := make(map[string]string)
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path != root {
			relative, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			if entry.Type()&os.ModeSymlink != 0 {
				target, err := os.Readlink(path)
				if err != nil {
					return err
				}
				snapshot[relative] = "symlink:" + target
				return nil
			}
			if entry.IsDir() {
				snapshot[relative] = "directory"
				return nil
			}
			contents, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			snapshot[relative] = fmt.Sprintf("%#o:%s", info.Mode().Perm(), contents)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func optionalInitSkills(t *testing.T) []string {
	t.Helper()
	contents, err := fs.ReadFile(vendoredskills.Assets, "manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Skills []struct {
			Name           string `json:"name"`
			Classification string `json:"classification"`
		} `json:"skills"`
	}
	if err := json.Unmarshal(contents, &manifest); err != nil {
		t.Fatal(err)
	}
	var optional []string
	for _, skill := range manifest.Skills {
		if skill.Classification == "optional" {
			optional = append(optional, skill.Name)
		}
	}
	return optional
}

func TestInitYesTrackerAndSkillOverrides(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: strings.NewReader("")})
	var stdout, stderr strings.Builder
	args := []string{"init", "--yes", "--issues", "local", "--reviews", "github", "--skills", "go-style, go-style"}
	if code := app.Run(context.Background(), args, &stdout, &stderr); code != 0 {
		t.Fatalf("Run() code = %d, stderr = %q", code, stderr.String())
	}
	got, err := config.Load(root)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	if got.Tracker.Issues != config.TrackerLocal || got.Tracker.Reviews != config.TrackerGitHub {
		t.Fatalf("tracker = %#v, want local/github", got.Tracker)
	}
	assertFileExists(t, filepath.Join(root, ".agents", "skills", "go-style", "SKILL.md"))
	for _, skill := range optionalInitSkills(t) {
		if skill == "go-style" {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, ".agents", "skills", skill, "SKILL.md")); !os.IsNotExist(err) {
			t.Errorf("unselected optional skill %q exists; err = %v", skill, err)
		}
	}
}

func TestInitYesRejectsUnknownOverridesBeforeWriting(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		args       []string
		wantError  string
		wantValues []string
	}{
		{name: "tracker", args: []string{"init", "--yes", "--issues", "jira"}, wantError: "jira", wantValues: []string{"github", "local", "gitlab"}},
		{name: "optional skill", args: []string{"init", "--yes", "--skills", "does-not-exist"}, wantError: "does-not-exist", wantValues: []string{"go-style"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: strings.NewReader("")})
			var stdout, stderr strings.Builder
			if code := app.Run(context.Background(), test.args, &stdout, &stderr); code == 0 {
				t.Fatalf("Run() code = 0, want failure; stdout = %q", stdout.String())
			}
			for _, value := range append([]string{test.wantError}, test.wantValues...) {
				if !strings.Contains(stderr.String(), value) {
					t.Errorf("stderr = %q, want %q", stderr.String(), value)
				}
			}
			entries, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("root entries = %#v, want no files", entries)
			}
		})
	}
}

func TestInitYesOverwritesExistingConfig(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".syl"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.Path(root), []byte("old config\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: strings.NewReader("")})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"init", "--yes"}, &stdout, &stderr); code != 0 {
		t.Fatalf("Run() code = %d, stderr = %q", code, stderr.String())
	}
	got, err := config.Load(root)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	if got.Tracker.Issues != config.TrackerGitHub || got.Tracker.Reviews != config.TrackerLocal {
		t.Fatalf("tracker = %#v, want github/local defaults", got.Tracker)
	}
}

func TestInitYesReplacesExistingClaudeSymlink(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	linkPath := filepath.Join(root, ".claude")
	if err := os.Symlink("old-target", linkPath); err != nil {
		t.Fatal(err)
	}
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: strings.NewReader("")})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"init", "--yes"}, &stdout, &stderr); code != 0 {
		t.Fatalf("Run() code = %d, stderr = %q", code, stderr.String())
	}
	assertSymlink(t, linkPath, ".agents")
	if !strings.Contains(stdout.String(), "replace .claude symlink with symlink to .agents") {
		t.Fatalf("stdout = %q, want planned symlink replacement", stdout.String())
	}
}

func TestInitOverrideRequiresYes(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		args []string
	}{
		{name: "issues", args: []string{"init", "--issues", "local"}},
		{name: "reviews", args: []string{"init", "--reviews", "github"}},
		{name: "skills", args: []string{"init", "--skills", "go-style"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: strings.NewReader("")})
			var stdout, stderr strings.Builder
			if code := app.Run(context.Background(), test.args, &stdout, &stderr); code == 0 {
				t.Fatalf("Run() code = 0, want failure; stdout = %q", stdout.String())
			}
			wantError := "--" + test.name + " requires --yes"
			if !strings.Contains(stderr.String(), wantError) {
				t.Fatalf("stderr = %q, want %q", stderr.String(), wantError)
			}
			entries, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("root entries = %#v, want no files", entries)
			}
		})
	}
}

func TestInitReturnsConfigLoadError(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	input := strings.NewReader(strings.Join([]string{
		"",
		"github",
		"local",
		"plan,implement,review",
		"claude",
		initializer.OtherModelOption,
		"not-a-claude-model",
		"high",
		"codex",
		"",
		"xhigh",
		"opencode",
		"",
		"medium",
	}, "\n") + "\n")
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: input})
	var stdout, stderr strings.Builder

	if code := app.Run(context.Background(), []string{"init"}, &stdout, &stderr); code == 0 {
		t.Fatalf("Run() code = 0, want config load failure; stdout = %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "roles.plan.model") {
		t.Fatalf("stderr = %q, want config validation error", stderr.String())
	}
}

func TestInitQualityScriptDispatchesGates(t *testing.T) {
	t.Parallel()
	root := initQualityScriptProject(t)
	gateNames := []string{"format", "vet", "style", "complexity", "coverage", "tests", "architecture"}

	listOutput, listError, listCode := runQualityScript(t, root, "--list")
	if listCode != 0 || listError != "" {
		t.Fatalf("quality.sh --list = code %d, stderr %q; want success", listCode, listError)
	}
	wantGates := strings.Join(gateNames, "\n") + "\n"
	if listOutput != wantGates {
		t.Fatalf("quality.sh --list = %q, want %q", listOutput, wantGates)
	}

	allOutput, allError, allCode := runQualityScript(t, root)
	if allCode != 0 || allError != "" {
		t.Fatalf("quality.sh = code %d, stderr %q; want success", allCode, allError)
	}
	if strings.Count(allOutput, "SKIP") != 7 {
		t.Fatalf("quality.sh output = %q, want seven skipped gates", allOutput)
	}
	summaryLines := strings.Split(strings.TrimSuffix(allOutput, "\n"), "\n")
	hasSummaryHeader := strings.HasPrefix(allOutput, "QUALITY GATE\n")
	headerLineCount := 1
	hasOneResultLinePerGate := len(summaryLines) == headerLineCount+len(gateNames)
	hasValidSummaryBlock := hasSummaryHeader && hasOneResultLinePerGate
	if !hasValidSummaryBlock {
		t.Fatalf("quality.sh output = %q, want a header and one line for each gate", allOutput)
	}

	oneOutput, oneError, oneCode := runQualityScript(t, root, "format")
	if oneCode != 0 || oneError != "" {
		t.Fatalf("quality.sh format = code %d, stderr %q; want success", oneCode, oneError)
	}
	if strings.Count(oneOutput, "SKIP") != 1 || strings.Contains(oneOutput, "  vet") {
		t.Fatalf("quality.sh format output = %q, want only format", oneOutput)
	}

	unknownOutput, unknownError, unknownCode := runQualityScript(t, root, "typo")
	if unknownCode == 0 || unknownError != "" {
		t.Fatalf("quality.sh typo = code %d, stderr %q; want non-zero stdout error", unknownCode, unknownError)
	}
	for _, gate := range []string{"format", "vet", "style", "complexity", "coverage", "tests", "architecture"} {
		if !strings.Contains(unknownOutput, gate) {
			t.Fatalf("quality.sh typo output = %q, want known gate %q", unknownOutput, gate)
		}
	}
}

func TestInitQualityScriptRunsGatesSequentiallyByDefault(t *testing.T) {
	t.Parallel()
	root := initQualityScriptProject(t)
	configureQualityGate(t, root, "format", `
  touch format.finished
  printf '%s\n' 'PASS  format completed'
`)
	configureQualityGate(t, root, "vet", `
  if [[ ! -f format.finished ]]; then
    printf '%s\n' 'vet ran before format finished'
    return 1
  fi
  printf '%s\n' 'PASS  vet completed'
`)

	output, stderr, code := runQualityScript(t, root)
	if code != 0 || stderr != "" {
		t.Fatalf("quality.sh = code %d, stderr %q; want sequential gates to pass", code, stderr)
	}
	if !strings.Contains(output, "format        PASS") || !strings.Contains(output, "vet           PASS") {
		t.Fatalf("quality.sh output = %q, want both configured gates to pass", output)
	}
	if strings.Count(output, "SKIP") != 5 {
		t.Fatalf("quality.sh output = %q, want five unconfigured gates to be skipped", output)
	}
}

func TestInitQualityScriptRunsDeclaredGatesConcurrentlyInFixedOrder(t *testing.T) {
	t.Parallel()
	root := initQualityScriptProject(t)
	declareConcurrentGates(t, root, "format", "vet")
	barrierPath := filepath.Join(root, "vet.finished")
	if err := syscall.Mkfifo(barrierPath, 0o600); err != nil {
		t.Fatal(err)
	}
	configureQualityGate(t, root, "format", `
  IFS= read -r gate_finished < vet.finished
  if [[ "$gate_finished" != done ]]; then
    printf '%s\n' 'vet did not finish while format was running'
    return 1
  fi
  printf '%s\n' 'PASS  format completed late'
`)
	configureQualityGate(t, root, "vet", `
  printf '%s\n' done > vet.finished
  printf '%s\n' 'vet failed'
  return 1
`)

	commandContext, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(commandContext, filepath.Join(root, "scripts", "quality.sh"))
	command.Dir = root
	command.Cancel = func() error {
		return command.Process.Signal(syscall.SIGTERM)
	}
	command.WaitDelay = 5 * time.Second
	var output, stderr strings.Builder
	command.Stdout = &output
	command.Stderr = &stderr
	runErr := command.Run()
	if commandContext.Err() != nil {
		t.Fatalf("quality.sh did not open the concurrent barrier before timeout; stdout = %q", output.String())
	}
	var exitError *exec.ExitError
	if !errors.As(runErr, &exitError) || exitError.ExitCode() == 0 {
		t.Fatalf("quality.sh error = %v, stderr %q, stdout %q; want the failing Gate to return non-zero", runErr, stderr.String(), output.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("quality.sh stderr = %q; want no stderr", stderr.String())
	}
	if !strings.Contains(output.String(), "format        PASS") || !strings.Contains(output.String(), "vet           FAIL") {
		t.Fatalf("quality.sh output = %q, want late format pass and vet failure", output.String())
	}
	if strings.Index(output.String(), "format        PASS") > strings.Index(output.String(), "vet           FAIL") {
		t.Fatalf("quality.sh output = %q, want summary in fixed Gate order", output.String())
	}
}

func TestInitQualityScriptDoesNotPassCallerStdinToConcurrentGates(t *testing.T) {
	t.Parallel()
	root := initQualityScriptProject(t)
	qualityPath := filepath.Join(root, "scripts", "quality.sh")
	declareConcurrentGates(t, root, "format", "vet")
	for _, gate := range []string{"format", "vet"} {
		configureQualityGate(t, root, gate, `
  if IFS= read -r value; then
    printf '%s\n' 'Gate received caller input'
    return 1
  fi
  printf '%s\n' 'PASS  Gate did not read caller input'
`)
	}

	command := exec.Command(qualityPath)
	command.Dir = root
	command.Stdin = bytes.NewBufferString("caller input\n")
	var stdout, stderr strings.Builder
	command.Stdout = &stdout
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		t.Fatalf("quality.sh = %v, stderr %q, stdout %q; want concurrent Gates to receive no stdin", err, stderr.String(), stdout.String())
	}
	if !strings.Contains(stdout.String(), "format        PASS") || !strings.Contains(stdout.String(), "vet           PASS") {
		t.Fatalf("quality.sh output = %q, want both concurrent Gates to pass", stdout.String())
	}
}

func TestInitQualityScriptStopsConcurrentGatesOnTermination(t *testing.T) {
	root := initQualityScriptProject(t)
	qualityPath := filepath.Join(root, "scripts", "quality.sh")
	declareConcurrentGates(t, root, "format", "vet")
	configureQualityGate(t, root, "format", `
  touch format.started
  while [[ ! -f format.release ]]; do sleep 0.01; done
  touch format.finished
`)
	configureQualityGate(t, root, "vet", `
  touch vet.started
  while [[ ! -f vet.release ]]; do sleep 0.01; done
  touch vet.finished
`)

	temporaryDirectory := filepath.Join(root, "quality-tmp")
	if err := os.Mkdir(temporaryDirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(qualityPath)
	command.Dir = root
	command.Env = append(os.Environ(), "TMPDIR="+temporaryDirectory)
	if err := command.Start(); err != nil {
		t.Fatalf("start quality.sh: %v", err)
	}
	waited := false
	t.Cleanup(func() {
		if waited {
			return
		}
		_ = command.Process.Signal(syscall.SIGTERM)
		_ = command.Wait()
	})

	startedPaths := []string{filepath.Join(root, "format.started"), filepath.Join(root, "vet.started")}
	if err := waitForFiles(startedPaths); err != nil {
		t.Fatal(err)
	}
	workerPIDs := readWorkerPIDs(t, temporaryDirectory, len(startedPaths))

	if err := command.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("send TERM to quality.sh: %v", err)
	}
	waitErr := command.Wait()
	waited = true
	if waitErr == nil {
		t.Fatal("quality.sh exited successfully after TERM")
	}
	for _, path := range []string{filepath.Join(root, "format.finished"), filepath.Join(root, "vet.finished")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("Gate continued after TERM; found %s", path)
		}
	}
	for _, pid := range workerPIDs {
		if err := waitForProcessExit(pid); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(temporaryDirectory)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("temporary result directory leaked after TERM: %v", entries)
	}
}

func declareConcurrentGates(t *testing.T, root string, gates ...string) {
	t.Helper()
	qualityPath := filepath.Join(root, "scripts", "quality.sh")
	contents, err := os.ReadFile(qualityPath)
	if err != nil {
		t.Fatal(err)
	}
	script := string(contents)
	declaration := "concurrent_gates=(" + strings.Join(gates, " ") + ")"
	updated := strings.Replace(script, "concurrent_gates=()", declaration, 1)
	if updated == script {
		t.Fatal("did not declare concurrent Gates")
	}
	if err := os.WriteFile(qualityPath, []byte(updated), 0o755); err != nil {
		t.Fatal(err)
	}
}

func waitForFiles(paths []string) error {
	deadline := time.Now().Add(30 * time.Second)
	for {
		allExist := true
		for _, path := range paths {
			if _, err := os.Stat(path); err != nil {
				allExist = false
				break
			}
		}
		if allExist {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for files %v", paths)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func readWorkerPIDs(t *testing.T, temporaryDirectory string, workerCount int) []int {
	t.Helper()
	directories, err := os.ReadDir(temporaryDirectory)
	if err != nil {
		t.Fatal(err)
	}
	resultDirectory := ""
	for _, entry := range directories {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), "quality-gates.") {
			resultDirectory = filepath.Join(temporaryDirectory, entry.Name())
			break
		}
	}
	if resultDirectory == "" {
		t.Fatal("quality result directory is missing")
	}
	pids := make([]int, 0, workerCount)
	for index := 0; index < workerCount; index++ {
		contents, err := os.ReadFile(filepath.Join(resultDirectory, "pid."+strconv.Itoa(index)))
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(contents)))
		if err != nil {
			t.Fatalf("parse worker %d PID: %v", index, err)
		}
		pids = append(pids, pid)
	}
	return pids
}

func waitForProcessExit(pid int) error {
	deadline := time.Now().Add(30 * time.Second)
	for {
		err := syscall.Kill(-pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("check worker process group %d: %w", pid, err)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("worker process group %d did not exit", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func configureQualityGate(t *testing.T, root, gate, body string) {
	t.Helper()
	qualityPath := filepath.Join(root, "scripts", "quality.sh")
	contents, err := os.ReadFile(qualityPath)
	if err != nil {
		t.Fatal(err)
	}
	script := string(contents)
	functionStart := strings.Index(script, gate+"() {\n")
	if functionStart < 0 {
		t.Fatalf("quality.sh does not define %s", gate)
	}
	bodyStart := functionStart + len(gate+"() {\n")
	functionEnd := strings.Index(script[bodyStart:], "\n}\n")
	if functionEnd < 0 {
		t.Fatalf("quality.sh has no end for %s", gate)
	}
	updated := script[:bodyStart] + strings.Trim(body, "\n") + script[bodyStart+functionEnd:]
	if err := os.WriteFile(qualityPath, []byte(updated), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestQualityScriptContinuesAfterFailureAndWritesGitHubSummary(t *testing.T) {
	t.Parallel()
	root := initQualityScriptProject(t)
	qualityPath := filepath.Join(root, "scripts", "quality.sh")
	contents, err := os.ReadFile(qualityPath)
	if err != nil {
		t.Fatal(err)
	}
	contentsString := strings.Replace(string(contents),
		"format() {\n  # Put the format command for this project here.\n  printf '%s\\n' \"SKIP  not configured\"",
		"format() {\n  return 1", 1)
	if contentsString == string(contents) {
		t.Fatal("did not configure format gate to fail")
	}
	if err := os.WriteFile(qualityPath, []byte(contentsString), 0o755); err != nil {
		t.Fatal(err)
	}

	failureOutput, failureError, failureCode := runQualityScript(t, root)
	if failureCode == 0 || failureError != "" {
		t.Fatalf("quality.sh after format failure = code %d, stderr %q; want non-zero stdout report", failureCode, failureError)
	}
	if !strings.Contains(failureOutput, "format        FAIL") || !strings.Contains(failureOutput, "architecture  SKIP") {
		t.Fatalf("quality.sh after format failure = %q, want failure and final gate", failureOutput)
	}
	if strings.Count(failureOutput, "SKIP") != 6 {
		t.Fatalf("quality.sh after format failure = %q, want six skipped gates", failureOutput)
	}

	summaryPath := filepath.Join(root, "quality-summary.md")
	summaryOutput, summaryError, summaryCode := runQualityScriptWithEnvironment(t, root, []string{"GITHUB_STEP_SUMMARY=" + summaryPath})
	if summaryCode == 0 || summaryError != "" {
		t.Fatalf("quality.sh with GitHub summary = code %d, stderr %q; want non-zero stdout report", summaryCode, summaryError)
	}
	summaryContents, err := os.ReadFile(summaryPath)
	if err != nil {
		t.Fatalf("read GitHub summary: %v", err)
	}
	if string(summaryContents) != summaryOutput {
		t.Fatalf("GitHub summary = %q, stdout = %q; want identical reports", summaryContents, summaryOutput)
	}

	_, emptySummaryError, emptySummaryCode := runQualityScriptWithEnvironment(t, root, []string{"GITHUB_STEP_SUMMARY="})
	if emptySummaryCode == 0 || emptySummaryError != "" {
		t.Fatalf("quality.sh with empty GitHub summary = code %d, stderr %q; want non-zero gate result only", emptySummaryCode, emptySummaryError)
	}
}

func initQualityScriptProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: defaultInitInput()})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"init"}, &stdout, &stderr); code != 0 {
		t.Fatalf("init code = %d; stderr = %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "write scripts/quality.sh") {
		t.Fatalf("init output = %q, want quality script in plan", stdout.String())
	}
	return root
}

func runQualityScript(t *testing.T, root string, args ...string) (string, string, int) {
	t.Helper()
	return runQualityScriptWithEnvironment(t, root, nil, args...)
}

func runQualityScriptWithEnvironment(t *testing.T, root string, environment []string, args ...string) (string, string, int) {
	t.Helper()
	command := exec.Command(filepath.Join(root, "scripts", "quality.sh"), args...)
	command.Dir = root
	if environment != nil {
		command.Env = append(os.Environ(), environment...)
	}
	var stdout, stderr strings.Builder
	command.Stdout = &stdout
	command.Stderr = &stderr
	err := command.Run()
	if err == nil {
		return stdout.String(), stderr.String(), 0
	}
	var exitError *exec.ExitError
	if !errors.As(err, &exitError) {
		t.Fatalf("run quality.sh: %v", err)
	}
	return stdout.String(), stderr.String(), exitError.ExitCode()
}

func TestInitKeyboardTUIAcceptsDefaultsAndTogglesSelections(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	input := strings.NewReader(" \n\n\x1b[A\n" + strings.Repeat("\n", 9))
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: input})
	var stdout, stderr strings.Builder

	code := app.Run(context.Background(), []string{"init"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("Run() code = %d, want 0; stderr = %q", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(root, ".agents", "skills", "go-style", "SKILL.md")); err != nil {
		t.Fatalf("keyboard multi-select did not install go-style: %v", err)
	}
	got, err := config.Load(root)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	if got.Tracker.Reviews != config.TrackerGitHub {
		t.Fatalf("Tracker.Reviews = %q, want github after arrow-key selection", got.Tracker.Reviews)
	}
}

func TestInitAbortsWithoutChangesWhenClaudeDirectoryExists(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: strings.NewReader("")})
	var stdout, stderr strings.Builder

	code := app.Run(context.Background(), []string{"init"}, &stdout, &stderr)
	if code == 0 {
		t.Fatal("Run() code = 0, want failure")
	}
	if !strings.Contains(stderr.String(), "real directory") {
		t.Fatalf("stderr = %q, want real-directory guidance", stderr.String())
	}
	for _, path := range []string{".agents", ".syl", "AGENTS.md", "CLAUDE.md"} {
		if _, err := os.Lstat(filepath.Join(root, path)); !os.IsNotExist(err) {
			t.Fatalf("%s exists after abort; want no changes", path)
		}
	}
}

func TestInitCompletesInNonGitDirectoryWithoutGitignore(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: defaultInitInput()})
	var stdout, stderr strings.Builder

	code := app.Run(context.Background(), []string{"init"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("Run() code = %d, want 0; stderr = %q", code, stderr.String())
	}
	if _, err := os.Lstat(filepath.Join(root, ".gitignore")); !os.IsNotExist(err) {
		t.Fatalf(".gitignore exists in non-git directory; want init to skip git handling")
	}
}

func TestInitDoesNotReplaceExistingQualityScript(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	qualityPath := filepath.Join(root, "scripts", "quality.sh")
	if err := os.MkdirAll(filepath.Dir(qualityPath), 0o755); err != nil {
		t.Fatal(err)
	}
	want := []byte("#!/bin/sh\necho user gate\n")
	if err := os.WriteFile(qualityPath, want, 0o644); err != nil {
		t.Fatal(err)
	}

	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: defaultInitInput()})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"init"}, &stdout, &stderr); code != 0 {
		t.Fatalf("init code = %d; stderr = %q", code, stderr.String())
	}
	got, err := os.ReadFile(qualityPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("quality script changed from %q to %q", want, got)
	}
	if strings.Contains(stdout.String(), "write scripts/quality.sh") {
		t.Fatalf("init output = %q, want no quality-script write", stdout.String())
	}
}

func TestInitRerunAddsMissingQualityScript(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	first := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: defaultInitInput()})
	var firstOut, firstErr strings.Builder
	if code := first.Run(context.Background(), []string{"init"}, &firstOut, &firstErr); code != 0 {
		t.Fatalf("initial init code = %d; stderr = %q", code, firstErr.String())
	}
	qualityPath := filepath.Join(root, "scripts", "quality.sh")
	if err := os.Remove(qualityPath); err != nil {
		t.Fatal(err)
	}

	again := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: initInputWithConfirmation("yes")})
	var stdout, stderr strings.Builder
	if code := again.Run(context.Background(), []string{"init"}, &stdout, &stderr); code != 0 {
		t.Fatalf("rerun code = %d; stderr = %q", code, stderr.String())
	}
	assertExecutableFile(t, qualityPath)
	if !strings.Contains(stdout.String(), "write scripts/quality.sh") {
		t.Fatalf("rerun output = %q, want quality script in plan", stdout.String())
	}
}

func TestInitRerunShowsChangesAndDoesNotModifyWithoutConfirmation(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	first := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: defaultInitInput()})
	var firstOut, firstErr strings.Builder
	if code := first.Run(context.Background(), []string{"init"}, &firstOut, &firstErr); code != 0 {
		t.Fatalf("initial init code = %d; stderr = %q", code, firstErr.String())
	}
	original, err := os.ReadFile(config.Path(root))
	if err != nil {
		t.Fatal(err)
	}

	runAgainInput := strings.NewReader(strings.Join([]string{
		"", "local", "github", "plan", "codex", initializer.OtherModelOption, "new-model", "low",
		"", "", "", "", "", "", "no",
	}, "\n") + "\n")
	again := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: runAgainInput})
	var stdout, stderr strings.Builder
	code := again.Run(context.Background(), []string{"init"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("rerun code = %d, want 0; stderr = %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Changes:") || !strings.Contains(stdout.String(), ".syl/config.toml") {
		t.Fatalf("stdout = %q, want changed config and confirmation prompt", stdout.String())
	}
	current, err := os.ReadFile(config.Path(root))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(current, original) {
		t.Fatalf("config changed after rejecting rerun; before %q, after %q", original, current)
	}
}

func TestInitRerunConfirmsSkillOverwriteBeforeChangingIt(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	first := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: defaultInitInput()})
	var firstOut, firstErr strings.Builder
	if code := first.Run(context.Background(), []string{"init"}, &firstOut, &firstErr); code != 0 {
		t.Fatalf("initial init code = %d; stderr = %q", code, firstErr.String())
	}

	skillPath := filepath.Join(root, ".agents", "skills", "close-issue", "SKILL.md")
	if err := os.WriteFile(skillPath, []byte("user changes"), 0o644); err != nil {
		t.Fatal(err)
	}
	again := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: initInputWithConfirmation("no")})
	var stdout, stderr strings.Builder
	code := again.Run(context.Background(), []string{"init"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("rerun code = %d, want 0; stderr = %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "overwrite skill close-issue") {
		t.Fatalf("stdout = %q, want skill overwrite in change summary", stdout.String())
	}
	if strings.Contains(stdout.String(), "Next steps") {
		t.Fatalf("stdout = %q, declined changes must not print the closing summary", stdout.String())
	}
	contents, err := os.ReadFile(skillPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(contents, []byte("user changes")) {
		t.Fatalf("skill changed after rejecting overwrite: %q", contents)
	}
}

func TestInitEnsuresRunsAreGitignoredExactlyOnce(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("dist/\n.syl/runs/\n.syl/runs/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: defaultInitInput()})
	var stdout, stderr strings.Builder

	code := app.Run(context.Background(), []string{"init"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("Run() code = %d, want 0; stderr = %q", code, stderr.String())
	}
	contents, err := os.ReadFile(filepath.Join(root, ".gitignore"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(contents), ".syl/runs/"); got != 1 {
		t.Fatalf(".gitignore contains .syl/runs/ %d times, want exactly once: %q", got, contents)
	}
	if !strings.Contains(string(contents), "dist/") {
		t.Fatalf(".gitignore lost existing entry: %q", contents)
	}
}

func assertFileExists(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if info.IsDir() {
		t.Fatalf("%s is a directory, want file", path)
	}
}

func assertExecutableFile(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if info.IsDir() || info.Mode()&0o111 == 0 {
		t.Fatalf("%s mode = %s, want executable file", path, info.Mode())
	}
}

func assertSymlink(t *testing.T, path, wantTarget string) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat %s: %v", path, err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("%s is not a symlink", path)
	}
	gotTarget, err := os.Readlink(path)
	if err != nil {
		t.Fatalf("readlink %s: %v", path, err)
	}
	if gotTarget != wantTarget {
		t.Fatalf("readlink %s = %q, want %q", path, gotTarget, wantTarget)
	}
}
