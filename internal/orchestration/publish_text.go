package orchestration

import (
	"fmt"
	"strings"

	"github.com/igorrochap/syl/internal/verdict"
)

type publicationGateVerification struct {
	// Approved Runs reach publication only after a green Gate attempt.
	ran      bool
	feedback gateAttemptFeedback
}

type publicationVerification struct {
	gates               publicationGateVerification
	evidence            string
	evidenceRecorded    bool
	evidenceUnavailable bool
}

func parseCommitgenPullRequest(output string) (string, string, bool) {
	lines := strings.Split(normalizeLineEndings(output), "\n")
	for index, line := range lines {
		title := strings.TrimSpace(line)
		if title == "" {
			continue
		}
		for _, prefix := range []string{"Title:", "Titulo:", "Título:"} {
			if strings.HasPrefix(title, prefix) {
				title = strings.TrimSpace(strings.TrimPrefix(title, prefix))
				break
			}
		}
		if title == "" {
			return "", "", false
		}
		return title, strings.TrimSpace(strings.Join(lines[index+1:], "\n")), true
	}
	return "", "", false
}

func ensureClosingReference(description string, ticketNumber int) string {
	reference := fmt.Sprintf("Closes #%d", ticketNumber)
	first := closingReferenceIndex(description, reference, 0)
	if first < 0 {
		if description == "" {
			return reference
		}
		return description + "\n\n" + reference
	}
	suffix := description[first+len(reference):]
	var clean strings.Builder
	clean.WriteString(description[:first+len(reference)])
	position := 0
	for {
		duplicate := closingReferenceIndex(suffix, reference, position)
		if duplicate < 0 {
			clean.WriteString(suffix[position:])
			return strings.TrimSpace(clean.String())
		}
		clean.WriteString(suffix[position:duplicate])
		position = duplicate + len(reference)
	}
}

func closingReferenceIndex(description, reference string, start int) int {
	for start < len(description) {
		match := strings.Index(description[start:], reference)
		if match < 0 {
			return -1
		}
		index := start + match
		after := index + len(reference)
		if after == len(description) || description[after] < '0' || description[after] > '9' {
			return index
		}
		start = after
	}
	return -1
}

func insertNitFindingsInVerification(description string, nits []verdict.Finding) string {
	if len(nits) == 0 {
		return strings.TrimSpace(description)
	}
	description = strings.TrimSpace(description)
	end, found := verificationSectionEnd(description)
	if !found {
		return appendNitFindingsAtEnd(description, nits)
	}
	prefix := strings.TrimSpace(description[:end])
	suffix := strings.TrimSpace(description[end:])
	body := prefix + "\n\n" + renderNitFindings(nits)
	if suffix != "" {
		body += "\n\n" + suffix
	}
	return body
}

func appendNitFindingsAtEnd(description string, nits []verdict.Finding) string {
	findings := renderNitFindings(nits)
	if description == "" {
		return findings
	}
	return description + "\n\n" + findings
}

func renderNitFindings(nits []verdict.Finding) string {
	var findings strings.Builder
	findings.WriteString("### Non-blocking findings (accepted)\n\n")
	for index, finding := range nits {
		if index > 0 {
			findings.WriteByte('\n')
		}
		if strings.TrimSpace(finding.Location) == "" {
			fmt.Fprintf(&findings, "- %s", finding.Issue)
			continue
		}
		fmt.Fprintf(&findings, "- `%s` — %s", finding.Location, finding.Issue)
	}
	return findings.String()
}

func appendVerificationSection(description string, verification publicationVerification) string {
	description = strings.TrimSpace(description)
	section := verificationSectionContents(verification)
	if description == "" {
		return "## Verification\n\n" + section
	}
	end, found := verificationSectionEnd(description)
	if !found {
		return description + "\n\n## Verification\n\n" + section
	}
	prefix := strings.TrimSpace(description[:end])
	suffix := strings.TrimSpace(description[end:])
	description = prefix + "\n\n" + section
	if suffix != "" {
		description += "\n\n" + suffix
	}
	return description
}

func verificationSectionContents(verification publicationVerification) string {
	var section strings.Builder
	writeGateVerification(&section, verification.gates)
	writeEvidenceVerification(&section, verification)
	return strings.TrimSpace(section.String())
}

func verificationSectionEnd(description string) (int, bool) {
	lines := strings.SplitAfter(description, "\n")
	offset := 0
	sectionStart := -1
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		level, heading := verificationMarkdownHeading(trimmed)
		if isInitialVerificationHeading(level, heading, sectionStart) {
			sectionStart = offset + len(line)
		} else if isVerificationSectionBoundary(level, heading, sectionStart) {
			return offset, true
		}
		offset += len(line)
	}
	if sectionStart < 0 {
		return 0, false
	}
	return len(description), true
}

func isInitialVerificationHeading(level int, heading string, sectionStart int) bool {
	return sectionStart < 0 && level == 2 && heading != "" && strings.EqualFold(heading, "Verification")
}

func isVerificationSectionBoundary(level int, heading string, sectionStart int) bool {
	return sectionStart >= 0 && heading != "" && level <= 2
}

func verificationMarkdownHeading(line string) (int, string) {
	trimmed := strings.TrimSpace(line)
	level := 0
	for level < len(trimmed) && trimmed[level] == '#' {
		level++
	}
	if level == 0 || level > 6 || (len(trimmed) > level && trimmed[level] != ' ') {
		return 0, ""
	}
	heading := strings.TrimSpace(trimmed[level:])
	heading = strings.TrimSpace(strings.TrimRight(heading, "#"))
	return level, heading
}

func writeGateVerification(section *strings.Builder, verification publicationGateVerification) {
	if !verification.ran {
		section.WriteString("Gates: none (no Gate ran).\n\n")
		return
	}
	results := verification.feedback.results
	if !verification.feedback.resultsAvailable || len(results) == 0 {
		section.WriteString("Gate: overall PASS (per-Gate results unavailable).\n\n")
		return
	}
	section.WriteString("Gates:\n")
	for _, result := range results {
		fmt.Fprintf(section, "- %s: %s\n", result.Name, result.Result)
	}
	section.WriteByte('\n')
}

func writeEvidenceVerification(section *strings.Builder, verification publicationVerification) {
	if verification.evidenceUnavailable {
		section.WriteString("Evidence: unavailable (evidence.md could not be read).\n")
		return
	}
	if !verification.evidenceRecorded {
		section.WriteString("Evidence: none (no evidence.md was recorded).\n")
		return
	}
	fmt.Fprintf(section, "Evidence summary:\n\n%s\n", verification.evidence)
}

func pullRequestBody(ticketNumber int, summary implementSummary) string {
	body := fmt.Sprintf("Closes #%d\n\n%s", ticketNumber, summary.final.Summary)
	body = ensureClosingReference(body, ticketNumber)
	body = appendVerificationSection(body, summary.verification)
	return insertNitFindingsInVerification(body, summary.nits)
}
