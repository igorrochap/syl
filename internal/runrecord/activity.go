package runrecord

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const activitiesFile = "activities.jsonl"
const maxActivityEventSize = 16 * 1024 * 1024

// ReadActivities decodes the Activity log inside a Run directory.
func ReadActivities(runDirectory string, files FileSystem) ([]ActivityEvent, error) {
	if files == nil {
		files = osFileSystem{}
	}
	activityLogPath := filepath.Join(runDirectory, activitiesFile)
	contents, err := files.ReadFile(activityLogPath)
	if err != nil {
		return nil, &activityLogReadError{path: activityLogPath, err: err}
	}
	return ParseActivities(contents)
}

type activityLogReadError struct {
	path string
	err  error
}

func (readError *activityLogReadError) Error() string {
	return fmt.Sprintf("read Activity log %s: %v", readError.path, readError.err)
}

func (readError *activityLogReadError) Unwrap() error {
	return readError.err
}

// ActivityEventType identifies one append-only Activity log event.
type ActivityEventType string

const (
	// ActivityStart marks the opening of an Activity span.
	ActivityStart ActivityEventType = "start"
	// ActivityEnd marks the closing of an Activity span.
	ActivityEnd ActivityEventType = "end"
)

// ActivitySpanStart records one timed Activity occurrence as it opens.
type ActivitySpanStart struct {
	Type           ActivityEventType `json:"type"`
	SpanID         string            `json:"span_id"`
	ParentSpanID   string            `json:"parent_span_id"`
	TranscriptPath string            `json:"transcript_path,omitempty"`
	Activity       Activity          `json:"activity"`
	Iteration      string            `json:"iteration"`
	Attempt        int               `json:"attempt,omitempty"`
	Label          string            `json:"label"`
	StartedAt      time.Time         `json:"started_at"`
}

// SpanTranscriptPath returns the Run-relative transcript path for one span.
func SpanTranscriptPath(spanID string) string {
	return path.Join("spans", spanID+".transcript")
}

// ActivitySpanEnd records one Activity occurrence as it closes.
type ActivitySpanEnd struct {
	Type        ActivityEventType `json:"type"`
	SpanID      string            `json:"span_id"`
	EndedAt     time.Time         `json:"ended_at"`
	Outcome     string            `json:"outcome"`
	Compactions int               `json:"compactions,omitempty"`
	Answer      string            `json:"answer,omitempty"`
	Details     string            `json:"details,omitempty"`
}

// ActivityEvent is one decoded Activity log line.
type ActivityEvent struct {
	Type  ActivityEventType
	Start *ActivitySpanStart
	End   *ActivitySpanEnd
}

// ParseActivities reads the JSON object on each line of activities.jsonl.
func ParseActivities(contents []byte) ([]ActivityEvent, error) {
	var events []ActivityEvent
	scanner := bufio.NewScanner(strings.NewReader(string(contents)))
	scanner.Buffer(make([]byte, 64*1024), maxActivityEventSize)
	lineNumber := 0
	for scanner.Scan() {
		lineNumber++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var header struct {
			Type ActivityEventType `json:"type"`
		}
		if err := json.Unmarshal([]byte(line), &header); err != nil {
			return nil, fmt.Errorf("decode %s line %d: %w", activitiesFile, lineNumber, err)
		}
		switch header.Type {
		case ActivityStart:
			var start ActivitySpanStart
			if err := json.Unmarshal([]byte(line), &start); err != nil {
				return nil, fmt.Errorf("decode %s line %d: %w", activitiesFile, lineNumber, err)
			}
			events = append(events, ActivityEvent{Type: ActivityStart, Start: &start})
		case ActivityEnd:
			var end ActivitySpanEnd
			if err := json.Unmarshal([]byte(line), &end); err != nil {
				return nil, fmt.Errorf("decode %s line %d: %w", activitiesFile, lineNumber, err)
			}
			events = append(events, ActivityEvent{Type: ActivityEnd, End: &end})
		default:
			return nil, fmt.Errorf("decode %s line %d: unknown event type %q", activitiesFile, lineNumber, header.Type)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", activitiesFile, err)
	}
	return events, nil
}

// AppendActivityStart writes a span start event immediately to the Activity log.
func (writer *Writer) AppendActivityStart(start ActivitySpanStart) error {
	start.Type = ActivityStart
	if start.TranscriptPath != "" {
		if start.TranscriptPath != SpanTranscriptPath(start.SpanID) {
			return fmt.Errorf("invalid transcript path %q for Activity span %q", start.TranscriptPath, start.SpanID)
		}
		if err := writer.createSpanTranscript(start.SpanID); err != nil {
			return err
		}
	}
	return writer.appendActivityEvent(start)
}

// AppendSpanTranscript appends rendered content to one span's live transcript.
func (writer *Writer) AppendSpanTranscript(spanID string, contents []byte) error {
	transcriptPath, err := writer.spanTranscriptFilePath(spanID)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(transcriptPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open span transcript %s: %w", transcriptPath, err)
	}
	if _, err := file.Write(contents); err != nil {
		_ = file.Close()
		return fmt.Errorf("append span transcript %s: %w", transcriptPath, err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("sync span transcript %s: %w", transcriptPath, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close span transcript %s: %w", transcriptPath, err)
	}
	return nil
}

func (writer *Writer) createSpanTranscript(spanID string) error {
	transcriptPath, err := writer.spanTranscriptFilePath(spanID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(transcriptPath), 0o755); err != nil {
		return fmt.Errorf("create span transcript directory: %w", err)
	}
	file, err := os.OpenFile(transcriptPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("create span transcript %s: %w", transcriptPath, err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("sync span transcript %s: %w", transcriptPath, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close span transcript %s: %w", transcriptPath, err)
	}
	return nil
}

func (writer *Writer) spanTranscriptFilePath(spanID string) (string, error) {
	if strings.TrimSpace(spanID) == "" || filepath.Base(spanID) != spanID {
		return "", fmt.Errorf("invalid span id %q", spanID)
	}
	transcriptPath := filepath.Join(writer.directory, filepath.FromSlash(SpanTranscriptPath(spanID)))
	return transcriptPath, nil
}

// AppendActivityEnd writes a span end event immediately to the Activity log.
func (writer *Writer) AppendActivityEnd(end ActivitySpanEnd) error {
	end.Type = ActivityEnd
	return writer.appendActivityEvent(end)
}

func (writer *Writer) appendActivityEvent(event any) error {
	contents, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("encode Activity log event: %w", err)
	}
	contents = append(contents, '\n')
	activityLogPath := filepath.Join(writer.directory, activitiesFile)
	file, err := os.OpenFile(activityLogPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open Activity log %s: %w", activityLogPath, err)
	}
	if _, err := file.Write(contents); err != nil {
		_ = file.Close()
		return fmt.Errorf("append Activity log %s: %w", activityLogPath, err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("sync Activity log %s: %w", activityLogPath, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close Activity log %s: %w", activityLogPath, err)
	}
	return nil
}
