package orchestration

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/runrecord"
)

var errHandoffDocumentInspection = errors.New("handoff document inspection failed")

// iterationHandoff describes the implementer session that ends at an
// iteration boundary and hands its context to a fresh session.
type iterationHandoff struct {
	iteration      int
	sessionID      string
	usageStartedAt time.Time
	mode           HarnessOutputMode
}

// rollsOverAtBoundary reports whether the implementer rolls over after this
// iteration. With loop.rollover = "off" the next iteration resumes the same
// session: Codex caches resumed history, so a fresh session's cold start costs
// more than it saves (ADR 0008). The last iteration has no next one to seed.
func rollsOverAtBoundary(params implementIterationsParams, iteration int) bool {
	loop := params.projectConfig.Loop
	return loop.RolloverMode() == config.RolloverIterationBoundary && iteration < loop.MaxIterations
}

func rolloverSessionAnnotation(params implementIterationsParams, turn implementTurnParams) string {
	if !isFirstRolloverImplementerTurn(params, turn) {
		return ""
	}
	switch {
	case turn.rolloverSeedPath != "":
		return "fresh session, seeded from handoff"
	case turn.previousSession != "":
		return "resumed session"
	default:
		return ""
	}
}

func isFirstRolloverImplementerTurn(params implementIterationsParams, turn implementTurnParams) bool {
	return turn.gateAttemptFeedback == nil && params.recovery == nil && turn.iteration > 1 &&
		params.projectConfig.Loop.RolloverMode() == config.RolloverIterationBoundary
}

// rollOverImplementer runs the handoff turn at an iteration boundary (ADR
// 0008). It returns the session the next iteration resumes and the handoff
// document that seeds it; at most one of them is set. A failed or empty
// handoff turn is not a Run failure: the next iteration keeps the old session.
func rollOverImplementer(ctx context.Context, params implementIterationsParams, handoff iterationHandoff) (string, string, error) {
	handoffPath, err := prepareIterationHandoffPath(params, handoff.iteration)
	if err != nil {
		return "", "", err
	}
	if handoff.sessionID == "" {
		warnRolloverSkipped(params, handoff.iteration, handoffPath,
			"no implementer session to resume", "starts a fresh implementer session without a handoff document")
		return "", "", nil
	}
	written, err := runHandoffTurn(ctx, params, handoff, handoffPath)
	if err != nil {
		if !isNonFatalHandoffError(ctx, err) {
			return "", "", err
		}
		warnRolloverResumes(params, handoff.iteration, handoffPath, err.Error())
		return handoff.sessionID, "", nil
	}
	if !written {
		warnRolloverResumes(params, handoff.iteration, handoffPath, "the handoff turn wrote no handoff document")
		return handoff.sessionID, "", nil
	}
	return "", handoffPath, nil
}

func isNonFatalHandoffError(ctx context.Context, err error) bool {
	return err != nil && ctx.Err() == nil && !errors.Is(err, errHandoffDocumentInspection)
}

func runHandoffTurn(ctx context.Context, params implementIterationsParams, handoff iterationHandoff, handoffPath string) (bool, error) {
	turn := implementerHarnessTurn{
		iteration:      handoff.iteration,
		label:          fmt.Sprintf("%d/%d — writing handoff", handoff.iteration, params.projectConfig.Loop.MaxIterations),
		mode:           handoff.mode,
		request:        implementerRequest(params, composeHandoffTurnPrompt(handoffPath)),
		sessionID:      handoff.sessionID,
		sessionPolicy:  resumeImplementerSessionOnly,
		usageStartedAt: handoff.usageStartedAt,
	}
	written := false
	execution, operationErr := runImplementerActivityTurn(ctx, params, turn, runrecord.HandingOff,
		func(ctx context.Context, span *activitySpan, operationErr error) error {
			if operationErr == nil {
				written, operationErr = handoffExists(handoffPath)
			}
			return finishHandoffSpan(ctx, span, operationErr, written)
		},
	)
	if operationErr != nil {
		return false, operationErr
	}
	if err := params.recorder.RecordSessions(handoff.iteration, "implement", execution.SessionIDs); err != nil {
		return false, fmt.Errorf("record implement sessions: %w", err)
	}
	return written, nil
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

func warnRolloverResumes(params implementIterationsParams, iteration int, handoffPath, reason string) {
	warnRolloverSkipped(params, iteration, handoffPath, reason, "resumes the same implementer session")
}

func warnRolloverSkipped(params implementIterationsParams, iteration int, handoffPath, reason, consequence string) {
	_, _ = fmt.Fprintf(
		params.output,
		"syl: warning: iteration %d Rollover skipped (%s); expected handoff document at %s; iteration %d %s\n",
		iteration, reason, handoffPath, iteration+1, consequence,
	)
}
