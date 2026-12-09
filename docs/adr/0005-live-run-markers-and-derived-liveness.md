# Track live Runs with per-Run markers, and derive liveness instead of storing it

`syl ui` answers "what is running right now, across every Project?" from the
Live-run markers, without reading every Run record. Each Run therefore creates a
**Live-run marker** — one small pointer file in `<syl home>/active/` — when it
starts, and removes it when it ends. Starting a Recovery also removes the
marker of the Predecessor it names, since Recovery asserts that process is gone.
The marker only points at the Run; the Run's status, activity, and iteration
live solely in the Run's own run state file.
Whether a Run is actually alive is never stored anywhere: a Run whose recorded
status is still running but whose pid is gone is **Interrupted**, and that is
computed each time it is observed. Project health (missing, uninitialized,
invalid) is derived the same way.

## Why this shape and not the obvious one

The obvious design is a single `state.json` — globally, per Project, or both —
listing the running Projects and their current Runs, or a `running: true` flag
in the Project registry. Two properties of syl rule that out:

- **Many concurrent writers.** `--worktree` lets several `syl implement` Runs
  proceed in the same Project at once, and more run across Projects. A shared
  file would need a read-modify-write under a cross-platform file lock on every
  activity transition; without the lock, updates are silently lost. A marker
  has one Run owner; create/remove are atomic. Recovery may remove the exact
  marker of its Predecessor when it starts, without changing that Run record.
- **Crashes leave stale truth.** A `kill -9`'d Run never flips a flag or removes
  an entry, so any stored "running" must be re-validated against the pid anyway.
  Once that check exists, the stored bit is a second source of truth that can
  disagree with the first. Deriving liveness keeps the run state file the only
  source of truth; the marker is merely an index into it.

## Considered options

- **Scan all Run records and artifacts on each poll** — works (finished Runs
  are immutable and can be memoized), but cost grows with all history ever
  recorded rather than with what is live. Recovery links use a narrower,
  metadata-only index as described in Consequences.
- **Shared global/per-Project state file** — rejected for the reasons above.
- **Heartbeat timestamps** — rejected: needs a background writer and still
  misreads long Harness turns as stale.

## Consequences

Orphaned markers from crashed Runs persist until dismissed in the UI or a
Recovery starts for that Run. Dismissing or recovering deletes only the marker,
never the Run, which stays Interrupted in its Project's history. Runs recorded
before run state files existed have no marker and no status; they read as
completed when `summary.txt` exists and unknown otherwise.

Recovery relationships are the exception to marker-only discovery: Run metadata
is indexed once per Project view to derive `Recovered by` and to observe a
still-running Predecessor as Interrupted, even when its marker survives after a
Recovery ends. This reads metadata only, not each Run's artifacts or state; the
index is shared by all Runs in that view so the work grows linearly with the
number of Run records.
