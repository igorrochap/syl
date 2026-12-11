# Codex JSONL recordings

`subagent-session.jsonl` is trimmed from a real `codex exec --json` session
using Codex CLI 0.177.1. The prompt asked Codex to spawn one sub-agent, wait
for it, and report the answer. The retained lines show the thread, the
`collab_tool_call` items for `spawn_agent` and `wait`, and turn completion.

Codex reports the child thread ID in the `spawn_agent` item's
`receiver_thread_ids`. In this recording the completed `wait` item has no
child IDs or agent states, so it does not establish that a child finished. The
decoder leaves that child open; orchestration closes it with its parent Role
span. Terminal per-agent states from a wait can close child spans earlier.
