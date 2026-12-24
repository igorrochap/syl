package orchestration

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/igorrochap/syl/internal/config"
)

var errHandoffDocumentInspection = errors.New("handoff document inspection failed")

// iterationHandoff describes the implementer session that ends at an
// iteration boundary and hands its context to a fresh session.
type iterationHandoff struct {
	iteration int
	sessionID string
	usageTurn int
	mode      HarnessOutputMode
}

// rollsOverAtBoundary reports whether the implementer rolls over after this
// iteration. With loop.rollover = "off" the next iteration resumes the same
// session: Codex caches resumed history, so a fresh session's cold start costs
// more than it saves (ADR 0008). The last iteration has no next one to seed.
func rollsOverAtBoundary(projectConfig config.Config, iteration int) bool {
	loop := projectConfig.Loop
	return loop.RolloverMode() == config.RolloverIterationBoundary && iteration < loop.MaxIterations
}

// rollOverImplementer runs the handoff turn at an iteration boundary (ADR
// 0008). It returns the session the next iteration resumes and the handoff
// document that seeds it; at most one of them is set. A failed or empty
// handoff turn is not a Run failure: the next iteration keeps the old session.
func (loop *implementLoop) rollOverImplementer(ctx context.Context, handoff iterationHandoff) (string, string, error) {
	handoffPath, err := prepareIterationHandoffPath(loop.recorder, loop.worktreeArtifactRoot, handoff.iteration)
	if err != nil {
		return "", "", err
	}
	if handoff.sessionID == "" {
		warnRolloverSkipped(loop.shared.output, handoff.iteration, handoffPath,
			"no implementer session to resume", "starts a fresh implementer session without a handoff document")
		return "", "", nil
	}
	written, err := loop.implementerTurn.handoff(ctx, handoff, handoffPath)
	if err != nil {
		if !isNonFatalHandoffError(ctx, err) {
			return "", "", err
		}
		warnRolloverResumes(loop.shared.output, handoff.iteration, handoffPath, err.Error())
		return handoff.sessionID, "", nil
	}
	if !written {
		warnRolloverResumes(loop.shared.output, handoff.iteration, handoffPath, "the handoff turn wrote no handoff document")
		return handoff.sessionID, "", nil
	}
	return "", handoffPath, nil
}

func isNonFatalHandoffError(ctx context.Context, err error) bool {
	return err != nil && ctx.Err() == nil && !errors.Is(err, errHandoffDocumentInspection)
}

func finishHandoffSpan(ctx context.Context, span *activitySpan, operationErr error, written bool) error {
	switch {
	case isNonFatalHandoffError(ctx, operationErr):
		return errors.Join(operationErr, span.finishWithOutcome(ctx, nil, activitySpanSkipped))
	case operationErr == nil && !written:
		return span.finishWithOutcome(ctx, nil, activitySpanNoHandoffWritten)
	default:
		return span.finish(ctx, operationErr)
	}
}

func warnRolloverResumes(output io.Writer, iteration int, handoffPath, reason string) {
	warnRolloverSkipped(output, iteration, handoffPath, reason, "resumes the same implementer session")
}

func warnRolloverSkipped(output io.Writer, iteration int, handoffPath, reason, consequence string) {
	_, _ = fmt.Fprintf(
		output,
		"syl: warning: iteration %d Rollover skipped (%s); expected handoff document at %s; iteration %d %s\n",
		iteration, reason, handoffPath, iteration+1, consequence,
	)
}
