# Roll over the implementer at every iteration boundary

Supersedes the agent-driven Rollover trigger of [ADR 0004](0004-implementer-session-rollover.md).

**Status: opt-in.** The Rollover runs only when `.syl/config.toml` sets
`loop.rollover = "iteration-boundary"`. The default, `loop.rollover = "off"`,
keeps the behaviour from before this ADR: each iteration resumes the last
implementer session of the previous iteration, and no handoff turn runs. See
[Why the Rollover is opt-in](#why-the-rollover-is-opt-in).

When the loop continues from iteration N to iteration N+1 — a revise Verdict, or
an approve Verdict whose nits exceed the nit budget, with iterations remaining —
syl resumes the last implementer session of iteration N for one **handoff turn**.
The handoff turn's prompt is `/handoff <path>` with the iteration handoff path
(`handoff-<N>.md`) and asks for nothing else: no code changes, no Gates, no
Evidence. Iteration N+1 then starts a fresh implementer session seeded from the
handoff document. No implementer turn judges its own remaining context.

## Why this shape and not the obvious one

ADR 0004 let the implementer decide when to roll over, on the grounds that it
knows its own context state. In practice the trigger never fired: no Run in any
project wrote a handoff document. The implementer session grew across every
iteration — one measured Codex Run went from 19k to 220k context tokens over five
iterations — and each model request re-sends the whole session history, which
counts against subscription usage limits even when cached. Most of that history
is stale tool output; what the next iteration needs is small: the working tree,
the decisions, and the reviewer findings.

The iteration boundary is the natural cut. The reviewer has just summarised what
is left to do as findings, and the next turn is a `/fix-review` pass that does not
need the old exploration verbatim.

## Considered options

- **Keep the agent-driven trigger.** Rejected: it does not fire.
- **A numeric syl-side backstop** (model→context-window table and an occupancy
  threshold, #174). Rejected: it would only ever force a Rollover at the next
  iteration boundary, and this decision always rolls over there, so the table and
  threshold buy nothing.
- **Roll over between Gate attempt turns too.** Rejected: a red Gate is almost
  always caused by the change the implementer just made; the session that made it
  is best placed to fix it, and Gate attempt turns are short. Gate attempt turns
  always resume the previous turn's session, and syl no longer allocates
  per-Gate-attempt handoff paths. Run records from earlier versions that contain
  `handoff-<N>-gate-<M>.md` documents still read cleanly.
- **Have a fresh session write the handoff.** Rejected: only the session that did
  the work holds the decisions worth handing off, so the handoff turn never falls
  back to a fresh session.

## Key decisions

- **No handoff turn when the loop ends**: approve within the nit budget, the last
  allowed iteration, an exhausted Gate attempt limit, a failed or cancelled Run.
- **A failed or empty handoff turn is not a Run failure.** syl prints a warning
  that names the iteration and the expected path, and iteration N+1 resumes the
  session of iteration N — the pre-Rollover behaviour.
- **An interrupted handoff turn is recovered as a failed handoff.** `syl recover`
  starts iteration N+1 at implementing, carries the findings from iteration N,
  and resumes iteration N's implementer session without running the handoff turn
  again. Any partial handoff document is ignored. Recovery requires the
  Predecessor to have a recorded implementer session, following the existing
  `syl recover` rule for an iteration that needs an implementer session. See
  ADR 0010 for the shared iteration budget and recovery position.
- **No session to resume.** If iteration N reported no implementer session,
  there is nothing to hand off: syl prints the same warning and iteration N+1
  starts a fresh session without a seed, with the same prompt a failed
  resume falls back to.
- **Gate attempt turns and the handoff turn are resume-only.** They never fall
  back to a fresh session; if the session cannot be resumed, the Gate attempt
  turn fails the Run, and the handoff turn skips the Rollover with a warning.
- **syl does not run the Gates after the handoff turn**; it changes no code.
- **Usage**: the handoff turn's tokens belong to iteration N's implementer usage
  entry. Iteration N+1's entry counts only its fresh session.
- Applies to every implementer Harness (Codex and Claude). The reviewer does not
  roll over.

## Why the Rollover is opt-in

The Rollover works as described, but with Codex it does not save usage. Codex
caches the resumed session history, so resending it is cheap. A fresh session
pays a cold start instead: it reads the skills, `CONTEXT.md`, the spec, and the
code again.

Measured parkpulse Runs show the cost. Without the Rollover, iteration 2 used a
median of about 0.4 times the input of iteration 1. With the Rollover, iteration
2 used 0.62, 0.85, and 0.76 times the input of iteration 1. Three Runs with the
Rollover used 14%, 13%, and 17% of the Codex 5-hour usage window.

So `loop.rollover` defaults to `"off"`:

- `"off"`: no handoff turn, no `handoff-<N>.md`, and no Rollover seed in the
  implementer prompt. Each iteration resumes the last implementer session of the
  previous iteration; a failed resume falls back to a fresh session as the
  implementer turn always has.
- `"iteration-boundary"`: the behaviour this ADR describes, including the
  warnings for a failed or empty handoff turn.

The value is a string, not a boolean, so a later mode can roll over only when
the session context is large. Gate attempt turns resume the previous turn's
session in both modes. The agent-driven `/handoff` trigger of ADR 0004 stays
removed. Each Run records its mode in `metadata.txt` (`Rollover: off`).
