package orchestration

import (
	"context"
	"fmt"
	"strings"

	"github.com/igorrochap/syl/internal/usage"
)

func recordReviewSessions(recorder RunRecorder, iteration int, review ReviewExecution) (ReviewExecution, error) {
	if err := recorder.RecordSessions(iteration, reviewRole, review.SessionIDs); err != nil {
		return ReviewExecution{}, fmt.Errorf("record review sessions: %w", err)
	}
	return review, nil
}

func recordFailedImplementExecution(recorder RunRecorder, iteration int, execution implementExecution, turnErr error) error {
	if err := recordFailedImplementTurn(recorder, iteration, execution, turnErr); err != nil {
		return fmt.Errorf("%w; save partial implement artifacts: %v", turnErr, err)
	}
	return turnErr
}

func recordRoleUsage(recorder RunRecorder, entry usage.Entry) {
	_ = recorder.RecordUsage(entry)
}

func ensureHeadUnchanged(ctx context.Context, git GitRunner, branchPoint string) error {
	head, err := git.Run(ctx, "rev-parse", "HEAD")
	if err != nil {
		return fmt.Errorf("verify implementation did not commit: %w", err)
	}
	if strings.TrimSpace(head) != branchPoint {
		return fmt.Errorf("implementation changed HEAD; agents must leave changes uncommitted")
	}
	return nil
}
