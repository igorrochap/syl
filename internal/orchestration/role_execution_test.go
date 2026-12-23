package orchestration

import (
	"context"
	"io"
	"testing"

	"github.com/igorrochap/syl/internal/harness"
)

func TestStalledRoleRecoveryPromptsPreserveSubagentReportWording(t *testing.T) {
	inlineReports := []harness.SubagentReport{{
		Path: "/session/subagents/agent-1.jsonl",
		Text: "Review the changed files.",
	}}
	pathReports := []harness.SubagentReport{{
		Path:     "/session/subagents/agent-1.jsonl",
		Text:     "Review the changed files.",
		TooLarge: true,
	}}
	tests := []struct {
		name string
		got  string
		want string
	}{
		{
			name: "implementer inline report",
			got:  appendImplementerReports("Continue implementation.", inlineReports),
			want: "Continue implementation.\nFinished subagent reports:\n\n--- Report 1 (/session/subagents/agent-1.jsonl) ---\nReview the changed files.\nUse these reports when continuing the implementation.",
		},
		{
			name: "implementer report path",
			got:  appendImplementerReports("Continue implementation.", pathReports),
			want: "Continue implementation.\nRead the finished subagent reports at these paths before continuing:\n- /session/subagents/agent-1.jsonl\n",
		},
		{
			name: "reviewer inline report",
			got:  stalledReviewRecoveryPrompt(inlineReports, harness.StallWindowLimit),
			want: "The reviewer session stalled after its subagents finished. Continue from the existing session transcript, merge the finished subagent reports when available, and end with the mandatory verdict block from the code-review skill.\nFinished subagent reports:\n\n--- Report 1 (/session/subagents/agent-1.jsonl) ---\nReview the changed files.\nMerge the reports into the review.",
		},
		{
			name: "reviewer report path",
			got:  stalledReviewRecoveryPrompt(pathReports, harness.StallWindowLimit),
			want: "The reviewer session stalled after its subagents finished. Continue from the existing session transcript, merge the finished subagent reports when available, and end with the mandatory verdict block from the code-review skill.\nRead and merge the finished subagent reports at these paths:\n- /session/subagents/agent-1.jsonl\n",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if test.got != test.want {
				t.Fatalf("prompt = %q, want %q", test.got, test.want)
			}
		})
	}
}

func TestCaptureConversationPreservesFeedAcrossReviewerTurns(t *testing.T) {
	adapter := &scriptedConversationAdapter{runs: [][]harness.Event{
		{{Type: harness.EventAssistantText, Text: "First turn", Raw: "first"}},
		{{Type: harness.EventAssistantText, Text: "Second turn", Raw: "second"}},
	}}
	capture := &conversationCapture{}
	options := conversationOptions{request: harness.Request{Prompt: "Review."}, output: io.Discard, mode: RawHarnessOutput}
	for range 2 {
		if _, err := captureConversation(context.Background(), adapter, func(ctx context.Context) (harness.Stream, error) {
			return adapter.Run(ctx, options.request)
		}, options, capture); err != nil {
			t.Fatalf("captureConversation() error = %v", err)
		}
	}
	if got, want := capture.feed.String(), "firstsecond"; got != want {
		t.Fatalf("feed = %q, want exact concatenated bytes %q", got, want)
	}
}

func TestRunReviewExecutionPreservesFeedBytesAcrossStalledTurns(t *testing.T) {
	stall := &harness.SessionStalledError{SessionID: "review-session", Limit: harness.StallWindowLimit}
	adapter := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: "Partial review.", Raw: "first"},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: conversationTestVerdict, Raw: "second"},
		}},
		runWaitErrors: []error{stall},
	}
	review, err := RunReviewExecution(context.Background(), adapter, harness.Request{Prompt: "Review."}, io.Discard, RawHarnessOutput, nil)
	if err != nil {
		t.Fatalf("RunReviewExecution() error = %v", err)
	}
	if got, want := review.Feed, "firstsecond"; got != want {
		t.Fatalf("Feed = %q, want exact bytes %q", got, want)
	}
}

func TestImplementerStallRecoverySessionPreference(t *testing.T) {
	tests := []struct {
		name             string
		stalledSessionID string
		initialSessionID string
		recordedSessions []string
		wantSessionID    string
	}{
		{
			name:             "stalled session first",
			stalledSessionID: "stalled-session", initialSessionID: "initial-session",
			recordedSessions: []string{"last-session"}, wantSessionID: "stalled-session",
		},
		{
			name:             "initial session second",
			initialSessionID: "initial-session", recordedSessions: []string{"last-session"},
			wantSessionID: "initial-session",
		},
		{
			name:             "last recorded session third",
			recordedSessions: []string{"earlier-session", "last-session"}, wantSessionID: "last-session",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			adapter := &scriptedConversationAdapter{
				resumes: [][]harness.Event{{
					{Type: harness.EventSession, SessionID: test.wantSessionID},
					{Type: harness.EventAssistantText, Text: "Continued implementation."},
				}},
			}
			_, err := recoverStalledImplementer(context.Background(), adapter, implementExecutionOptions{
				request: harness.Request{Prompt: "Continue."}, initialSessionID: test.initialSessionID,
				output: io.Discard, mode: ParsedHarnessOutput,
			}, implementExecution{harnessTranscript: harnessTranscript{SessionIDs: test.recordedSessions}}, &harness.SessionStalledError{
				SessionID: test.stalledSessionID,
			}, io.Discard)
			if err != nil {
				t.Fatalf("recoverStalledImplementer() error = %v", err)
			}
			if len(adapter.resumeCalls) != 1 || adapter.resumeCalls[0].sessionID != test.wantSessionID {
				t.Fatalf("resume calls = %#v, want session %q", adapter.resumeCalls, test.wantSessionID)
			}
		})
	}
}

func TestReviewerStallRecoveryUsesLastSessionWhenStallHasNoSessionID(t *testing.T) {
	adapter := &scriptedConversationAdapter{resumes: [][]harness.Event{{
		{Type: harness.EventSession, SessionID: "last-review-session"},
		{Type: harness.EventAssistantText, Text: conversationTestVerdict},
	}}}
	_, err := recoverStalledReview(context.Background(), adapter, reviewExecutionOptions{
		request: harness.Request{Prompt: "Review."}, output: io.Discard, mode: ParsedHarnessOutput,
	}, ReviewExecution{SessionIDs: []string{"earlier-review-session", "last-review-session"}},
		&harness.SessionStalledError{}, &conversationCapture{},
	)
	if err != nil {
		t.Fatalf("recoverStalledReview() error = %v", err)
	}
	if len(adapter.resumeCalls) != 1 || adapter.resumeCalls[0].sessionID != "last-review-session" {
		t.Fatalf("resume calls = %#v, want the last recorded reviewer session", adapter.resumeCalls)
	}
}
