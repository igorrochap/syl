package orchestration

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/harness"
	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/ui"
	"github.com/igorrochap/syl/internal/verdict"
)

const conversationTestVerdict = "VERDICT: approve\nSUMMARY: The working tree is ready\nFINDINGS:\n"

const malformedFindingVerdict = `VERDICT: revise
SUMMARY: Verification evidence is incomplete.
FINDINGS:
- [blocking] (Spec) A required verification screenshot is missing.
- [nit] review.go:12 — Keep this valid finding.
`

const correctedFindingVerdict = `VERDICT: revise
SUMMARY: Verification evidence is incomplete.
FINDINGS:
- [blocking] Verification evidence — (Spec) A required verification screenshot is missing.
- [nit] review.go:12 — Keep this valid finding.
`

func TestProcessSubagentEventNormalizesAndValidatesIdentifiers(t *testing.T) {
	sink := &recordingSubagentEventSink{}
	events := []harness.Event{
		{Type: harness.EventCompaction},
		{Type: harness.EventSubagentStarted, SubagentID: " child-1 ", SubagentLabel: " Child review "},
		{Type: harness.EventToolUse, SubagentID: " child-1 ", ToolName: "Read", ArgumentGist: "file.go"},
		{Type: harness.EventSubagentFinished, SubagentID: " child-1 "},
	}
	for _, event := range events {
		if err := processSubagentEvent(event, sink); err != nil {
			t.Fatalf("process event %#v: %v", event, err)
		}
	}
	if len(sink.started) != 1 || sink.started[0] != (recordingSubagentStart{id: "child-1", label: "Child review"}) {
		t.Fatalf("started children = %#v, want normalized id and label", sink.started)
	}
	if len(sink.tools) != 1 || sink.tools[0] != (recordedSubagentTool{id: "child-1", name: "Read", gist: "file.go"}) {
		t.Fatalf("tool events = %#v, want normalized child id", sink.tools)
	}
	if len(sink.finished) != 1 || sink.finished[0] != "child-1" {
		t.Fatalf("finished child ids = %#v, want normalized id", sink.finished)
	}
	if sink.compactions != 1 {
		t.Fatalf("compactions = %d, want one", sink.compactions)
	}
}

func TestProcessSubagentEventRejectsEmptyStartAndIgnoresEmptyFollowupIDs(t *testing.T) {
	for _, event := range []harness.Event{
		{Type: harness.EventSubagentStarted, SubagentID: " ", SubagentLabel: "Child"},
		{Type: harness.EventSubagentStarted, SubagentID: "child-1", SubagentLabel: "\t"},
	} {
		t.Run("invalid start "+event.SubagentID+"/"+event.SubagentLabel, func(t *testing.T) {
			sink := &recordingSubagentEventSink{}
			if err := processSubagentEvent(event, sink); err == nil || !strings.Contains(err.Error(), "id and label are required") {
				t.Fatalf("processSubagentEvent() error = %v, want empty id/label validation", err)
			}
			if len(sink.started) != 0 {
				t.Fatalf("started children = %#v, want no start for invalid event", sink.started)
			}
		})
	}

	sink := &recordingSubagentEventSink{}
	for _, event := range []harness.Event{
		{Type: harness.EventSubagentFinished, SubagentID: " \t "},
		{Type: harness.EventToolUse, SubagentID: "  ", ToolName: "Read", ArgumentGist: "file.go"},
	} {
		if err := processSubagentEvent(event, sink); err != nil {
			t.Fatalf("process empty-id event %#v: %v", event, err)
		}
	}
	if len(sink.finished) != 0 || len(sink.tools) != 0 {
		t.Fatalf("empty-id follow-up events reached sink: finished=%#v tools=%#v", sink.finished, sink.tools)
	}
}

type recordingSubagentStart struct {
	id    string
	label string
}

type recordedSubagentTool struct {
	id   string
	name string
	gist string
}

type recordingSubagentEventSink struct {
	started     []recordingSubagentStart
	finished    []string
	tools       []recordedSubagentTool
	compactions int
}

func (sink *recordingSubagentEventSink) SubagentStarted(id, label string) error {
	sink.started = append(sink.started, recordingSubagentStart{id: id, label: label})
	return nil
}

func (sink *recordingSubagentEventSink) SubagentTool(id, name, gist string) {
	sink.tools = append(sink.tools, recordedSubagentTool{id: id, name: name, gist: gist})
}

func (sink *recordingSubagentEventSink) SubagentFinished(id string) error {
	sink.finished = append(sink.finished, id)
	return nil
}

func (sink *recordingSubagentEventSink) SessionCompacted() { sink.compactions++ }

func (*recordingSubagentEventSink) startTimedChild(string) (timedActivityChild, error) {
	return nil, nil
}

func TestRunReviewExecutionKeepsPartialOutputWhenHarnessWaitFails(t *testing.T) {
	adapter := &failedConversationAdapter{
		events: []harness.Event{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: "Partial reviewer response."},
		},
		err: errors.New("idle timeout\nSession state: Subagents: 2 total, 2 finished"),
	}

	review, err := RunReviewExecution(context.Background(), adapter, harness.Request{}, io.Discard, ParsedHarnessOutput, nil)
	if err == nil || !strings.Contains(err.Error(), "Subagents: 2 total, 2 finished") {
		t.Fatalf("RunReviewExecution() error = %v, want failed stream error", err)
	}
	if review.Transcript != "Partial reviewer response." || strings.TrimSpace(review.Feed) != "Partial reviewer response." ||
		len(review.SessionIDs) != 1 || review.SessionIDs[0] != "review-session" {
		t.Fatalf("partial review = %#v, want captured transcript, feed, and session", review)
	}
}

func TestRunReviewExecutionRecoversStalledSessionWithFinishedSubagentReports(t *testing.T) {
	stall := &harness.SessionStalledError{
		SessionID:    "review-session",
		Limit:        harness.StallWindowLimit,
		StateSummary: "Task notifications: 2 enqueued, 0 dequeued or removed\nSubagents: 2 total, 2 finished",
		Reports: []harness.SubagentReport{
			{Path: "/claude/session/subagents/agent-1.jsonl", Text: "Standards report: no findings."},
			{Path: "/claude/session/subagents/agent-2.jsonl", Text: "Spec report: missing validation."},
		},
	}
	adapter := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: "Partial reviewer response."},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: conversationTestVerdict},
		}},
		runWaitErrors:    []error{stall},
		resumeWaitErrors: []error{nil},
	}

	review, err := RunReviewExecution(
		context.Background(), adapter, harness.Request{Prompt: "original review"}, io.Discard, ProgressHarnessOutput, nil,
	)
	if err != nil {
		t.Fatalf("RunReviewExecution() error = %v", err)
	}
	if review.Verdict.Status != verdict.Approve {
		t.Fatalf("verdict = %#v, want recovered approve verdict", review.Verdict)
	}
	if len(adapter.resumeCalls) != 1 || adapter.resumeCalls[0].sessionID != "review-session" {
		t.Fatalf("resume calls = %#v, want one resume of stalled session", adapter.resumeCalls)
	}
	for _, want := range []string{
		"Standards report: no findings.",
		"Spec report: missing validation.",
		"Merge the reports",
		"mandatory verdict block",
	} {
		if !strings.Contains(adapter.resumeCalls[0].prompt, want) {
			t.Errorf("recovery prompt = %q, want %q", adapter.resumeCalls[0].prompt, want)
		}
	}
	if len(review.SessionIDs) != 2 || review.SessionIDs[0] != "review-session" || review.SessionIDs[1] != "review-session" {
		t.Fatalf("session ids = %v, want one id recorded for each turn", review.SessionIDs)
	}
	for _, want := range []string{"Partial reviewer response.", conversationTestVerdict} {
		if !strings.Contains(review.Transcript, want) || !strings.Contains(review.Feed, want) {
			t.Errorf("review output omitted %q: %#v", want, review)
		}
	}
}

func TestRunReviewExecutionFailsWhenStalledRecoveryAlsoStalls(t *testing.T) {
	firstStall := &harness.SessionStalledError{
		SessionID: "review-session", Limit: harness.StallWindowLimit, StateSummary: "first session summary",
	}
	secondStall := &harness.SessionStalledError{
		SessionID: "review-session", Limit: harness.NoProgressLimit, StateSummary: "second session summary",
	}
	adapter := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: "First turn."},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: "Recovery turn."},
		}},
		runWaitErrors:    []error{firstStall},
		resumeWaitErrors: []error{secondStall},
	}

	review, err := RunReviewExecution(context.Background(), adapter, harness.Request{}, io.Discard, ProgressHarnessOutput, nil)
	if err == nil || !strings.Contains(err.Error(), "no-progress limit") || !strings.Contains(err.Error(), "second session summary") {
		t.Fatalf("RunReviewExecution() error = %v, want second no-progress limit and session summary", err)
	}
	if len(adapter.resumeCalls) != 1 {
		t.Fatalf("resume calls = %d, want exactly one recovery attempt", len(adapter.resumeCalls))
	}
	for _, want := range []string{"First turn.", "Recovery turn."} {
		if !strings.Contains(review.Transcript, want) || !strings.Contains(review.Feed, want) {
			t.Errorf("failed review output omitted %q: %#v", want, review)
		}
	}
	if len(review.SessionIDs) != 2 {
		t.Fatalf("session ids = %v, want both turn ids", review.SessionIDs)
	}
}

func TestRunReviewExecutionResumesAfterNoProgressLimit(t *testing.T) {
	stall := &harness.SessionStalledError{
		SessionID:    "review-session",
		Limit:        harness.NoProgressLimit,
		StateSummary: "Unanswered api-request age: 15m0s",
		Reports: []harness.SubagentReport{{
			Path: "/claude/session/subagents/agent-standards.jsonl",
			Text: "Finished report: no standards findings.",
		}},
	}
	adapter := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: "Partial reviewer response."},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: conversationTestVerdict},
		}},
		runWaitErrors: []error{stall},
	}

	review, err := RunReviewExecution(context.Background(), adapter, harness.Request{}, io.Discard, ProgressHarnessOutput, nil)
	if err != nil {
		t.Fatalf("RunReviewExecution() error = %v", err)
	}
	if review.Verdict.Status != verdict.Approve || len(adapter.resumeCalls) != 1 {
		t.Fatalf("review = %#v, resume calls = %d; want recovered approve verdict after one resume", review, len(adapter.resumeCalls))
	}
	for _, want := range []string{
		"no-progress limit",
		"existing session transcript",
		"merge the finished subagent reports",
		"Finished report: no standards findings.",
		"mandatory verdict block",
	} {
		if !strings.Contains(adapter.resumeCalls[0].prompt, want) {
			t.Errorf("recovery prompt = %q, want %q", adapter.resumeCalls[0].prompt, want)
		}
	}
}

func TestRunReviewExecutionUsesReportPathsWhenRecoveryReportsAreTooLarge(t *testing.T) {
	prompt := stalledReviewRecoveryPrompt([]harness.SubagentReport{{
		Path:     "/claude/session/subagents/agent-large.jsonl",
		Text:     "must not be embedded",
		TooLarge: true,
	}}, harness.StallWindowLimit)
	if !strings.Contains(prompt, "/claude/session/subagents/agent-large.jsonl") {
		t.Fatalf("recovery prompt = %q, want report path", prompt)
	}
	if strings.Contains(prompt, "must not be embedded") {
		t.Fatalf("recovery prompt = %q, want path in place of report text", prompt)
	}
	if !strings.Contains(prompt, "merge the finished subagent reports") || !strings.Contains(prompt, "mandatory verdict block") {
		t.Fatalf("recovery prompt = %q, want report merge and verdict instructions", prompt)
	}
}

func TestRunReviewExecutionFallsBackWhenStalledSessionResumeCannotStart(t *testing.T) {
	stall := &harness.SessionStalledError{SessionID: "review-session", StateSummary: "finished reports queued"}
	adapter := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: "Partial first review."},
		}, {
			{Type: harness.EventSession, SessionID: "fresh-review-session"},
			{Type: harness.EventAssistantText, Text: conversationTestVerdict},
		}},
		runWaitErrors:     []error{stall, nil},
		resumeStartErrors: []error{errors.New("session is unavailable")},
	}

	review, err := RunReviewExecution(context.Background(), adapter, harness.Request{Prompt: "original review"}, io.Discard, ProgressHarnessOutput, nil)
	if err != nil {
		t.Fatalf("RunReviewExecution() error = %v", err)
	}
	if review.Verdict.Status != verdict.Approve || adapter.runCalls != 2 || len(adapter.resumeCalls) != 1 {
		t.Fatalf("review = %#v; run calls = %d; resume calls = %d, want fresh-run fallback verdict", review, adapter.runCalls, len(adapter.resumeCalls))
	}
	if !strings.Contains(review.Transcript, "Partial first review.") || !strings.Contains(review.Transcript, conversationTestVerdict) {
		t.Fatalf("transcript = %q, want stalled and fallback turns", review.Transcript)
	}
}

func TestRunReviewExecutionDoesNotDuplicateResultAfterAssistantDeltas(t *testing.T) {
	adapter := &scriptedConversationAdapter{runs: [][]harness.Event{{
		{Type: harness.EventSession, SessionID: "review-session"},
		{Type: harness.EventAssistantText, Text: conversationTestVerdict},
		{Type: harness.EventResult, Text: conversationTestVerdict},
	}}}
	var output strings.Builder

	review, err := RunReviewExecution(context.Background(), adapter, harness.Request{}, &output, ParsedHarnessOutput, nil)
	if err != nil {
		t.Fatalf("RunReviewExecution() error = %v", err)
	}
	if review.Verdict.Status != verdict.Approve {
		t.Fatalf("verdict status = %q, want approve", review.Verdict.Status)
	}
	if review.Transcript != conversationTestVerdict {
		t.Fatalf("transcript = %q, want one assistant message %q", review.Transcript, conversationTestVerdict)
	}
	if output.String() != conversationTestVerdict {
		t.Fatalf("parsed output = %q, want one assistant message %q", output.String(), conversationTestVerdict)
	}
}

func TestConsumeHarnessStreamSeparatesToolsWithoutSplittingAssistantChunks(t *testing.T) {
	stream := scriptedConversationStream{events: []harness.Event{
		{Type: harness.EventAssistantText, Text: "running the full quality gate"},
		{Type: harness.EventAssistantText, Text: " now"},
		{Type: harness.EventToolUse, ToolName: "Bash", ArgumentGist: "go test ./..."},
	}}
	var output strings.Builder

	if _, err := consumeHarnessStream(stream, streamEventOptions{
		output: &output, mode: ParsedHarnessOutput, captureSessionEvents: true,
	}); err != nil {
		t.Fatalf("consumeHarnessStream() error = %v", err)
	}

	want := "running the full quality gate now\ntool: Bash — go test ./...\n"
	if output.String() != want {
		t.Fatalf("parsed output = %q, want %q", output.String(), want)
	}
}

func TestRunReviewExecutionUsesResultTextWhenNoAssistantDeltasArrive(t *testing.T) {
	adapter := &scriptedConversationAdapter{runs: [][]harness.Event{{
		{Type: harness.EventSession, SessionID: "review-session"},
		{Type: harness.EventResult, Text: conversationTestVerdict},
	}}}

	review, err := RunReviewExecution(context.Background(), adapter, harness.Request{}, io.Discard, ParsedHarnessOutput, nil)
	if err != nil {
		t.Fatalf("RunReviewExecution() error = %v", err)
	}
	if review.Verdict.Status != verdict.Approve {
		t.Fatalf("verdict status = %q, want approve", review.Verdict.Status)
	}
	if review.Transcript != conversationTestVerdict {
		t.Fatalf("transcript = %q, want result fallback %q", review.Transcript, conversationTestVerdict)
	}
}

func TestRunReviewExecutionFailsAfterOneUnparseableVerdictReask(t *testing.T) {
	adapter := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: malformedFindingVerdict},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: malformedFindingVerdict},
		}},
	}

	review, err := RunReviewExecution(context.Background(), adapter, harness.Request{}, io.Discard, ParsedHarnessOutput, nil)
	if err == nil || !strings.Contains(err.Error(), "reviewer produced no parseable verdict") {
		t.Fatalf("RunReviewExecution() error = %v, want unparseable-verdict failure", err)
	}
	if len(adapter.resumeCalls) != 1 {
		t.Fatalf("resume calls = %#v, want exactly one verdict re-ask", adapter.resumeCalls)
	}
	assertContainsAll(t, adapter.resumeCalls[0].prompt,
		"invalid verdict finding \"- [blocking] (Spec) A required verification screenshot is missing.\"",
		"Format each finding as - [blocking|nit] location — description",
		"Return the complete corrected verdict block",
		"Preserve the verdict status, severity, and substance of every finding",
	)
	if !strings.Contains(review.Transcript, malformedFindingVerdict) {
		t.Fatalf("transcript = %q, want the full failed review transcript", review.Transcript)
	}
	if !strings.Contains(err.Error(), "invalid verdict finding \"- [blocking] (Spec) A required verification screenshot is missing.\"") {
		t.Fatalf("error = %v, want parser error with offending finding", err)
	}
}

func TestRunReviewExecutionAcceptsCorrectedCompleteVerdictAfterReask(t *testing.T) {
	adapter := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: malformedFindingVerdict},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: correctedFindingVerdict},
		}},
	}

	review, err := RunReviewExecution(context.Background(), adapter, harness.Request{}, io.Discard, ParsedHarnessOutput, nil)
	if err != nil {
		t.Fatalf("RunReviewExecution() error = %v", err)
	}
	if review.Verdict.Status != verdict.Revise || len(review.Verdict.Findings) != 2 {
		t.Fatalf("verdict = %#v, want revise with both findings", review.Verdict)
	}
	if review.Verdict.Findings[0] != (verdict.Finding{
		Kind: verdict.Blocking, Location: "Verification evidence", Issue: "(Spec) A required verification screenshot is missing.",
	}) || review.Verdict.Findings[1] != (verdict.Finding{
		Kind: verdict.Nit, Location: "review.go:12", Issue: "Keep this valid finding.",
	}) {
		t.Fatalf("findings = %#v, want repaired finding and preserved valid finding", review.Verdict.Findings)
	}
	if len(adapter.resumeCalls) != 1 || !strings.Contains(adapter.resumeCalls[0].prompt, "- [blocking] (Spec) A required verification screenshot is missing.") {
		t.Fatalf("resume calls = %#v, want one re-ask identifying malformed finding", adapter.resumeCalls)
	}
}

func TestRunReviewExecutionReaskIdentifiesInvalidFindingTag(t *testing.T) {
	const invalidFinding = "- [major] foo.go — x"
	adapter := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: "VERDICT: revise\nSUMMARY: Fix required\nFINDINGS:\n" + invalidFinding + "\n"},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: conversationTestVerdict},
		}},
	}

	_, err := RunReviewExecution(context.Background(), adapter, harness.Request{}, io.Discard, ParsedHarnessOutput, nil)
	if err != nil {
		t.Fatalf("RunReviewExecution() error = %v", err)
	}
	if len(adapter.resumeCalls) != 1 {
		t.Fatalf("resume calls = %#v, want exactly one verdict re-ask", adapter.resumeCalls)
	}
	assertContainsAll(t, adapter.resumeCalls[0].prompt,
		`invalid verdict finding tag "major" in finding "`+invalidFinding+`"`,
		"Format each finding as - [blocking|nit] location — description",
	)
}

func TestRunReviewExecutionRecoversWhenVerdictReaskStalls(t *testing.T) {
	stall := &harness.SessionStalledError{
		SessionID:    "review-session",
		Limit:        harness.NoProgressLimit,
		StateSummary: "Unanswered api-request age: 15m0s",
		Reports: []harness.SubagentReport{{
			Path: "/claude/session/subagents/agent-standards.jsonl",
			Text: "Finished report not included in the verdict re-ask.",
		}},
	}
	adapter := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: "The review is complete, but the verdict is missing."},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: "The verdict re-ask stalled."},
		}, {
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: conversationTestVerdict},
		}},
		resumeWaitErrors: []error{stall, nil},
	}

	review, err := RunReviewExecution(context.Background(), adapter, harness.Request{}, io.Discard, ProgressHarnessOutput, nil)
	if err != nil {
		t.Fatalf("RunReviewExecution() error = %v, want recovery after stalled verdict re-ask", err)
	}
	if review.Verdict.Status != verdict.Approve {
		t.Fatalf("verdict = %#v, want approve after recovery", review.Verdict)
	}
	if len(adapter.resumeCalls) != 2 {
		t.Fatalf("resume calls = %d, want verdict re-ask and one recovery", len(adapter.resumeCalls))
	}
	for _, call := range adapter.resumeCalls {
		if call.sessionID != "review-session" {
			t.Errorf("resume session = %q, want stalled review session", call.sessionID)
		}
	}
	if !strings.Contains(adapter.resumeCalls[0].prompt, "The verdict parser rejected your response: verdict block is missing") {
		t.Errorf("first resume prompt = %q, want parser-guided verdict re-ask", adapter.resumeCalls[0].prompt)
	}
	for _, want := range []string{
		"no-progress limit",
		"existing session transcript",
		"Finished report not included in the verdict re-ask.",
		"mandatory verdict block",
	} {
		if !strings.Contains(adapter.resumeCalls[1].prompt, want) {
			t.Errorf("recovery prompt = %q, want %q", adapter.resumeCalls[1].prompt, want)
		}
	}
	for _, want := range []string{"The review is complete, but the verdict is missing.", "The verdict re-ask stalled.", conversationTestVerdict} {
		if !strings.Contains(review.Transcript, want) {
			t.Errorf("transcript = %q, want %q", review.Transcript, want)
		}
	}
}

func TestConsumeHarnessStreamPreservesResultErrorsWithAndWithoutDeltas(t *testing.T) {
	for _, tt := range []struct {
		name        string
		assistant   string
		resultError string
	}{
		{name: "deltas present", assistant: "partial response", resultError: "Claude failed after streaming"},
		{name: "deltas absent", resultError: "Claude failed before streaming"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			events := []harness.Event{{Type: harness.EventResult, Text: tt.resultError, IsError: true}}
			if tt.assistant != "" {
				events = append([]harness.Event{{Type: harness.EventAssistantText, Text: tt.assistant}}, events...)
			}

			_, err := consumeHarnessStream(scriptedConversationStream{events: events}, streamEventOptions{
				output: io.Discard, mode: ParsedHarnessOutput, captureSessionEvents: true,
			})
			if err == nil || !strings.Contains(err.Error(), "harness returned an error: "+tt.resultError) {
				t.Fatalf("consumeHarnessStream() error = %v, want harness error %q", err, tt.resultError)
			}
		})
	}
}

func TestRunHarnessConversationPausesOnceForQuestionWithDuplicatedResult(t *testing.T) {
	question := "Before the decision.\nQUESTION:\nWhich database should this use?\nEND QUESTION"
	request := harness.Request{MCP: true}
	adapter := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: question},
			{Type: harness.EventResult, Text: question},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: conversationTestVerdict},
		}},
	}
	questions := NewQuestionHandler(strings.NewReader("Use SQLite.\n"), io.Discard, "review", nil, nil)

	result, err := runHarnessConversation(context.Background(), adapter, func(ctx context.Context) (harness.Stream, error) {
		return adapter.Run(ctx, request)
	}, conversationOptions{
		request:   request,
		output:    io.Discard,
		mode:      ParsedHarnessOutput,
		questions: questions,
	})
	if err != nil {
		t.Fatalf("runHarnessConversation() error = %v", err)
	}
	if len(adapter.resumeCalls) != 1 {
		t.Fatalf("resume calls = %d, want exactly one pause/resume cycle", len(adapter.resumeCalls))
	}
	if !adapter.resumeCalls[0].mcp {
		t.Fatal("resume request MCP = false, want original request setting true")
	}
	if result.Transcript != "Before the decision.\n"+conversationTestVerdict {
		t.Fatalf("transcript = %q, want one question prefix and resumed assistant message", result.Transcript)
	}
}

func TestRunHarnessConversationKeepsQuestionOutputWhenAnswerCannotBeProvided(t *testing.T) {
	for _, test := range []struct {
		name      string
		questions *QuestionHandler
		wantError string
	}{
		{name: "missing handler", wantError: "no terminal question handler"},
		{
			name:      "unavailable input",
			questions: NewQuestionHandler(strings.NewReader(""), io.Discard, "review", nil, nil),
			wantError: "terminal input is unavailable",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			adapter := &scriptedConversationAdapter{runs: [][]harness.Event{{
				{Type: harness.EventSession, SessionID: "review-session"},
				{Type: harness.EventAssistantText, Text: "Before the question.\nQUESTION:\nWhich database?\nEND QUESTION"},
			}}}
			result, err := runHarnessConversation(context.Background(), adapter, func(ctx context.Context) (harness.Stream, error) {
				return adapter.Run(ctx, harness.Request{})
			}, conversationOptions{
				output: io.Discard, mode: ParsedHarnessOutput, questions: test.questions, role: "review",
			})
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("runHarnessConversation() error = %v, want %q", err, test.wantError)
			}
			if !strings.Contains(result.Transcript, "Before the question.") ||
				len(result.SessionIDs) != 1 || result.SessionIDs[0] != "review-session" {
				t.Fatalf("partial question transcript = %#v, want captured output and session", result)
			}
		})
	}
}

func TestRunHarnessConversationRendersQuestionAndConfirmsResume(t *testing.T) {
	adapter := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "implement-session"},
			{Type: harness.EventAssistantText, Text: "Before the decision.\nQUESTION:\nWhich database should this use?\nEND QUESTION"},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "implement-session"},
			{Type: harness.EventAssistantText, Text: "Continuing after the answer."},
		}},
	}
	var output strings.Builder
	questions := NewQuestionHandler(strings.NewReader("Use SQLite.\n"), &output, "#42", nil, nil)

	result, err := runHarnessConversation(context.Background(), adapter, func(ctx context.Context) (harness.Stream, error) {
		return adapter.Run(ctx, harness.Request{})
	}, conversationOptions{
		output:    &output,
		mode:      ParsedHarnessOutput,
		questions: questions,
		role:      "implement",
	})
	if err != nil {
		t.Fatalf("runHarnessConversation() error = %v", err)
	}
	if len(adapter.resumeCalls) != 1 || adapter.resumeCalls[0].prompt != "Use SQLite." {
		t.Fatalf("resume calls = %#v, want one single-line answer", adapter.resumeCalls)
	}
	got := output.String()
	for _, unwanted := range []string{"QUESTION:", "END QUESTION"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("output = %q, must not contain raw protocol marker %q", got, unwanted)
		}
	}
	for _, expected := range []string{
		"implement question on #42",
		"Which database should this use?",
		"answer> ",
		"answer sent — resuming implementer…",
		"--- implement output resumes ---",
		"Continuing after the answer.",
	} {
		if !strings.Contains(got, expected) {
			t.Fatalf("output = %q, want %q", got, expected)
		}
	}
	if strings.Index(got, "answer sent") > strings.Index(got, "Continuing after the answer.") {
		t.Fatalf("output = %q, want confirmation before resumed output", got)
	}
	if result.Transcript != "Before the decision.\nContinuing after the answer." {
		t.Fatalf("transcript = %q, want question prefix and resumed output", result.Transcript)
	}
}

func TestRunHarnessConversationQuestionOutputMatchesGolden(t *testing.T) {
	for _, test := range []struct {
		name string
		mode HarnessOutputMode
	}{
		{name: "default", mode: ProgressHarnessOutput},
		{name: "verbose", mode: ParsedHarnessOutput},
	} {
		t.Run(test.name, func(t *testing.T) {
			adapter := &scriptedConversationAdapter{
				runs: [][]harness.Event{{
					{Type: harness.EventSession, SessionID: "implement-session"},
					{Type: harness.EventAssistantText, Text: "The implementation plan has a decision.\nQUESTION:\nWhich retry budget should apply per Gate attempt or per iteration?\nShould this be per iteration?\nEND QUESTION"},
				}},
				resumes: [][]harness.Event{{
					{Type: harness.EventSession, SessionID: "implement-session"},
					{Type: harness.EventAssistantText, Text: "The implementation continues."},
				}},
			}
			var output strings.Builder
			recorder := newMemoryRunRecorder()
			state := newRunStateTracker(recorder, newRunState(RunSpec{Kind: runrecord.Implement}))
			span, err := startActivitySpan(
				state, &output, test.mode,
				fixedConversationClock{now: time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)},
				1, runrecord.Implementing, "1/1 — implementing", nil,
			)
			if err != nil {
				t.Fatalf("start implementing Activity span: %v", err)
			}
			questions := NewQuestionHandler(strings.NewReader("Per iteration.\n"), &output, "#300", nil, nil)
			questions.setActivitySpan(span)
			defer questions.setActivitySpan(nil)
			_, err = runHarnessConversation(context.Background(), adapter, func(ctx context.Context) (harness.Stream, error) {
				return adapter.Run(ctx, harness.Request{})
			}, conversationOptions{
				output: &output, mode: test.mode, questions: questions, role: "implement",
			})
			if err != nil {
				t.Fatalf("runHarnessConversation() error = %v", err)
			}
			if err := span.finish(context.Background(), nil); err != nil {
				t.Fatalf("finish implementing Activity span: %v", err)
			}

			goldenPath := filepath.Join("testdata", "question-"+test.name+".golden")
			want, err := os.ReadFile(goldenPath)
			if err != nil {
				t.Fatalf("read question golden: %v", err)
			}
			if got := output.String(); got != string(want) {
				t.Fatalf("question output mismatch:\n got: %q\nwant: %q", got, string(want))
			}
		})
	}
}

func TestQuestionHandlerResumesFromWebAnswerAndShowsItsSource(t *testing.T) {
	assertQuestionHandlerResumesFromWebAnswer(t, nil, false)
}

func TestQuestionHandlerResumesFromWebAnswerWithFileWithoutReadDeadlines(t *testing.T) {
	terminal, terminalWriter, err := os.Pipe()
	if err != nil {
		t.Fatalf("create terminal pipe: %v", err)
	}
	t.Cleanup(func() {
		if err := terminal.Close(); err != nil {
			t.Errorf("close terminal reader: %v", err)
		}
	})
	t.Cleanup(func() {
		if err := terminalWriter.Close(); err != nil {
			t.Errorf("close terminal writer: %v", err)
		}
	})
	input := noDeadlineTerminalFile{File: terminal}
	if err := input.SetReadDeadline(time.Now()); !errors.Is(err, os.ErrNoDeadline) {
		t.Fatalf("SetReadDeadline() error = %v, want os.ErrNoDeadline", err)
	}
	assertQuestionHandlerResumesFromWebAnswer(t, input, true)
}

func assertQuestionHandlerResumesFromWebAnswer(t *testing.T, input io.Reader, waitForTerminalReader bool) {
	t.Helper()
	runDir := t.TempDir()
	observer := &questionStateProbe{asked: make(chan string, 1), answered: make(chan struct{}, 1)}
	var output strings.Builder
	questions := NewQuestionHandler(input, &output, "#306", nil, observer)
	questions.setAnswerRunDirectory(runDir)
	adapter := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "implement-306"},
			{Type: harness.EventAssistantText, Text: "QUESTION:\nWhich option?\nEND QUESTION"},
		}},
		resumes: [][]harness.Event{{{Type: harness.EventAssistantText, Text: "Role resumed."}}},
	}
	result := make(chan error, 1)
	go func() {
		_, err := runHarnessConversation(context.Background(), adapter, func(ctx context.Context) (harness.Stream, error) {
			return adapter.Run(ctx, harness.Request{})
		}, conversationOptions{output: &output, mode: ParsedHarnessOutput, questions: questions, role: "implement"})
		result <- err
	}()

	questionID := <-observer.asked
	if questionID != "span-000001" {
		t.Fatalf("question ID = %q, want a question span ID", questionID)
	}
	if waitForTerminalReader {
		// Let the handler enter its blocking file read before the web answer arrives.
		time.Sleep(100 * time.Millisecond)
	}
	if err := runrecord.SubmitQuestionAnswer(runDir, runrecord.QuestionAnswer{
		QuestionID: questionID,
		Answer:     "Use the web page.",
		Source:     runrecord.QuestionAnswerWeb,
	}); err != nil {
		t.Fatalf("submit web answer: %v", err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("runHarnessConversation() error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Role did not resume after web answer")
	}
	if len(adapter.resumeCalls) != 1 || adapter.resumeCalls[0].prompt != "Use the web page." {
		t.Fatalf("Role resume calls = %#v, want web answer in the resume prompt", adapter.resumeCalls)
	}
	if !strings.Contains(output.String(), "answer from web: Use the web page.") {
		t.Fatalf("terminal output = %q, want web answer and source", output.String())
	}
	<-observer.answered
}

func TestQuestionHandlerTerminalAnswerWinsOverLaterWebAnswer(t *testing.T) {
	runDir := t.TempDir()
	observer := &questionStateProbe{asked: make(chan string, 1), answered: make(chan struct{}, 1)}
	questions := NewQuestionHandler(strings.NewReader("Use the terminal.\n"), io.Discard, "#306", nil, observer)
	questions.setAnswerRunDirectory(runDir)
	result := make(chan error, 1)
	go func() {
		answer, err := questions.handle(context.Background(), "implement", "Which option?", compactQuestionPresentation{})
		if answer != "Use the terminal." && err == nil {
			err = errors.New("question handler returned a different answer")
		}
		result <- err
	}()

	questionID := <-observer.asked
	if err := <-result; err != nil {
		t.Fatalf("handle question: %v", err)
	}
	answer, found, err := runrecord.ReadQuestionAnswer(runDir, questionID)
	if err != nil || !found || answer.Source != runrecord.QuestionAnswerTerminal {
		t.Fatalf("winning answer = %#v, found=%v, error=%v; want terminal", answer, found, err)
	}
	if err := runrecord.SubmitQuestionAnswer(runDir, runrecord.QuestionAnswer{
		QuestionID: questionID,
		Answer:     "Use the web page.",
		Source:     runrecord.QuestionAnswerWeb,
	}); !errors.Is(err, runrecord.ErrQuestionAlreadyAnswered) {
		t.Fatalf("later web answer error = %v, want already answered", err)
	}
}

type questionStateProbe struct {
	asked    chan string
	answered chan struct{}
}

type noDeadlineTerminalFile struct {
	*os.File
}

func (noDeadlineTerminalFile) SetReadDeadline(time.Time) error {
	return os.ErrNoDeadline
}

func (probe *questionStateProbe) questionAsked(_, questionID string) {
	probe.asked <- questionID
}

func (probe *questionStateProbe) questionAnswered() {
	probe.answered <- struct{}{}
}

func TestVerboseQuestionAccountsForTerminalAnswerEchoBeforeResume(t *testing.T) {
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
	if err := pty.Setsize(terminal, &pty.Winsize{Rows: 24, Cols: 80}); err != nil {
		t.Fatalf("size PTY: %v", err)
	}
	outputCh := make(chan []byte, 1)
	go func() {
		output, _ := io.ReadAll(master)
		outputCh <- output
	}()

	recorder := newMemoryRunRecorder()
	state := newRunStateTracker(recorder, newRunState(RunSpec{Kind: runrecord.Implement}))
	clock := fixedConversationClock{now: time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)}
	span, err := startActivitySpan(state, terminal, ParsedHarnessOutput, clock, 1, runrecord.Implementing, "1/1 — implementing", nil)
	if err != nil {
		t.Fatalf("start implementing Activity span: %v", err)
	}
	questions := NewQuestionHandler(&terminalEchoReader{output: terminal, answer: "Per iteration.\n"}, terminal, "#300", nil, nil)
	questions.setActivitySpan(span)
	if _, err := questions.handle(context.Background(), "implement", "Which retry budget?", framedQuestionPresentation{}); err != nil {
		t.Fatalf("handle verbose question: %v", err)
	}
	if err := span.finish(context.Background(), nil); err != nil {
		t.Fatalf("finish implementing Activity span: %v", err)
	}
	if err := terminal.Close(); err != nil {
		t.Fatalf("close PTY terminal: %v", err)
	}
	terminalClosed = true
	output := <-outputCh
	if !strings.Contains(string(output), "\x1b[9A\r\x1b[K") {
		t.Fatalf("verbose terminal output = %q, want the live region redrawn nine rows above the cursor after the echoed answer", output)
	}
}

func TestQuestionSpanClosesWhenAnswerReadFailsOrContextIsCancelled(t *testing.T) {
	for _, test := range []struct {
		name         string
		cancelOnRead bool
		wantOutcome  activitySpanOutcome
	}{
		{name: "read fails", wantOutcome: activitySpanFailed},
		{name: "context is cancelled during read", cancelOnRead: true, wantOutcome: activitySpanCancelled},
	} {
		t.Run(test.name, func(t *testing.T) {
			recorder := newMemoryRunRecorder()
			state := newRunStateTracker(recorder, newRunState(RunSpec{Kind: runrecord.Implement}))
			clock := fixedConversationClock{now: time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)}
			span, err := startActivitySpan(state, io.Discard, RawHarnessOutput, clock, 1, runrecord.Implementing, "1/1 — implementing", nil)
			if err != nil {
				t.Fatalf("start implementing Activity span: %v", err)
			}
			ctx := context.Background()
			var cancel context.CancelFunc
			if test.cancelOnRead {
				ctx, cancel = context.WithCancel(ctx)
				defer cancel()
			}
			reader := questionInputErrorReader{
				err: errors.New("terminal input read failed"),
			}
			if cancel != nil {
				reader.onRead = cancel
			}
			questions := NewQuestionHandler(reader, io.Discard, "#300", nil, nil)
			questions.setAnswerRunDirectory(t.TempDir())
			questions.setActivitySpan(span)

			_, err = questions.handle(ctx, "implement", "Which option?", compactQuestionPresentation{})
			if err == nil || !strings.Contains(err.Error(), "terminal input read failed") {
				t.Fatalf("handle() error = %v, want terminal read error", err)
			}
			if finishErr := span.finish(ctx, err); !errors.Is(finishErr, err) {
				t.Fatalf("finish implementing Activity span error = %v, want input error %v", finishErr, err)
			}

			var questionStart *runrecord.ActivitySpanStart
			var questionEnd *runrecord.ActivitySpanEnd
			for _, event := range recorder.activities {
				if event.Start != nil && event.Start.Activity == runrecord.AwaitingAnswer {
					questionStart = event.Start
				}
				if event.End != nil && event.End.Answer == "" && questionStart != nil && event.End.SpanID == questionStart.SpanID {
					questionEnd = event.End
				}
			}
			if questionStart == nil || questionEnd == nil {
				t.Fatalf("Activity events = %#v, want a closed awaiting-answer span", recorder.activities)
			}
			if questionEnd.Outcome != string(test.wantOutcome) {
				t.Fatalf("question span outcome = %q, want %q", questionEnd.Outcome, test.wantOutcome)
			}
			if questionEnd.EndedAt.Before(questionStart.StartedAt) {
				t.Fatalf("question span end = %v before start %v", questionEnd.EndedAt, questionStart.StartedAt)
			}
		})
	}
}

func TestQuestionHandlerWebAnswerStopsTerminalReadAndDiscardsLateLine(t *testing.T) {
	terminal, terminalWriter, err := os.Pipe()
	if err != nil {
		t.Fatalf("create terminal pipe: %v", err)
	}
	t.Cleanup(func() {
		if err := terminal.Close(); err != nil {
			t.Errorf("close terminal reader: %v", err)
		}
	})
	t.Cleanup(func() {
		if err := terminalWriter.Close(); err != nil {
			t.Errorf("close terminal writer: %v", err)
		}
	})

	runDir := t.TempDir()
	observer := &questionStateProbe{asked: make(chan string, 1), answered: make(chan struct{}, 2)}
	questions := NewQuestionHandler(noDeadlineTerminalFile{File: terminal}, io.Discard, "#306", nil, observer)
	questions.setAnswerRunDirectory(runDir)
	first := make(chan string, 1)
	firstErr := make(chan error, 1)
	go func() {
		answer, err := questions.handle(context.Background(), "implement", "First question?", compactQuestionPresentation{})
		first <- answer
		firstErr <- err
	}()

	firstQuestionID := <-observer.asked
	time.Sleep(100 * time.Millisecond)
	if err := runrecord.SubmitQuestionAnswer(runDir, runrecord.QuestionAnswer{
		QuestionID: firstQuestionID,
		Answer:     "Answered on the Run page.",
		Source:     runrecord.QuestionAnswerWeb,
	}); err != nil {
		t.Fatalf("submit first web answer: %v", err)
	}
	select {
	case err := <-firstErr:
		if err != nil {
			t.Fatalf("handle first question: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("first question did not resume after web answer with a file lacking read deadlines")
	}
	if answer := <-first; answer != "Answered on the Run page." {
		t.Fatalf("first answer = %q, want web answer", answer)
	}
	<-observer.answered

	if _, err := terminalWriter.Write([]byte("late answer to first question\n")); err != nil {
		t.Fatalf("write late terminal answer: %v", err)
	}
	second := make(chan struct {
		answer string
		err    error
	}, 1)
	go func() {
		answer, err := questions.handle(context.Background(), "implement", "Second question?", compactQuestionPresentation{})
		second <- struct {
			answer string
			err    error
		}{answer: answer, err: err}
	}()
	secondQuestionID := <-observer.asked
	if secondQuestionID != "span-000002" {
		t.Fatalf("second question ID = %q, want next question span ID", secondQuestionID)
	}
	select {
	case result := <-second:
		t.Fatalf("late answer completed second question: %#v", result)
	case <-time.After(75 * time.Millisecond):
	}
	if _, err := terminalWriter.Write([]byte("Answer to second question\n")); err != nil {
		t.Fatalf("write second terminal answer: %v", err)
	}
	select {
	case result := <-second:
		if result.err != nil || result.answer != "Answer to second question" {
			t.Fatalf("second question result = %#v, want its own terminal answer", result)
		}
	case <-time.After(time.Second):
		t.Fatal("second question did not finish after its terminal answer")
	}
	<-observer.answered
}

func TestQuestionHandlerWebModeReturnsTerminalEOFAndReadErrors(t *testing.T) {
	t.Run("EOF", func(t *testing.T) {
		terminal, terminalWriter, err := os.Pipe()
		if err != nil {
			t.Fatalf("create terminal pipe: %v", err)
		}
		if err := terminalWriter.Close(); err != nil {
			t.Fatalf("close terminal writer: %v", err)
		}
		t.Cleanup(func() {
			if err := terminal.Close(); err != nil {
				t.Errorf("close terminal reader: %v", err)
			}
		})

		questions := NewQuestionHandler(terminal, io.Discard, "#306", nil, nil)
		questions.setAnswerRunDirectory(t.TempDir())
		_, err = questions.handle(context.Background(), "implement", "Which option?", compactQuestionPresentation{})
		if err == nil || !strings.Contains(err.Error(), "terminal input is unavailable") {
			t.Fatalf("handle() error = %v, want terminal EOF error", err)
		}
	})

	t.Run("read error", func(t *testing.T) {
		questions := NewQuestionHandler(questionInputErrorReader{err: errors.New("terminal input read failed")}, io.Discard, "#306", nil, nil)
		questions.setAnswerRunDirectory(t.TempDir())
		_, err := questions.handle(context.Background(), "implement", "Which option?", compactQuestionPresentation{})
		if err == nil || !strings.Contains(err.Error(), "read answer to harness question: terminal input read failed") {
			t.Fatalf("handle() error = %v, want wrapped terminal input error", err)
		}
	})
}

type questionInputErrorReader struct {
	err    error
	onRead func()
}

func (reader questionInputErrorReader) Read([]byte) (int, error) {
	if reader.onRead != nil {
		reader.onRead()
	}
	return 0, reader.err
}

type terminalEchoReader struct {
	output io.Writer
	answer string
}

func (reader *terminalEchoReader) Read(buffer []byte) (int, error) {
	if reader.answer == "" {
		return 0, io.EOF
	}
	n := copy(buffer, reader.answer)
	if _, err := reader.output.Write([]byte(reader.answer[:n])); err != nil {
		return 0, err
	}
	reader.answer = reader.answer[n:]
	return n, nil
}

type fixedConversationClock struct {
	now time.Time
}

func (clock fixedConversationClock) Now() time.Time {
	return clock.now
}

func (fixedConversationClock) NewTicker(time.Duration) ui.Ticker {
	return fixedConversationTicker{}
}

type fixedConversationTicker struct{}

func (fixedConversationTicker) C() <-chan time.Time { return nil }
func (fixedConversationTicker) Stop()               {}

func TestQuestionAnswerSupportsBackslashContinuation(t *testing.T) {
	adapter := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "session"},
			{Type: harness.EventAssistantText, Text: "QUESTION:\nWhich details?\nEND QUESTION"},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventAssistantText, Text: conversationTestVerdict},
		}},
	}
	questions := NewQuestionHandler(strings.NewReader("first line\\\nsecond line\n"), io.Discard, "#42", nil, nil)

	_, err := runHarnessConversation(context.Background(), adapter, func(ctx context.Context) (harness.Stream, error) {
		return adapter.Run(ctx, harness.Request{})
	}, conversationOptions{
		output:    io.Discard,
		mode:      ParsedHarnessOutput,
		questions: questions,
		role:      "review",
	})
	if err != nil {
		t.Fatalf("runHarnessConversation() error = %v", err)
	}
	if len(adapter.resumeCalls) != 1 || adapter.resumeCalls[0].prompt != "first line\nsecond line" {
		t.Fatalf("resume calls = %#v, want joined multi-line answer", adapter.resumeCalls)
	}
}

func TestRunHarnessConversationContinuesIncompleteWorkAfterQuestionAnswer(t *testing.T) {
	adapter := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "implement-session"},
			{Type: harness.EventAssistantText, Text: "QUESTION:\nWhich database?\nEND QUESTION"},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "implement-session"},
			{Type: harness.EventAssistantText, Text: "INCOMPLETE:\nfinish the migration\nEND INCOMPLETE"},
		}},
	}
	questions := NewQuestionHandler(strings.NewReader("Use SQLite.\n"), io.Discard, "#42", nil, nil)

	result, err := runHarnessConversation(context.Background(), adapter, func(ctx context.Context) (harness.Stream, error) {
		return adapter.Run(ctx, harness.Request{})
	}, conversationOptions{
		output: io.Discard, mode: ParsedHarnessOutput, questions: questions, role: implementRole,
	})
	if err != nil {
		t.Fatalf("runHarnessConversation() error = %v", err)
	}
	if len(adapter.resumeCalls) != 1 || adapter.resumeCalls[0].prompt != "Use SQLite." {
		t.Fatalf("resume calls = %#v, want answered question before continuation marker", adapter.resumeCalls)
	}
	if remaining, found := incompleteImplementerTurn(implementExecution{harnessTranscript: harnessTranscript{Transcript: result.Transcript}}); !found || remaining != "finish the migration" {
		t.Fatalf("incompleteImplementerTurn() = (%q, %t), want answered question followed by incomplete work", remaining, found)
	}
}

func TestQuestionAnswerRepromptsAfterEmptyLine(t *testing.T) {
	adapter := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "session"},
			{Type: harness.EventAssistantText, Text: "QUESTION:\nWhich details?\nEND QUESTION"},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventAssistantText, Text: conversationTestVerdict},
		}},
	}
	var output strings.Builder
	questions := NewQuestionHandler(strings.NewReader("\nUseful answer\n"), &output, "#42", nil, nil)

	_, err := runHarnessConversation(context.Background(), adapter, func(ctx context.Context) (harness.Stream, error) {
		return adapter.Run(ctx, harness.Request{})
	}, conversationOptions{
		output:    &output,
		mode:      ParsedHarnessOutput,
		questions: questions,
		role:      "review",
	})
	if err != nil {
		t.Fatalf("runHarnessConversation() error = %v", err)
	}
	if len(adapter.resumeCalls) != 1 || adapter.resumeCalls[0].prompt != "Useful answer" {
		t.Fatalf("resume calls = %#v, want answer after empty-line retry", adapter.resumeCalls)
	}
	if !strings.Contains(output.String(), "answer cannot be empty; please try again") {
		t.Fatalf("output = %q, want empty-answer hint", output.String())
	}
}

func TestQuestionAnswerEOFWithoutAnswerExplainsUnavailableInput(t *testing.T) {
	var output strings.Builder
	questions := NewQuestionHandler(strings.NewReader(""), &output, "#42", nil, nil)

	_, err := questions.Handle(context.Background(), "Which details?")
	if err == nil || !strings.Contains(err.Error(), "terminal input is unavailable") {
		t.Fatalf("Handle() error = %v, want unavailable terminal input", err)
	}
}

func TestMidLineQuestionMentionDoesNotPauseConversation(t *testing.T) {
	adapter := &scriptedConversationAdapter{runs: [][]harness.Event{{
		{Type: harness.EventSession, SessionID: "review-session"},
		{Type: harness.EventAssistantText, Text: "The protocol mentions QUESTION: in prose.\n" + conversationTestVerdict},
	}}}

	result, err := runHarnessConversation(context.Background(), adapter, func(ctx context.Context) (harness.Stream, error) {
		return adapter.Run(ctx, harness.Request{})
	}, conversationOptions{
		output: io.Discard,
		mode:   ParsedHarnessOutput,
		role:   "review",
	})
	if err != nil {
		t.Fatalf("runHarnessConversation() error = %v", err)
	}
	if len(adapter.resumeCalls) != 0 {
		t.Fatal("runHarnessConversation() paused for a mid-line QUESTION mention")
	}
	if result.Transcript != "The protocol mentions QUESTION: in prose.\n"+conversationTestVerdict {
		t.Fatalf("transcript = %q, want ordinary assistant output", result.Transcript)
	}
}

func TestRunReviewExecutionRawOutputStillForwardsBothHarnessLines(t *testing.T) {
	const deltaRaw = "{\"type\":\"stream_event\"}\n"
	const resultRaw = "{\"type\":\"result\"}\n"
	adapter := &scriptedConversationAdapter{runs: [][]harness.Event{{
		{Type: harness.EventAssistantText, Text: conversationTestVerdict, Raw: deltaRaw},
		{Type: harness.EventResult, Text: conversationTestVerdict, Raw: resultRaw},
	}}}
	var output strings.Builder

	review, err := RunReviewExecution(context.Background(), adapter, harness.Request{}, &output, RawHarnessOutput, nil)
	if err != nil {
		t.Fatalf("RunReviewExecution() error = %v", err)
	}
	if got, want := output.String(), deltaRaw+resultRaw; got != want {
		t.Fatalf("raw output = %q, want unchanged harness lines %q", got, want)
	}
	if review.Transcript != conversationTestVerdict {
		t.Fatalf("transcript = %q, want one assistant message", review.Transcript)
	}
	if got, want := review.Feed, deltaRaw+resultRaw; got != want {
		t.Fatalf("raw feed = %q, want unchanged harness lines %q", got, want)
	}
}

type scriptedConversationAdapter struct {
	runs              [][]harness.Event
	resumes           [][]harness.Event
	transcriptPaths   map[string]string
	runWaitErrors     []error
	resumeWaitErrors  []error
	resumeStartErrors []error
	runHooks          []func(harness.Request)
	resumeHooks       []func(harness.Request)
	runCalls          int
	runRequests       []harness.Request
	resumeCalls       []conversationResumeCall
	// Handoff turns resume a session with a /handoff prompt. They are answered
	// apart from the scripted resumes so the implementer turns keep their order.
	handoffCalls []conversationResumeCall
	// writeHandoff makes the handoff turn write its handoff document.
	writeHandoff bool
	handoffErr   error
	handoffHook  func()
}

func (a *scriptedConversationAdapter) SessionTranscriptPath(sessionID string) string {
	return a.transcriptPaths[sessionID]
}

type failedConversationAdapter struct {
	events []harness.Event
	err    error
}

func (a *failedConversationAdapter) Run(context.Context, harness.Request) (harness.Stream, error) {
	return failedConversationStream{events: a.events, err: a.err}, nil
}

func (a *failedConversationAdapter) Resume(context.Context, string, harness.Request) (harness.Stream, error) {
	return failedConversationStream{events: a.events, err: a.err}, nil
}

func (*failedConversationAdapter) Attach(context.Context, harness.Request) error { return nil }

func (*failedConversationAdapter) AttachSession(context.Context, string, harness.Request) error {
	return nil
}

type failedConversationStream struct {
	events []harness.Event
	err    error
}

func (s failedConversationStream) Events() <-chan harness.Event {
	channel := make(chan harness.Event, len(s.events))
	for _, event := range s.events {
		channel <- event
	}
	close(channel)
	return channel
}

func (s failedConversationStream) Wait() error { return s.err }

type conversationResumeCall struct {
	sessionID string
	prompt    string
	mcp       bool
	model     string
	effort    config.Effort
}

func (a *scriptedConversationAdapter) Run(_ context.Context, request harness.Request) (harness.Stream, error) {
	a.runRequests = append(a.runRequests, request)
	if a.runCalls >= len(a.runs) {
		return nil, &scriptedConversationError{message: "no scripted run remains"}
	}
	if a.runCalls < len(a.runHooks) && a.runHooks[a.runCalls] != nil {
		a.runHooks[a.runCalls](request)
	}
	index := a.runCalls
	events := a.runs[index]
	a.runCalls++
	var waitErr error
	if index < len(a.runWaitErrors) {
		waitErr = a.runWaitErrors[index]
	}
	return scriptedConversationStream{events: events, err: waitErr}, nil
}

func (a *scriptedConversationAdapter) Resume(_ context.Context, sessionID string, request harness.Request) (harness.Stream, error) {
	if handoffPath, isHandoff := handoffTurnPath(request.Prompt); isHandoff {
		return a.resumeHandoff(sessionID, handoffPath, request)
	}
	a.resumeCalls = append(a.resumeCalls, conversationResumeCall{sessionID: sessionID, prompt: request.Prompt, mcp: request.MCP, model: request.Model, effort: request.Effort})
	index := len(a.resumeCalls) - 1
	if index >= len(a.resumes) {
		return nil, &scriptedConversationError{message: "no scripted resume remains"}
	}
	if index < len(a.resumeHooks) && a.resumeHooks[index] != nil {
		a.resumeHooks[index](request)
	}
	if index < len(a.resumeStartErrors) && a.resumeStartErrors[index] != nil {
		return nil, a.resumeStartErrors[index]
	}
	var waitErr error
	if index < len(a.resumeWaitErrors) {
		waitErr = a.resumeWaitErrors[index]
	}
	return scriptedConversationStream{events: a.resumes[index], err: waitErr}, nil
}

func handoffTurnPath(prompt string) (string, bool) {
	rest, isHandoff := strings.CutPrefix(prompt, "/handoff ")
	if !isHandoff {
		return "", false
	}
	path, _, _ := strings.Cut(rest, "\n")
	return path, true
}

func (a *scriptedConversationAdapter) resumeHandoff(sessionID, handoffPath string, request harness.Request) (harness.Stream, error) {
	a.handoffCalls = append(a.handoffCalls, conversationResumeCall{sessionID: sessionID, prompt: request.Prompt, mcp: request.MCP})
	if a.handoffHook != nil {
		a.handoffHook()
	}
	if a.writeHandoff {
		if err := os.WriteFile(handoffPath, []byte("handoff for the next iteration"), 0o644); err != nil {
			return nil, err
		}
	}
	events := []harness.Event{{Type: harness.EventSession, SessionID: sessionID}}
	return scriptedConversationStream{events: events, err: a.handoffErr}, nil
}

func (*scriptedConversationAdapter) Attach(context.Context, harness.Request) error { return nil }

func (*scriptedConversationAdapter) AttachSession(context.Context, string, harness.Request) error {
	return nil
}

type scriptedConversationStream struct {
	events []harness.Event
	err    error
}

func (s scriptedConversationStream) Events() <-chan harness.Event {
	channel := make(chan harness.Event, len(s.events))
	for _, event := range s.events {
		channel <- event
	}
	close(channel)
	return channel
}

func (s scriptedConversationStream) Wait() error { return s.err }

type scriptedConversationError struct {
	message string
}

func (e *scriptedConversationError) Error() string { return e.message }
