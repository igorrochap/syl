// Package usage records and reads per-role token usage for syl runs.
package usage

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	claudetranscript "github.com/igorrochap/syl/internal/harness/claude/transcript"
)

const (
	// SchemaVersion identifies the usage.json schema written by syl.
	SchemaVersion = 1
	// Disclaimer explains why weighted_estimate must not be treated as a bill.
	Disclaimer = "weighted_estimate is an estimate of plan-quota pressure, not a billing statement."
)

var (
	errTranscriptParse      = claudetranscript.ErrParse
	errCodexRolloutParse    = errors.New("Codex rollout parse failure")
	errCodexRolloutMissing  = errors.New("Codex rollout is missing")
	errCodexRolloutMultiple = errors.New("Codex rollout has multiple matching files")
)

// Metrics contains the raw usage fields recorded in usage.json. Claude uses
// the cache and weighted-estimate fields; Codex uses the cached-input,
// cache-write, reasoning-output, and total-token fields.
type Metrics struct {
	InputTokens           int64   `json:"input_tokens"`
	OutputTokens          int64   `json:"output_tokens"`
	CacheWriteTokens      int64   `json:"cache_write_tokens"`
	CacheReadTokens       int64   `json:"cache_read_tokens"`
	WeightedEstimate      float64 `json:"weighted_estimate"`
	CachedInputTokens     int64   `json:"cached_input_tokens"`
	CacheWriteInputTokens int64   `json:"cache_write_input_tokens"`
	ReasoningOutputTokens int64   `json:"reasoning_output_tokens"`
	TotalTokens           int64   `json:"total_tokens"`
}

// Entry is one role invocation in an iteration. Turn distinguishes invocations
// of the same role. Implementer Gate attempt n starts at 3*(n-1), with the
// next two keys reserved for continuations. The rollover handoff uses
// 3*max_gate_attempts.
type Entry struct {
	Iteration int      `json:"iteration"`
	Turn      int      `json:"turn,omitempty"`
	Role      string   `json:"role"`
	Harness   string   `json:"harness"`
	Model     string   `json:"model"`
	Tracked   bool     `json:"tracked"`
	Metrics   *Metrics `json:"metrics"`
	Reason    string   `json:"reason,omitempty"`
}

// Artifact is the on-disk usage.json document.
type Artifact struct {
	SchemaVersion int     `json:"schema_version"`
	Entries       []Entry `json:"entries"`
	Disclaimer    string  `json:"disclaimer"`
}

// NewArtifact returns an empty artifact with the current schema metadata.
func NewArtifact() Artifact {
	return Artifact{
		SchemaVersion: SchemaVersion,
		Entries:       []Entry{},
		Disclaimer:    Disclaimer,
	}
}

// Upsert replaces the entry for the same iteration, role, and turn.
func (a *Artifact) Upsert(entry Entry) {
	for index := range a.Entries {
		if a.Entries[index].Iteration == entry.Iteration && a.Entries[index].Role == entry.Role && a.Entries[index].Turn == entry.Turn {
			a.Entries[index] = entry
			sortEntries(a.Entries)
			return
		}
	}
	a.Entries = append(a.Entries, entry)
	sortEntries(a.Entries)
}

func sortEntries(entries []Entry) {
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Iteration != entries[j].Iteration {
			return entries[i].Iteration < entries[j].Iteration
		}
		if entries[i].Role != entries[j].Role {
			return entries[i].Role < entries[j].Role
		}
		return entries[i].Turn < entries[j].Turn
	})
}

// WriteArtifact serializes an artifact to path.
func WriteArtifact(path string, artifact Artifact) error {
	contents, err := MarshalArtifact(artifact)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, contents, 0o644); err != nil {
		return fmt.Errorf("write usage artifact %s: %w", path, err)
	}
	return nil
}

// MarshalArtifact returns the stable bytes stored in usage.json.
func MarshalArtifact(artifact Artifact) ([]byte, error) {
	if artifact.SchemaVersion == 0 {
		artifact.SchemaVersion = SchemaVersion
	}
	if artifact.Disclaimer == "" {
		artifact.Disclaimer = Disclaimer
	}
	if artifact.Entries == nil {
		artifact.Entries = []Entry{}
	}
	sortEntries(artifact.Entries)
	contents, err := json.MarshalIndent(artifact, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode usage artifact: %w", err)
	}
	contents = append(contents, '\n')
	return contents, nil
}

// ReadArtifact parses and validates an artifact from path.
func ReadArtifact(path string) (Artifact, error) {
	contents, err := os.ReadFile(path)
	if err != nil {
		return Artifact{}, err
	}
	return ParseArtifact(path, contents)
}

// ParseArtifact decodes and validates a usage artifact from contents.
func ParseArtifact(path string, contents []byte) (Artifact, error) {
	var artifact Artifact
	if err := json.Unmarshal(contents, &artifact); err != nil {
		return Artifact{}, fmt.Errorf("decode usage artifact %s: %w", path, err)
	}
	if artifact.SchemaVersion == 0 {
		return Artifact{}, fmt.Errorf("decode usage artifact %s: missing schema_version", path)
	}
	if artifact.Disclaimer == "" {
		return Artifact{}, fmt.Errorf("decode usage artifact %s: missing disclaimer", path)
	}
	sortEntries(artifact.Entries)
	return artifact, nil
}

// Invocation describes the live window in which a role was run. The window
// is recorded at run time so resumed sessions can be split correctly.
type Invocation struct {
	Iteration  int
	Turn       int
	Role       string
	Harness    string
	Model      string
	SessionIDs []string
	StartedAt  time.Time
	EndedAt    time.Time
}

// CollectInvocation makes a non-failing usage result for one role invocation.
// Claude transcript and Codex rollout failures become untracked entries; they
// are never returned as errors to the implement loop.
func CollectInvocation(invocation Invocation, projectRoot, homeDir, claudeConfigDir string) Entry {
	entry := newInvocationEntry(invocation)
	switch invocation.Harness {
	case "claude":
		metrics, err := CollectClaude(projectRoot, homeDir, invocation.SessionIDs, invocation.StartedAt, invocation.EndedAt, claudeConfigDir)
		if err != nil {
			entry.Reason = shortReason(err)
			return entry
		}
		entry.Tracked = true
		entry.Metrics = &metrics
		return entry
	case "codex":
		metrics, err := CollectCodex(homeDir, invocation.SessionIDs, invocation.StartedAt, invocation.EndedAt)
		if err != nil {
			entry.Reason = shortReason(err)
			return entry
		}
		entry.Tracked = true
		entry.Metrics = &metrics
		return entry
	default:
		entry.Reason = fmt.Sprintf("usage tracking is not implemented for the %s harness", invocation.Harness)
		return entry
	}
}

// CollectTranscriptInvocation records a Claude invocation from the complete
// session transcript. PTY runs use this path because syl chooses the session ID
// before starting Claude and the transcript is the transport's source of truth.
func CollectTranscriptInvocation(invocation Invocation, projectRoot, homeDir, claudeConfigDir string) Entry {
	entry := newInvocationEntry(invocation)
	if invocation.Harness != "claude" {
		entry.Reason = fmt.Sprintf(
			"transcript usage tracking is not implemented for the %s harness",
			invocation.Harness,
		)
		return entry
	}
	metrics, err := CollectClaudeAll(projectRoot, homeDir, invocation.SessionIDs, claudeConfigDir)
	if err != nil {
		entry.Reason = shortReason(err)
		return entry
	}
	entry.Tracked = true
	entry.Metrics = &metrics
	return entry
}

func newInvocationEntry(invocation Invocation) Entry {
	return Entry{
		Iteration: invocation.Iteration,
		Turn:      invocation.Turn,
		Role:      invocation.Role,
		Harness:   invocation.Harness,
		Model:     invocation.Model,
		Tracked:   false,
	}
}

func shortReason(err error) string {
	if errors.Is(err, errCodexRolloutMissing) {
		return "Codex rollout is missing"
	}
	if errors.Is(err, errCodexRolloutParse) {
		return "Codex rollout could not be parsed"
	}
	if errors.Is(err, errCodexRolloutMultiple) {
		return "Codex rollout has multiple matching files"
	}
	if errors.Is(err, os.ErrNotExist) {
		return "Claude transcript is missing"
	}
	if errors.Is(err, errTranscriptParse) {
		return "Claude transcript could not be parsed"
	}
	return strings.TrimSpace(err.Error())
}

// CollectCodex reads the usage that the invocation's Codex session reports
// inside the window [start, end]. The rollout's total_token_usage is
// cumulative across resumed turns, so the result is the last total inside the
// window minus the last total before it. A zero start or end reads the whole
// session.
func CollectCodex(homeDir string, sessionIDs []string, start, end time.Time) (Metrics, error) {
	sessionID := ""
	for _, rawSessionID := range sessionIDs {
		if sessionID = strings.TrimSpace(rawSessionID); sessionID != "" {
			break
		}
	}
	if sessionID == "" {
		return Metrics{}, errors.New("Codex invocation did not produce a session id")
	}
	if strings.TrimSpace(homeDir) == "" {
		var err error
		homeDir, err = os.UserHomeDir()
		if err != nil {
			return Metrics{}, fmt.Errorf("determine Codex home directory: %w", err)
		}
	}

	rolloutPath, err := findCodexRollout(homeDir, sessionID)
	if err != nil {
		return Metrics{}, err
	}
	return collectCodexRollout(rolloutPath, newCodexWindow(start, end))
}

func findCodexRollout(homeDir, sessionID string) (string, error) {
	pattern := filepath.Join(homeDir, ".codex", "sessions", "*", "*", "*", "rollout-*-"+sessionID+".jsonl")
	paths, err := filepath.Glob(pattern)
	if err != nil {
		return "", fmt.Errorf("find Codex rollout for %s: %w", sessionID, err)
	}
	if len(paths) == 0 {
		return "", fmt.Errorf("find Codex rollout for %s: %w", sessionID, errCodexRolloutMissing)
	}
	sort.Strings(paths)
	if len(paths) > 1 {
		return "", fmt.Errorf("find Codex rollout for %s: %w", sessionID, errCodexRolloutMultiple)
	}
	return paths[0], nil
}

type codexRolloutLine struct {
	Timestamp string `json:"timestamp"`
	Payload   struct {
		Type string `json:"type"`
		Info struct {
			TotalTokenUsage *codexTokenUsage `json:"total_token_usage"`
		} `json:"info"`
	} `json:"payload"`
}

type codexTokenUsage struct {
	InputTokens           *int64 `json:"input_tokens"`
	CachedInputTokens     *int64 `json:"cached_input_tokens"`
	CacheWriteInputTokens *int64 `json:"cache_write_input_tokens"`
	OutputTokens          *int64 `json:"output_tokens"`
	ReasoningOutputTokens *int64 `json:"reasoning_output_tokens"`
	TotalTokens           *int64 `json:"total_tokens"`
}

// codexWindow selects token_count events by timestamp. An unbounded window
// selects every event, so a rollout without timestamps still reads whole.
type codexWindow struct {
	start, end time.Time
	bounded    bool
}

func newCodexWindow(start, end time.Time) codexWindow {
	return codexWindow{start: start, end: end, bounded: !start.IsZero() && !end.IsZero()}
}

// codexWindowTotals tracks the last cumulative total before the window and the
// last one inside it.
type codexWindowTotals struct {
	before, inside Metrics
	insideFound    bool
}

func (totals *codexWindowTotals) observe(window codexWindow, at time.Time, total Metrics) {
	if window.bounded && at.Before(window.start) {
		totals.before = total
		return
	}
	if window.bounded && at.After(window.end) {
		return
	}
	totals.inside = total
	totals.insideFound = true
}

func (totals codexWindowTotals) usage() Metrics {
	if !totals.insideFound {
		return Metrics{}
	}
	if totals.inside.TotalTokens < totals.before.TotalTokens {
		// The cumulative total went down, so the session counter was reset
		// inside the window and the inside total counts from zero.
		return totals.inside
	}
	return subtractCodexMetrics(totals.inside, totals.before)
}

func subtractCodexMetrics(total, earlier Metrics) Metrics {
	return Metrics{
		InputTokens:           total.InputTokens - earlier.InputTokens,
		CachedInputTokens:     total.CachedInputTokens - earlier.CachedInputTokens,
		CacheWriteInputTokens: total.CacheWriteInputTokens - earlier.CacheWriteInputTokens,
		OutputTokens:          total.OutputTokens - earlier.OutputTokens,
		ReasoningOutputTokens: total.ReasoningOutputTokens - earlier.ReasoningOutputTokens,
		TotalTokens:           total.TotalTokens - earlier.TotalTokens,
	}
}

// observeLine records one rollout line and reports whether it was a
// token_count event.
func (totals *codexWindowTotals) observeLine(window codexWindow, line string) (bool, error) {
	var record codexRolloutLine
	if err := json.Unmarshal([]byte(line), &record); err != nil {
		return false, err
	}
	if record.Payload.Type != "token_count" {
		return false, nil
	}
	total, err := parseCodexTokenUsage(record.Payload.Info.TotalTokenUsage)
	if err != nil {
		return false, err
	}
	var at time.Time
	if window.bounded {
		if at, err = parseCodexTimestamp(record.Timestamp); err != nil {
			return false, err
		}
	}
	totals.observe(window, at, total)
	return true, nil
}

func parseCodexTimestamp(raw string) (time.Time, error) {
	if strings.TrimSpace(raw) == "" {
		return time.Time{}, errors.New("token_count event has no timestamp")
	}
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse token_count timestamp: %w", err)
	}
	return at, nil
}

func collectCodexRollout(path string, window codexWindow) (Metrics, error) {
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Metrics{}, fmt.Errorf("read Codex rollout %s: %w", path, errCodexRolloutMissing)
		}
		return Metrics{}, fmt.Errorf("read Codex rollout %s: %w", path, err)
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	var totals codexWindowTotals
	found := false
	lineNumber := 0
	for scanner.Scan() {
		lineNumber++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		observed, err := totals.observeLine(window, line)
		if err != nil {
			return Metrics{}, codexRolloutParseError(path, lineNumber, err)
		}
		found = found || observed
	}
	if err := scanner.Err(); err != nil {
		return Metrics{}, fmt.Errorf("read Codex rollout %s: %w", path, err)
	}
	if !found {
		return Metrics{}, codexRolloutParseError(path, 0, errors.New("rollout has no token_count event"))
	}
	return totals.usage(), nil
}

func codexRolloutParseError(path string, lineNumber int, cause error) error {
	if lineNumber == 0 {
		return fmt.Errorf("%w: %s: %v", errCodexRolloutParse, path, cause)
	}
	return fmt.Errorf("%w: %s line %d: %v", errCodexRolloutParse, path, lineNumber, cause)
}

func parseCodexTokenUsage(fields *codexTokenUsage) (Metrics, error) {
	if fields == nil {
		return Metrics{}, errors.New("token_count event has no total_token_usage")
	}
	if fields.InputTokens == nil || fields.CachedInputTokens == nil || fields.CacheWriteInputTokens == nil ||
		fields.OutputTokens == nil || fields.ReasoningOutputTokens == nil || fields.TotalTokens == nil {
		return Metrics{}, errors.New("total_token_usage is missing a token field")
	}
	values := []*int64{
		fields.InputTokens, fields.CachedInputTokens, fields.CacheWriteInputTokens,
		fields.OutputTokens, fields.ReasoningOutputTokens, fields.TotalTokens,
	}
	for _, value := range values {
		if *value < 0 {
			return Metrics{}, errors.New("total_token_usage contains negative token counts")
		}
	}
	return Metrics{
		InputTokens:           *fields.InputTokens,
		CachedInputTokens:     *fields.CachedInputTokens,
		CacheWriteInputTokens: *fields.CacheWriteInputTokens,
		OutputTokens:          *fields.OutputTokens,
		ReasoningOutputTokens: *fields.ReasoningOutputTokens,
		TotalTokens:           *fields.TotalTokens,
	}, nil
}

// CollectClaude reads the parent session transcripts and all direct sub-agent
// transcripts for the supplied sessions, selecting records in the invocation
// window and retaining only the last usage snapshot for each message ID.
func CollectClaude(projectRoot, homeDir string, sessionIDs []string, start, end time.Time, claudeConfigDir string) (Metrics, error) {
	if len(sessionIDs) == 0 {
		return Metrics{}, errors.New("Claude invocation did not produce a session id")
	}
	if start.IsZero() || end.IsZero() {
		return Metrics{}, errors.New("Claude invocation has no usage time window")
	}
	if start.After(end) {
		return Metrics{}, errors.New("Claude invocation has an invalid usage time window")
	}
	return collectClaude(projectRoot, homeDir, claudeConfigDir, sessionIDs, start, end)
}

// CollectClaudeAll reads all usage records from the supplied Claude sessions.
// It is used by the read-only usage fallback for runs that predate recorded
// invocation windows.
func CollectClaudeAll(projectRoot, homeDir string, sessionIDs []string, claudeConfigDir string) (Metrics, error) {
	if len(sessionIDs) == 0 {
		return Metrics{}, errors.New("Claude invocation did not produce a session id")
	}
	return collectClaude(projectRoot, homeDir, claudeConfigDir, sessionIDs, time.Time{}, time.Time{})
}

func firstConfigDir(configDirs []string) string {
	if len(configDirs) == 0 {
		return ""
	}
	return configDirs[0]
}

func collectClaude(projectRoot, homeDir, claudeConfigDir string, sessionIDs []string, start, end time.Time) (Metrics, error) {
	reader := claudetranscript.New(homeDir, claudeConfigDir)
	snapshots := make(map[string]transcriptUsage)
	seenSessions := make(map[string]struct{})
	for _, rawSessionID := range sessionIDs {
		if err := collectClaudeSession(reader, projectRoot, rawSessionID, start, end, seenSessions, snapshots); err != nil {
			return Metrics{}, err
		}
	}
	if len(snapshots) == 0 {
		return Metrics{}, errors.New("no Claude usage records found in the invocation window")
	}

	var metrics Metrics
	for _, snapshot := range snapshots {
		metrics.InputTokens += snapshot.InputTokens
		metrics.OutputTokens += snapshot.OutputTokens
		metrics.CacheWriteTokens += snapshot.CacheWriteTokens
		metrics.CacheReadTokens += snapshot.CacheReadTokens
	}
	metrics.WeightedEstimate = float64(metrics.InputTokens) +
		1.25*float64(metrics.CacheWriteTokens) +
		0.1*float64(metrics.CacheReadTokens) +
		float64(metrics.OutputTokens)
	return metrics, nil
}

func collectClaudeSession(
	reader claudetranscript.Reader,
	projectRoot, rawSessionID string,
	start, end time.Time,
	seenSessions map[string]struct{},
	snapshots map[string]transcriptUsage,
) error {
	sessionID := strings.TrimSpace(rawSessionID)
	if sessionID == "" {
		return nil
	}
	if _, seen := seenSessions[sessionID]; seen {
		return nil
	}
	seenSessions[sessionID] = struct{}{}
	transcriptPath, err := reader.Find(projectRoot, sessionID)
	if err != nil {
		return err
	}
	if err := collectTranscriptFile(reader, transcriptPath, start, end, snapshots); err != nil {
		return err
	}
	subagentPaths, err := reader.FindSubagents(projectRoot, sessionID)
	if err != nil {
		return err
	}
	for _, subagentPath := range subagentPaths {
		if err := collectTranscriptFile(reader, subagentPath, start, end, snapshots); err != nil {
			return err
		}
	}
	return nil
}

type transcriptUsage struct {
	InputTokens      int64
	OutputTokens     int64
	CacheWriteTokens int64
	CacheReadTokens  int64
}

type transcriptLine struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Timestamp string          `json:"timestamp"`
	Role      string          `json:"role"`
	Usage     json.RawMessage `json:"usage"`
	Message   struct {
		ID        string          `json:"id"`
		Timestamp string          `json:"timestamp"`
		Role      string          `json:"role"`
		Usage     json.RawMessage `json:"usage"`
	} `json:"message"`
}

func collectTranscriptFile(
	reader claudetranscript.Reader,
	path string,
	start, end time.Time,
	snapshots map[string]transcriptUsage,
) error {
	entries, err := reader.Read(path)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		var record transcriptLine
		if err := json.Unmarshal(entry.Raw, &record); err != nil {
			return transcriptParseError(path, entry.Line, err)
		}
		usageRaw := record.Message.Usage
		if len(usageRaw) == 0 || string(usageRaw) == "null" {
			usageRaw = record.Usage
		}
		if len(usageRaw) == 0 || string(usageRaw) == "null" {
			continue
		}
		role := record.Message.Role
		if role == "" {
			role = record.Role
		}
		if role != "assistant" && record.Type != "assistant" {
			continue
		}
		messageID := record.Message.ID
		if messageID == "" {
			messageID = record.ID
		}
		if strings.TrimSpace(messageID) == "" {
			return transcriptParseError(path, entry.Line, errors.New("usage record has no message id"))
		}
		timestampValue := record.Timestamp
		if timestampValue == "" {
			timestampValue = record.Message.Timestamp
		}
		timestamp, err := parseTimestamp(timestampValue)
		if err != nil {
			return transcriptParseError(path, entry.Line, err)
		}
		if (!start.IsZero() && timestamp.Before(start)) || (!end.IsZero() && timestamp.After(end)) {
			continue
		}
		parsedUsage, err := parseUsage(usageRaw)
		if err != nil {
			return transcriptParseError(path, entry.Line, err)
		}
		// Assigning in transcript order intentionally keeps the final streaming
		// snapshot for a message ID and avoids multiplying content-block snapshots.
		snapshots[messageID] = parsedUsage
	}
	return nil
}

func transcriptParseError(path string, lineNumber int, cause error) error {
	return fmt.Errorf("%w: %s line %d: %v", errTranscriptParse, path, lineNumber, cause)
}

func parseTimestamp(value string) (time.Time, error) {
	if strings.TrimSpace(value) == "" {
		return time.Time{}, errors.New("usage record has no timestamp")
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid timestamp %q", value)
	}
	return parsed, nil
}

func parseUsage(raw json.RawMessage) (transcriptUsage, error) {
	var fields struct {
		InputTokens              *int64 `json:"input_tokens"`
		OutputTokens             *int64 `json:"output_tokens"`
		CacheWriteTokens         *int64 `json:"cache_write_tokens"`
		CacheCreationInputTokens *int64 `json:"cache_creation_input_tokens"`
		CacheReadTokens          *int64 `json:"cache_read_tokens"`
		CacheReadInputTokens     *int64 `json:"cache_read_input_tokens"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return transcriptUsage{}, err
	}
	if fields.InputTokens == nil || fields.OutputTokens == nil {
		return transcriptUsage{}, errors.New("usage record is missing input_tokens or output_tokens")
	}
	cacheWrite := fields.CacheWriteTokens
	if cacheWrite == nil {
		cacheWrite = fields.CacheCreationInputTokens
	}
	cacheRead := fields.CacheReadTokens
	if cacheRead == nil {
		cacheRead = fields.CacheReadInputTokens
	}
	if *fields.InputTokens < 0 ||
		*fields.OutputTokens < 0 ||
		(cacheWrite != nil && *cacheWrite < 0) ||
		(cacheRead != nil && *cacheRead < 0) {
		return transcriptUsage{}, errors.New("usage record contains negative token counts")
	}
	result := transcriptUsage{InputTokens: *fields.InputTokens, OutputTokens: *fields.OutputTokens}
	if cacheWrite != nil {
		result.CacheWriteTokens = *cacheWrite
	}
	if cacheRead != nil {
		result.CacheReadTokens = *cacheRead
	}
	return result, nil
}
