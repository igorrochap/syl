# Recover broken Runs with a new Run linked to its Predecessor

A Run that ends mid-loop — a Harness crash recorded as failed, a cancel, or a
process that vanished (Interrupted, including a VM swapped out from under it) —
is picked up by `syl recover`, which starts a **new** Run (a Recovery) that names
the broken Run as its **Predecessor** and continues at the point the Predecessor
stopped, in the Predecessor's work root, with the working tree left as it was.
The Predecessor's Run record is never rewritten: its recorded status stays the
true outcome, and "recovered by" is derived by finding the Recovery that names it.
A chain of Recoveries shares one iteration numbering and one iteration budget, and
a Run is the Predecessor of at most one Recovery.

## Considered options

- **Reopen the broken Run in place** (flip its status back to running with a new
  pid/host) — one record per ticket attempt, but terminal statuses stop being
  final, which breaks ADR-0005's "finished Runs are immutable and can be
  memoized" and erases the fact that the Run failed.
- **New Run linked to its Predecessor** — chosen. History is split across Run
  records, which the UI stitches back into one story.

## Consequences

- A Predecessor still recorded as running is observed as Interrupted once a
  Recovery exists, so a Run abandoned on a vanished host (old hostname, so it
  would otherwise read as running remotely forever) stops looking alive.
- `recover` refuses a Predecessor that appears running for any reason unless
  `--force` asserts its process is gone.
- A crash never buys extra iterations. Recovery normally redoes the interrupted
  iteration rather than counting a new one. An interrupted Rollover handoff is
  the exception: as [ADR 0008](0008-rollover-at-every-iteration-boundary.md)
  specifies, Recovery treats the handoff as failed and starts iteration N+1,
  sharing the Predecessor's iteration budget.
