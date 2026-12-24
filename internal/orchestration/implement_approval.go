package orchestration

import (
	"fmt"

	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/verdict"
)

func processApproval(projectConfig config.Config, runState *runStateTracker, iteration int, final verdict.Verdict) bool {
	if final.Status != verdict.Approve {
		return false
	}
	count := len(nitFindings(final))
	budget := projectConfig.Loop.NitBudget
	if count <= budget {
		return true
	}
	runState.recordNitBudgetOverride(iteration, count, budget)
	if iteration == projectConfig.Loop.MaxIterations {
		runState.setExhaustionReason(fmt.Sprintf("Nit budget exceeded (%d nits, budget %d) at iteration limit (%d)", count, budget, iteration))
	}
	return false
}

func nitFindings(review verdict.Verdict) []verdict.Finding {
	findings := make([]verdict.Finding, 0)
	for _, finding := range review.Findings {
		if finding.Kind == verdict.Nit {
			findings = append(findings, finding)
		}
	}
	return findings
}
