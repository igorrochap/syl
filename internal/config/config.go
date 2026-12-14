// Package config loads and validates a project's syl configuration.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/igorrochap/syl/internal/atomicfile"
)

const configRelativePath = ".syl/config.toml"

const (
	TrackerGitHub Tracker = "github"
	TrackerGitLab Tracker = "gitlab"
	TrackerLocal  Tracker = "local"
)

const (
	HarnessClaude   Harness = "claude"
	HarnessCodex    Harness = "codex"
	HarnessOpenCode Harness = "opencode"
)

const (
	EffortLow    Effort = "low"
	EffortMedium Effort = "medium"
	EffortHigh   Effort = "high"
	EffortXHigh  Effort = "xhigh"
)

// Rollover modes control when an implementer session hands its context to a
// fresh session (ADR 0008). The value is a string so later modes can roll over
// on other triggers, such as a large session context.
const (
	RolloverOff               Rollover = "off"
	RolloverIterationBoundary Rollover = "iteration-boundary"
)

// Sandbox modes control command execution in a Role's Codex sessions.
const (
	SandboxModeFullAccess     SandboxMode = "full-access"
	SandboxModeWorkspaceWrite SandboxMode = "workspace-write"
	SandboxModeReadOnly       SandboxMode = "read-only"
)

var (
	acceptedSandboxModes = []SandboxMode{SandboxModeFullAccess, SandboxModeWorkspaceWrite, SandboxModeReadOnly}
	acceptedTrackers     = []Tracker{TrackerGitHub, TrackerLocal, TrackerGitLab}
	acceptedHarnesses    = []Harness{HarnessClaude, HarnessCodex, HarnessOpenCode}
	acceptedEfforts      = []Effort{EffortLow, EffortMedium, EffortHigh, EffortXHigh}
	acceptedRollovers    = []Rollover{RolloverOff, RolloverIterationBoundary}
	modelCatalog         = map[Harness][]string{
		HarnessClaude:   {"claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5", "claude-fable-5-2"},
		HarnessCodex:    {"gpt-6-luna", "gpt-6.3-astra", "gpt-6.2-sol", "gpt-6.2-astra", "gpt-6.1-terra"},
		HarnessOpenCode: {"anthropic/claude-opus-5-5", "anthropic/claude-sonnet-5-5", "openai/gpt-6-luna", "google/gemini-3.8-flash"},
	}
)

const (
	defaultPlanMCP      = true
	defaultImplementMCP = true
	defaultReviewMCP    = false
)

// DefaultWorktreeRoot is the user-level directory where syl creates
// implementation worktrees when a project does not configure another root.
const DefaultWorktreeRoot = "~/.syl/worktrees"

var ErrNotFound = errors.New("syl config not found")

type Tracker string
type Harness string
type Effort string

// Rollover is the implementer Rollover mode of the loop.
type Rollover string

// SandboxMode is the command-execution policy for a Role's Codex sessions.
type SandboxMode string

// IsRemote reports whether the tracker stores tickets outside the local filesystem.
func (t Tracker) IsRemote() bool {
	return t == TrackerGitHub || t == TrackerGitLab
}

// Models returns the ordered model IDs known for a Harness.
func Models(harness Harness) []string {
	return append([]string(nil), modelCatalog[harness]...)
}

// IsKnownModel reports whether a model belongs to the selected Harness catalog.
func IsKnownModel(harness Harness, model string) bool {
	for _, known := range modelCatalog[harness] {
		if known == model {
			return true
		}
	}
	return false
}

// RecommendedRoles returns the recommended Role defaults used by config and init.
func RecommendedRoles() RolesConfig {
	return RolesConfig{
		Plan:      RoleConfig{Harness: HarnessClaude, Model: "claude-opus-5-5", Effort: EffortHigh, MCP: true, SandboxMode: SandboxModeFullAccess},
		Implement: RoleConfig{Harness: HarnessCodex, Model: "gpt-6-luna", Effort: EffortXHigh, MCP: true, SandboxMode: SandboxModeFullAccess},
		Review:    RoleConfig{Harness: HarnessClaude, Model: "claude-sonnet-5-5", Effort: EffortMedium, SandboxMode: SandboxModeFullAccess},
	}
}

// WriteMode controls whether Write creates a new config or replaces an
// existing one.
type WriteMode bool

const (
	NoOverwrite       WriteMode = false
	OverwriteExisting WriteMode = true
)

type Config struct {
	Tracker       TrackerConfig
	Roles         RolesConfig
	Loop          LoopConfig
	Notifications NotificationsConfig
	Publish       PublishConfig
	Worktree      WorktreeConfig
	Gate          GateConfig
}

type TrackerConfig struct {
	Issues  Tracker
	Reviews Tracker
}

type RolesConfig struct {
	Plan      RoleConfig
	Implement RoleConfig
	Review    RoleConfig
}

// NamedRole pairs a Role name with its config.
type NamedRole struct {
	Name   string
	Config *RoleConfig
}

// NamedRoles returns Roles in their canonical plan, implement, review order.
func NamedRoles(roles *RolesConfig) []NamedRole {
	return []NamedRole{
		{Name: "plan", Config: &roles.Plan},
		{Name: "implement", Config: &roles.Implement},
		{Name: "review", Config: &roles.Review},
	}
}

// ModelWarning describes one Role model outside its Harness catalog.
type ModelWarning struct {
	Field   string
	Model   string
	Harness Harness
}

// ModelWarningSink receives a config path and one model catalog warning.
type ModelWarningSink func(path string, warning ModelWarning)

func (warning ModelWarning) Error() string {
	return fmt.Sprintf(`%s %q is not a known %s model`, warning.Field, warning.Model, warning.Harness)
}

// UnknownModelWarnings returns one warning for each Role with an uncatalogued model.
func UnknownModelWarnings(roles RolesConfig) []ModelWarning {
	warnings := make([]ModelWarning, 0, 3)
	for _, role := range NamedRoles(&roles) {
		if IsKnownModel(role.Config.Harness, role.Config.Model) {
			continue
		}
		warnings = append(warnings, ModelWarning{
			Field: "roles." + role.Name + ".model", Model: role.Config.Model, Harness: role.Config.Harness,
		})
	}
	return warnings
}

// ReportModelWarnings sends each model catalog warning to the supplied sink.
func ReportModelWarnings(sink ModelWarningSink, path string, warnings []ModelWarning) {
	if sink == nil {
		return
	}
	for _, warning := range warnings {
		sink(path, warning)
	}
}

type RoleConfig struct {
	Harness     Harness
	Model       string
	Effort      Effort
	MCP         bool
	SandboxMode SandboxMode
}

type LoopConfig struct {
	MaxIterations   int
	MaxGateAttempts int
	NitBudget       int
	Rollover        Rollover
}

// RolloverMode returns the configured Rollover mode, or "off" when the
// configuration leaves it unset.
func (loop LoopConfig) RolloverMode() Rollover {
	if loop.Rollover == "" {
		return RolloverOff
	}
	return loop.Rollover
}

type NotificationsConfig struct {
	Enabled bool
}

// PublishConfig controls the language used for generated publication text.
type PublishConfig struct {
	Language string
}

// GateConfig holds additional paths flagged for review.
type GateConfig struct {
	ProtectedPaths []string
}

// EffectiveProtectedPaths returns the mandatory paths and configured additions.
func (gate GateConfig) EffectiveProtectedPaths() []string {
	defaults := []string{"scripts/quality.sh", ".agents/skills/", ".syl/verify.md"}
	return append(defaults, gate.ProtectedPaths...)
}

type WorktreeConfig struct {
	Root  string
	Setup string
	Copy  []string
}

// FieldError describes one configuration validation failure. Message is the
// same text returned by Load for the corresponding invalid value.
type FieldError struct {
	Field   string
	Message string
}

// Error implements error for callers that need to return one field failure.
func (e FieldError) Error() string {
	return e.Message
}

type rawConfig struct {
	Tracker       rawTracker       `toml:"tracker"`
	Roles         rawRoles         `toml:"roles"`
	Loop          rawLoop          `toml:"loop"`
	Notifications rawNotifications `toml:"notifications"`
	Publish       rawPublish       `toml:"publish"`
	Worktree      rawWorktree      `toml:"worktree"`
	Gate          rawGate          `toml:"gate"`
}

type rawTracker struct {
	Issues  string `toml:"issues"`
	Reviews string `toml:"reviews"`
}

type rawRoles struct {
	Plan      rawRole `toml:"plan"`
	Implement rawRole `toml:"implement"`
	Review    rawRole `toml:"review"`
}

type rawRole struct {
	Harness     string  `toml:"harness"`
	Model       string  `toml:"model"`
	Effort      string  `toml:"effort"`
	MCP         any     `toml:"mcp"`
	SandboxMode *string `toml:"sandbox"`
}

type rawLoop struct {
	MaxIterations   int    `toml:"max_iterations"`
	MaxGateAttempts int    `toml:"max_gate_attempts"`
	NitBudget       int    `toml:"nit_budget"`
	Rollover        string `toml:"rollover"`
}

type rawNotifications struct {
	Enabled bool `toml:"enabled"`
}

type rawPublish struct {
	Language string `toml:"language"`
}

type rawGate struct {
	ProtectedPaths any `toml:"protected_paths"`
}

type rawWorktree struct {
	Root  string   `toml:"root"`
	Setup string   `toml:"setup"`
	Copy  []string `toml:"copy"`
}

func Path(projectRoot string) string {
	return filepath.Join(projectRoot, configRelativePath)
}

// Trackers returns the tracker values accepted by Load.
func Trackers() []Tracker {
	return append([]Tracker(nil), acceptedTrackers...)
}

// Harnesses returns the harness values accepted by Load.
func Harnesses() []Harness {
	return append([]Harness(nil), acceptedHarnesses...)
}

// Efforts returns the effort values accepted by Load.
func Efforts() []Effort {
	return append([]Effort(nil), acceptedEfforts...)
}

// Rollovers returns the loop.rollover values accepted by Load.
func Rollovers() []Rollover {
	return append([]Rollover(nil), acceptedRollovers...)
}

// SandboxModes returns the sandbox values accepted by Load.
func SandboxModes() []SandboxMode {
	return append([]SandboxMode(nil), acceptedSandboxModes...)
}

// ParseRollover validates a loop.rollover value using the rules accepted by Load.
func ParseRollover(value string) (Rollover, error) {
	return parseEnum("loop.rollover", value, acceptedRollovers, "off or iteration-boundary")
}

// ParseSandboxMode validates a sandbox value using the rules accepted by Load.
func ParseSandboxMode(field, value string) (SandboxMode, error) {
	return parseEnum(field, value, acceptedSandboxModes, "full-access, workspace-write, or read-only")
}

func Load(projectRoot string) (Config, error) {
	cfg, _, err := LoadWithWarnings(projectRoot)
	return cfg, err
}

// LoadWithWarnings reads and validates a project's configuration and returns model catalog warnings.
func LoadWithWarnings(projectRoot string) (Config, []ModelWarning, error) {
	path := Path(projectRoot)
	contents, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Config{}, nil, fmt.Errorf("%w: %s; run syl init", ErrNotFound, path)
		}
		return Config{}, nil, fmt.Errorf("read config %s: %w", path, err)
	}

	var raw rawConfig
	metadata, err := toml.Decode(string(contents), &raw)
	if err != nil {
		return Config{}, nil, fmt.Errorf("malformed TOML in %s: %w", path, err)
	}
	if keys := metadata.Undecoded(); len(keys) > 0 {
		unknown := make([]string, 0, len(keys))
		for _, key := range keys {
			unknown = append(unknown, key.String())
		}
		sort.Strings(unknown)
		return Config{}, nil, FieldError{Field: unknown[0], Message: fmt.Sprintf("unknown config key %q", unknown[0])}
	}

	cfg, err := validate(raw, metadata)
	if err != nil {
		return Config{}, nil, err
	}
	return cfg, UnknownModelWarnings(cfg.Roles), nil
}

func Init(projectRoot string) (string, error) {
	return Write(projectRoot, defaultConfigValue(), NoOverwrite)
}

// Write writes the project configuration using the exact schema consumed by
// Load. NoOverwrite leaves an existing config untouched.
func Write(projectRoot string, cfg Config, mode WriteMode) (string, error) {
	path := Path(projectRoot)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", fmt.Errorf("create .syl directory: %w", err)
	}
	if mode == OverwriteExisting {
		if err := writeExisting(path, Render(cfg)); err != nil {
			return "", err
		}
		return path, nil
	}

	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	file, err := os.OpenFile(path, flags, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("config already exists at %s", path)
		}
		return "", fmt.Errorf("create config %s: %w", path, err)
	}
	defer file.Close()
	if _, err := file.WriteString(Render(cfg)); err != nil {
		return "", fmt.Errorf("write config %s: %w", path, err)
	}
	return path, nil
}

func writeExisting(path, contents string) error {
	fileMode := os.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		fileMode = info.Mode().Perm()
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat config %s: %w", path, err)
	}

	if err := atomicfile.Write(path, []byte(contents), fileMode); err != nil {
		return fmt.Errorf("replace config %s: %w", path, err)
	}
	return nil
}

// Render formats a validated configuration as a committable TOML file.
func Render(cfg Config) string {
	publishLanguage := "# language = \"pt_br\""
	if cfg.Publish.Language != "" {
		publishLanguage = fmt.Sprintf("language = %q", cfg.Publish.Language)
	}
	return fmt.Sprintf(`# Generated by syl init.
[tracker]
issues = %q
reviews = %q

[roles.plan]
harness = %q
model = %q
effort = %q
# Sandbox mode: full-access, workspace-write, or read-only (default: full-access).
# Claude ignores this field. syl applies this value over ~/.codex/config.toml.
sandbox = %q
# mcp = true inherits user/project MCP configuration; false strips it for Claude.
# Codex ignores this field. Omitted defaults are true for plan and implement, and false for review.
mcp = %t

[roles.implement]
harness = %q
model = %q
effort = %q
# Sandbox mode: full-access, workspace-write, or read-only (default: full-access).
# Claude ignores this field. syl applies this value over ~/.codex/config.toml.
sandbox = %q
# mcp = true inherits user/project MCP configuration; false strips it for Claude.
# Codex ignores this field. Omitted defaults are true for plan and implement, and false for review.
mcp = %t

[roles.review]
harness = %q
model = %q
effort = %q
# Sandbox mode: full-access, workspace-write, or read-only (default: full-access).
# Claude ignores this field. syl applies this value over ~/.codex/config.toml.
sandbox = %q
# mcp = true inherits user/project MCP configuration; false strips it for Claude.
# Codex ignores this field. Omitted defaults are true for plan and implement, and false for review.
# Hooks that require MCP may cause one blocked-then-retried tool call in lean sessions.
mcp = %t

[loop]
max_iterations = %d
max_gate_attempts = %d
nit_budget = %d
# Implementer Rollover: off or iteration-boundary (default: off).
rollover = %q

[gate]
# Additional project-relative paths or directory prefixes to protect.
protected_paths = %s

[notifications]
enabled = %t

[publish]
# Language for generated commit messages and pull request text.
# Omit this setting to use commitgen's configured default.
%s

[worktree]
root = %q
# A shell command used to provision dependencies in a fresh worktree.
# Example: setup = "npm ci"
setup = %q
# Additional origin paths to copy into a fresh worktree.
# Example: copy = [".env", ".env.local"]
copy = %s
`, cfg.Tracker.Issues, cfg.Tracker.Reviews,
		cfg.Roles.Plan.Harness, cfg.Roles.Plan.Model, cfg.Roles.Plan.Effort,
		string(renderSandboxMode(cfg.Roles.Plan.SandboxMode)),
		cfg.Roles.Plan.MCP,
		cfg.Roles.Implement.Harness, cfg.Roles.Implement.Model, cfg.Roles.Implement.Effort,
		string(renderSandboxMode(cfg.Roles.Implement.SandboxMode)),
		cfg.Roles.Implement.MCP,
		cfg.Roles.Review.Harness, cfg.Roles.Review.Model, cfg.Roles.Review.Effort,
		string(renderSandboxMode(cfg.Roles.Review.SandboxMode)),
		cfg.Roles.Review.MCP,
		cfg.Loop.MaxIterations, cfg.Loop.MaxGateAttempts, cfg.Loop.NitBudget, cfg.Loop.RolloverMode(), renderStringList(cfg.Gate.ProtectedPaths), cfg.Notifications.Enabled,
		publishLanguage,
		worktreeRoot(cfg.Worktree.Root), cfg.Worktree.Setup, renderStringList(cfg.Worktree.Copy))
}

func renderSandboxMode(mode SandboxMode) SandboxMode {
	if mode == "" {
		return SandboxModeFullAccess
	}
	return mode
}

func renderStringList(values []string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = strconv.Quote(value)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

func worktreeRoot(root string) string {
	if strings.TrimSpace(root) == "" {
		return DefaultWorktreeRoot
	}
	return root
}

func defaultConfigValue() Config {
	return Config{
		Tracker:       TrackerConfig{Issues: TrackerGitHub, Reviews: TrackerLocal},
		Roles:         RecommendedRoles(),
		Loop:          LoopConfig{MaxIterations: 3, MaxGateAttempts: 3, NitBudget: 5},
		Notifications: NotificationsConfig{Enabled: true},
		Worktree:      WorktreeConfig{Root: DefaultWorktreeRoot},
	}
}

func validate(raw rawConfig, metadata toml.MetaData) (Config, error) {
	trackerConfig, err := parseTrackerConfig(raw.Tracker)
	if err != nil {
		return Config{}, err
	}
	rolesConfig, err := parseRolesConfig(raw.Roles)
	if err != nil {
		return Config{}, err
	}
	loopConfig, err := parseLoopConfig(raw.Loop, metadata)
	if err != nil {
		return Config{}, err
	}

	notificationsEnabled := true
	if metadata.IsDefined("notifications", "enabled") {
		notificationsEnabled = raw.Notifications.Enabled
	}

	publishLanguage := ""
	if metadata.IsDefined("publish", "language") {
		publishLanguage = strings.TrimSpace(raw.Publish.Language)
		if publishLanguage == "" {
			return Config{}, FieldError{Field: "publish.language", Message: "publish.language: must not be empty"}
		}
	}

	worktreeRoot := DefaultWorktreeRoot
	if metadata.IsDefined("worktree", "root") {
		worktreeRoot = strings.TrimSpace(raw.Worktree.Root)
		if worktreeRoot == "" {
			return Config{}, FieldError{Field: "worktree.root", Message: "worktree.root: is required"}
		}
	}

	protectedPaths, err := parseProtectedPaths(raw.Gate.ProtectedPaths)
	if err != nil {
		return Config{}, err
	}

	return Config{
		Gate:          GateConfig{ProtectedPaths: protectedPaths},
		Tracker:       trackerConfig,
		Roles:         rolesConfig,
		Loop:          loopConfig,
		Notifications: NotificationsConfig{Enabled: notificationsEnabled},
		Publish:       PublishConfig{Language: publishLanguage},
		Worktree:      WorktreeConfig{Root: worktreeRoot, Setup: raw.Worktree.Setup, Copy: raw.Worktree.Copy},
	}, nil
}

func invalidProtectedPaths() FieldError {
	return FieldError{Field: "gate.protected_paths", Message: "gate.protected_paths: must be a list of non-empty project-relative paths or directory prefixes"}
}

func validProtectedPath(path string) bool {
	if path == "" || strings.TrimSpace(path) != path {
		return false
	}
	if filepath.IsAbs(path) || strings.Contains(path, "\\") {
		return false
	}
	clean := strings.TrimSuffix(path, "/")
	if clean == "" || clean == "." || clean == ".." {
		return false
	}
	return filepath.Clean(clean) == clean && !strings.HasPrefix(clean, "../")
}

func validateProtectedPaths(paths []string) []FieldError {
	for _, path := range paths {
		if !validProtectedPath(path) {
			return []FieldError{invalidProtectedPaths()}
		}
	}
	return nil
}

func parseProtectedPaths(value any) ([]string, error) {
	if value == nil {
		return nil, nil
	}
	items, ok := value.([]any)
	if !ok {
		return nil, invalidProtectedPaths()
	}
	paths := make([]string, 0, len(items))
	for _, item := range items {
		path, ok := item.(string)
		if !ok {
			return nil, invalidProtectedPaths()
		}
		paths = append(paths, path)
	}
	if failures := validateProtectedPaths(paths); len(failures) > 0 {
		return nil, failures[0]
	}
	return paths, nil
}

func parseLoopConfig(raw rawLoop, metadata toml.MetaData) (LoopConfig, error) {
	loop := LoopConfig{MaxIterations: 3, MaxGateAttempts: 3, NitBudget: 5}
	if metadata.IsDefined("loop", "max_iterations") {
		loop.MaxIterations = raw.MaxIterations
	}
	if metadata.IsDefined("loop", "max_gate_attempts") {
		loop.MaxGateAttempts = raw.MaxGateAttempts
	}
	if metadata.IsDefined("loop", "nit_budget") {
		loop.NitBudget = raw.NitBudget
	}
	if metadata.IsDefined("loop", "rollover") {
		rollover, err := ParseRollover(raw.Rollover)
		if err != nil {
			return LoopConfig{}, err
		}
		loop.Rollover = rollover
	}
	if failures := validateNitBudget(loop.NitBudget); len(failures) > 0 {
		return LoopConfig{}, failures[0]
	}
	if loop.MaxIterations < 1 {
		return LoopConfig{}, FieldError{
			Field:   "loop.max_iterations",
			Message: fmt.Sprintf("loop.max_iterations must be positive; got %d", loop.MaxIterations),
		}
	}
	if loop.MaxGateAttempts < 1 {
		return LoopConfig{}, FieldError{
			Field:   "loop.max_gate_attempts",
			Message: fmt.Sprintf("loop.max_gate_attempts must be positive; got %d", loop.MaxGateAttempts),
		}
	}
	return loop, nil
}

// ValidationErrors validates a complete configuration and returns every
// field failure in the order Load checks the schema.
func ValidationErrors(cfg Config) []FieldError {
	errors := make([]FieldError, 0)
	issues, issuesErr := parseTracker("tracker.issues", string(cfg.Tracker.Issues))
	if issuesErr != nil {
		errors = append(errors, fieldError("tracker.issues", issuesErr))
	}
	reviews, reviewsErr := parseTracker("tracker.reviews", string(cfg.Tracker.Reviews))
	if reviewsErr != nil {
		errors = append(errors, fieldError("tracker.reviews", reviewsErr))
	}
	if issuesErr == nil && reviewsErr == nil && reviews.IsRemote() && reviews != issues {
		errors = append(errors, FieldError{
			Field:   "tracker.reviews",
			Message: fmt.Sprintf("tracker.reviews = %q and tracker.issues = %q are incompatible; a remote review log needs a matching remote issue tracker", reviews, issues),
		})
	}

	errors = append(errors, validateRoleConfig("roles.plan", cfg.Roles.Plan)...)
	errors = append(errors, validateRoleConfig("roles.implement", cfg.Roles.Implement)...)
	errors = append(errors, validateRoleConfig("roles.review", cfg.Roles.Review)...)
	errors = append(errors, validateLoopConfig(cfg.Loop)...)
	errors = append(errors, validateProtectedPaths(cfg.Gate.ProtectedPaths)...)
	errors = append(errors, validatePublishConfig(cfg.Publish)...)
	if strings.TrimSpace(cfg.Worktree.Root) == "" {
		errors = append(errors, FieldError{Field: "worktree.root", Message: "worktree.root: is required"})
	}
	return errors
}

func validateLoopConfig(loop LoopConfig) []FieldError {
	errors := make([]FieldError, 0)
	if loop.MaxIterations < 1 {
		errors = append(errors, FieldError{
			Field:   "loop.max_iterations",
			Message: fmt.Sprintf("loop.max_iterations must be positive; got %d", loop.MaxIterations),
		})
	}
	if loop.MaxGateAttempts < 1 {
		errors = append(errors, FieldError{
			Field:   "loop.max_gate_attempts",
			Message: fmt.Sprintf("loop.max_gate_attempts must be positive; got %d", loop.MaxGateAttempts),
		})
	}
	errors = append(errors, validateNitBudget(loop.NitBudget)...)
	if _, rolloverErr := ParseRollover(string(loop.RolloverMode())); rolloverErr != nil {
		errors = append(errors, fieldError("loop.rollover", rolloverErr))
	}
	return errors
}

func validatePublishConfig(publish PublishConfig) []FieldError {
	if publish.Language == "" || strings.TrimSpace(publish.Language) != "" {
		return nil
	}
	return []FieldError{{Field: "publish.language", Message: "publish.language: must not be empty"}}
}

func fieldError(field string, err error) FieldError {
	return FieldError{Field: field, Message: err.Error()}
}

func validateRoleConfig(prefix string, role RoleConfig) []FieldError {
	errors := make([]FieldError, 0, 3)
	harness, harnessErr := parseEnum(prefix+".harness", string(role.Harness), acceptedHarnesses, "claude, codex, or opencode")
	if harnessErr != nil {
		errors = append(errors, fieldError(prefix+".harness", harnessErr))
	}
	if strings.TrimSpace(role.Model) == "" {
		errors = append(errors, FieldError{Field: prefix + ".model", Message: prefix + ".model: is required"})
	} else if harnessErr == nil && harness == HarnessClaude && !strings.HasPrefix(role.Model, "claude-") {
		errors = append(errors, FieldError{
			Field:   prefix + ".model",
			Message: fmt.Sprintf(`%s.model: invalid value %q; want a model starting with "claude-"`, prefix, role.Model),
		})
	}
	if _, effortErr := parseEnum(prefix+".effort", string(role.Effort), acceptedEfforts, "low, medium, high, or xhigh"); effortErr != nil {
		errors = append(errors, fieldError(prefix+".effort", effortErr))
	}
	if role.SandboxMode != "" {
		if _, err := parseEnum(prefix+".sandbox", string(role.SandboxMode), acceptedSandboxModes, "full-access, workspace-write, or read-only"); err != nil {
			errors = append(errors, fieldError(prefix+".sandbox", err))
		}
	}
	return errors
}

func parseTrackerConfig(raw rawTracker) (TrackerConfig, error) {
	issues, err := parseTracker("tracker.issues", raw.Issues)
	if err != nil {
		return TrackerConfig{}, err
	}
	reviews, err := parseTracker("tracker.reviews", raw.Reviews)
	if err != nil {
		return TrackerConfig{}, err
	}
	if reviews.IsRemote() && reviews != issues {
		return TrackerConfig{}, FieldError{
			Field:   "tracker.reviews",
			Message: fmt.Sprintf("tracker.reviews = %q and tracker.issues = %q are incompatible; a remote review log needs a matching remote issue tracker", reviews, issues),
		}
	}
	return TrackerConfig{Issues: issues, Reviews: reviews}, nil
}

func parseRolesConfig(raw rawRoles) (RolesConfig, error) {
	plan, err := parseRole("roles.plan", raw.Plan, defaultPlanMCP)
	if err != nil {
		return RolesConfig{}, err
	}
	implement, err := parseRole("roles.implement", raw.Implement, defaultImplementMCP)
	if err != nil {
		return RolesConfig{}, err
	}
	review, err := parseRole("roles.review", raw.Review, defaultReviewMCP)
	if err != nil {
		return RolesConfig{}, err
	}
	return RolesConfig{Plan: plan, Implement: implement, Review: review}, nil
}

func parseTracker(key, value string) (Tracker, error) {
	return parseEnum(key, value, acceptedTrackers, "github, local, or gitlab")
}

func parseRole(prefix string, raw rawRole, defaultMCP bool) (RoleConfig, error) {
	harness, err := parseEnum(prefix+".harness", raw.Harness,
		acceptedHarnesses, "claude, codex, or opencode")
	if err != nil {
		return RoleConfig{}, err
	}
	if strings.TrimSpace(raw.Model) == "" {
		return RoleConfig{}, FieldError{Field: prefix + ".model", Message: prefix + ".model: is required"}
	}
	if harness == HarnessClaude && !strings.HasPrefix(raw.Model, "claude-") {
		return RoleConfig{}, FieldError{
			Field:   prefix + ".model",
			Message: fmt.Sprintf(`%s.model: invalid value %q; want a model starting with "claude-"`, prefix, raw.Model),
		}
	}

	effort, err := parseEnum(prefix+".effort", raw.Effort,
		acceptedEfforts, "low, medium, high, or xhigh")
	if err != nil {
		return RoleConfig{}, err
	}

	mcp, err := parseOptionalBool(prefix+".mcp", raw.MCP, defaultMCP)
	if err != nil {
		return RoleConfig{}, err
	}

	sandboxMode := SandboxModeFullAccess
	if raw.SandboxMode != nil {
		sandboxMode, err = ParseSandboxMode(prefix+".sandbox", *raw.SandboxMode)
		if err != nil {
			return RoleConfig{}, err
		}
	}

	return RoleConfig{Harness: harness, Model: raw.Model, Effort: effort, MCP: mcp, SandboxMode: sandboxMode}, nil
}

func parseOptionalBool(key string, value any, defaultValue bool) (bool, error) {
	if value == nil {
		return defaultValue, nil
	}
	enabled, ok := value.(bool)
	if !ok {
		return false, FieldError{Field: key, Message: fmt.Sprintf("%s: invalid value %q; want true or false", key, fmt.Sprint(value))}
	}
	return enabled, nil
}

func parseEnum[T ~string](key, value string, valid []T, want string) (T, error) {
	var zero T
	if strings.TrimSpace(value) == "" {
		return zero, FieldError{Field: key, Message: key + ": is required"}
	}
	for _, candidate := range valid {
		if T(value) == candidate {
			return candidate, nil
		}
	}
	return zero, FieldError{Field: key, Message: fmt.Sprintf("%s: invalid value %q; want %s", key, value, want)}
}

func validateNitBudget(budget int) []FieldError {
	if budget >= 0 {
		return nil
	}
	return []FieldError{{Field: "loop.nit_budget", Message: fmt.Sprintf("loop.nit_budget must be non-negative; got %d", budget)}}
}
