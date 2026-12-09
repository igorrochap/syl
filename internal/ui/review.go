package ui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// ReviewVerdict is the structured verdict printed after a reviewer turn.
type ReviewVerdict struct {
	Status   string
	Summary  string
	Findings []Finding
}

// RunSummary is the final summary printed after an implement/review loop.
type RunSummary struct {
	Iterations         int
	RecoveryOf         string
	FinalVerdict       string
	Summary            string
	NitFindings        []Finding
	WorktreePath       string
	DiffStat           string
	PullRequestURL     string
	PublishNotice      string
	PublicationStatus  string
	NitBudgetOverrides []fmt.Stringer
}

// ReviewVerdict writes the machine-readable verdict shape while applying
// terminal styles to its semantic lines.
func (r *Renderer) ReviewVerdict(value ReviewVerdict) error {
	status := strings.TrimSpace(value.Status)
	if status == "" {
		status = "unknown"
	}
	lines := []outputLine{{text: "VERDICT: " + status, style: r.verdictStyle(status)}}
	lines = append(lines, outputLine{text: "SUMMARY: " + value.Summary, style: r.style.label})
	lines = append(lines, outputLine{text: "FINDINGS:", style: r.style.heading})
	lines = append(lines, reviewFindingLines(r, value.Findings)...)
	return r.writeReviewLines(lines)
}

// RunSummary writes the final implement loop summary through the renderer.
func (r *Renderer) RunSummary(value RunSummary) error {
	lines := []outputLine{
		{text: fmt.Sprintf("Iterations: %d", value.Iterations), style: r.style.heading},
		{text: "Final verdict: " + value.FinalVerdict, style: r.verdictStyle(value.FinalVerdict)},
		{text: "Summary: " + value.Summary, style: r.style.label},
	}
	lines = appendRecoverySummaryLine(lines, value.RecoveryOf, r.style.label)
	for _, override := range value.NitBudgetOverrides {
		lines = append(lines, outputLine{text: override.String(), style: r.style.label})
	}
	lines = append(lines, outputLine{text: "Nit findings:", style: r.style.heading})
	lines = append(lines, reviewFindingLines(r, value.NitFindings)...)
	if len(value.NitFindings) == 0 {
		lines[len(lines)-1] = outputLine{text: "- (none)", style: r.style.muted}
	}
	if value.PublicationStatus != "" {
		lines = append(lines, outputLine{text: "Publication: " + value.PublicationStatus, style: r.style.label})
	}
	if value.PullRequestURL != "" {
		lines = append(lines, outputLine{text: "Pull request: " + value.PullRequestURL, style: r.style.label})
	}
	if value.PublishNotice != "" {
		for _, line := range strings.Split(value.PublishNotice, "\n") {
			lines = append(lines, outputLine{text: line, style: r.style.muted})
		}
	}
	if value.WorktreePath != "" {
		lines = append(lines,
			outputLine{text: "Worktree: " + value.WorktreePath, style: r.style.label},
			outputLine{text: "Remove worktree: git worktree remove --force " + value.WorktreePath, style: r.style.label},
		)
	}
	lines = append(lines, outputLine{text: "Diff stat:", style: r.style.heading})
	diffStat := strings.TrimRight(value.DiffStat, " \t\r\n")
	if diffStat == "" {
		lines = append(lines, outputLine{text: "", style: r.style.label})
	} else {
		for _, line := range strings.Split(diffStat, "\n") {
			lines = append(lines, outputLine{text: line, style: r.style.label})
		}
	}
	return r.writeReviewLines(lines)
}

// RecoverCommand writes the command for continuing a broken implement Run.
func (r *Renderer) RecoverCommand(command string) error {
	return r.writeReviewLines([]outputLine{{
		text: "Recover with: " + command, style: r.style.label,
	}})
}

func appendRecoverySummaryLine(lines []outputLine, predecessor string, style lipgloss.Style) []outputLine {
	if predecessor == "" {
		return lines
	}
	return append(lines, outputLine{text: "Recovery of: " + predecessor, style: style})
}

func (r *Renderer) verdictStyle(status string) lipgloss.Style {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "approve":
		return r.style.positive
	case "revise":
		return r.style.negative
	default:
		return r.style.muted
	}
}

func (r *Renderer) writeReviewLines(lines []outputLine) error {
	if !rendererOutputAtLineStart(r.output) {
		if err := writeString(r.output, "\n"); err != nil {
			return err
		}
	}
	return r.writeUnwrappedLines(lines)
}

func (r *Renderer) writeUnwrappedLines(lines []outputLine) error {
	var builder strings.Builder
	for _, line := range lines {
		builder.WriteString(line.style.Render(line.text))
		builder.WriteByte('\n')
	}
	if err := writeString(r.output, builder.String()); err != nil {
		return err
	}
	if r.transcript != nil {
		var transcriptLines []outputLine
		for _, line := range lines {
			for _, physicalLine := range splitTerminalLine(line.text, r.caps.Width) {
				transcriptLines = append(transcriptLines, outputLine{text: physicalLine, style: line.style})
			}
		}
		r.transcript.record(transcriptLines)
	}
	return nil
}

func rendererOutputAtLineStart(output interface{}) bool {
	if output == nil {
		return true
	}
	if lineWriter, ok := output.(interface{ AtLineStart() bool }); ok {
		return lineWriter.AtLineStart()
	}
	if byteWriter, ok := output.(interface{ Bytes() []byte }); ok {
		return bytesAtLineStart(byteWriter.Bytes())
	}
	if stringWriter, ok := output.(interface{ String() string }); ok {
		return bytesAtLineStart([]byte(stringWriter.String()))
	}
	return true
}

func bytesAtLineStart(value []byte) bool {
	if len(value) == 0 {
		return true
	}
	last := value[len(value)-1]
	return last == '\n' || last == '\r'
}

func reviewFindingLines(renderer *Renderer, findings []Finding) []outputLine {
	if len(findings) == 0 {
		return []outputLine{{text: "- (none)", style: renderer.style.muted}}
	}
	lines := make([]outputLine, 0, len(findings))
	for _, finding := range findings {
		kind := strings.TrimSpace(finding.Kind)
		if kind == "" {
			kind = "finding"
		}
		lines = append(lines, outputLine{
			text:  fmt.Sprintf("- [%s] %s — %s", kind, finding.Location, finding.Issue),
			style: findingStyle(renderer, kind),
		})
	}
	return lines
}

func findingStyle(renderer *Renderer, kind string) lipgloss.Style {
	if strings.EqualFold(kind, "blocking") {
		return renderer.style.negative
	}
	return renderer.style.label
}
