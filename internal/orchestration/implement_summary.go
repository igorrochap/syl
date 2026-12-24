package orchestration

import (
	"fmt"

	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/ui"
	"github.com/igorrochap/syl/internal/verdict"
)

func formatImplementSummary(summary implementSummary) string {
	return runrecord.FormatSummary(runrecord.SummaryInput{
		Iterations: summary.iterations, Final: summary.final, Nits: summary.nits,
		DiffStat: summary.diffStat, WorktreePath: summary.worktreePath,
		ExhaustionReason: summary.exhaustionReason, NitBudgetOverrides: summary.nitBudgetOverrides, PullRequestURL: summary.pullRequestURL,
		PublicationNotice: summary.attachmentNotice, Publication: summary.publication,
	})
}

func toUIFindings(findings []verdict.Finding) []ui.Finding {
	converted := make([]ui.Finding, 0, len(findings))
	for _, finding := range findings {
		converted = append(converted, ui.Finding{Kind: string(finding.Kind), Location: finding.Location, Issue: finding.Issue})
	}
	return converted
}

func nitBudgetOverrideStrings(overrides []runrecord.NitBudgetOverride) []fmt.Stringer {
	lines := make([]fmt.Stringer, 0, len(overrides))
	for _, override := range overrides {
		lines = append(lines, override)
	}
	return lines
}
