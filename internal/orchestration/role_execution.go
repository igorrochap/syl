package orchestration

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/igorrochap/syl/internal/harness"
)

type conversationCapture struct {
	feed     bytes.Buffer
	artifact io.Writer
}

// captureConversation records the terminal feed alongside the durable session
// transcript while leaving recovery and Verdict policy to the caller.
func captureConversation(
	ctx context.Context,
	adapter harness.Adapter,
	start harnessStreamStarter,
	options conversationOptions,
	capture *conversationCapture,
) (harnessTranscript, error) {
	if capture == nil {
		capture = &conversationCapture{}
	}
	if capture.artifact == nil {
		capture.artifact = newPlainHarnessOutput(&capture.feed, options.mode)
	}
	options.artifact = capture.artifact
	result, err := runHarnessConversation(ctx, adapter, start, options)
	result.Feed = capture.feed.String()
	return result, err
}

func joinConversations(first, next harnessTranscript) harnessTranscript {
	return harnessTranscript{
		Feed:        appendTranscriptString(first.Feed, next.Feed),
		Transcript:  appendTranscriptString(first.Transcript, next.Transcript),
		FailureTail: appendTranscriptString(first.FailureTail, next.FailureTail),
		SessionIDs:  append(append([]string(nil), first.SessionIDs...), next.SessionIDs...),
	}
}

func appendTranscriptString(first, next string) string {
	// Keep both turns so the parser's last-block rule can select a corrected verdict.
	if first != "" && next != "" && !strings.HasSuffix(first, "\n") {
		first += "\n"
	}
	return first + next
}

type subagentReportWording struct {
	paths  string
	inline string
}

func formatSubagentReports(prompt string, reports []harness.SubagentReport, wording subagentReportWording) string {
	if len(reports) == 0 {
		return prompt
	}

	var formatted strings.Builder
	formatted.WriteString(prompt)
	if shouldUseSubagentReportPaths(reports) {
		if !strings.HasSuffix(prompt, "\n") {
			formatted.WriteByte('\n')
		}
		fmt.Fprintf(&formatted, "%s\n", wording.paths)
		for _, report := range reports {
			fmt.Fprintf(&formatted, "- %s\n", report.Path)
		}
		return formatted.String()
	}

	if !strings.HasSuffix(prompt, "\n") {
		formatted.WriteByte('\n')
	}
	formatted.WriteString("Finished subagent reports:\n")
	for index, report := range reports {
		fmt.Fprintf(&formatted, "\n--- Report %d (%s) ---\n%s\n", index+1, report.Path, report.Text)
	}
	fmt.Fprintf(&formatted, "%s", wording.inline)
	return formatted.String()
}

func shouldUseSubagentReportPaths(reports []harness.SubagentReport) bool {
	var reportBytes int
	for _, report := range reports {
		reportBytes += len(report.Text)
		if report.TooLarge || report.Text == "" {
			return true
		}
	}
	return reportBytes > harness.StalledSessionReportTextLimit
}
