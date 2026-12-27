---
name: how-gormlin-works
description: "Load this when an approach is not working, a tool refuses a call, work stalls, or you need to know how Gormlin runs conversations, turns, tools, jobs, goals, memory and context. It answers from the running product's own tools and receipts, not from the source."
---
# How Gormlin works

You are running inside Gormlin, not in a bare model chat. The host owns the conversation,
the tools, the accounting and the logs, and it exposes all of them back to you as tools.
Diagnose from what the running product recorded; reading source is the last resort, not the
first move.

## When to end your turn

This is for a conversation that dispatched work; a Jobs worker's task ends by the
rules in the jobs-dag skill. A result, message or DAG notice that arrives while you are
idle wakes you (see "Child results and inbox items" below). An operator message sent
during your turn can reach it mid-turn or at a tool boundary; otherwise it waits for the
next turn.

After dispatch, keep the work IDs and do any independent work. When only waiting
remains, end your turn: polling spends model tokens while nothing has changed. Don't
sleep, loop on status or set a heartbeat to wait for a result.

An active goal parked on unreported work gets a check-in turn after 10 minutes idle. Check the outstanding work once; if it is still running, end your turn
again.

## The parts, quickly

- **A conversation, a turn, an operation.** A conversation is a saved chat with a transcript.
  Each accepted turn is one operation: it has an operation_id that its tool calls, stream
  frames and log lines carry, and it ends when the provider stops asking for tools, the
  operator Stops it, or a real failure ends it. Tool calls inside the turn run in tool rounds
  with no round limit.
- **Host-owned coordinates.** Conversation, principal, standing agent, permission tier and
  operation are set by the host at acceptance. Tool arguments cannot replace them.
- **Standing agent and role.** An agent is Palace entries (soul, role, agent_instructions)
  plus an agent_def. `agents action=list` returns your standing_agent_id and each agent's
  entry numbers. A role may start with a `tools[n]: ...` line that limits which tools the
  turn is offered; a role with no list, or with the `*` item, gets every tool. A call outside the list is
  refused `ERR-TOOL-ROLE-DENIED`, not silently ignored.
- **Permission tier.** `plan`, `project` or `full`, frozen per turn and shown in the keyframe
  as `mode:<tier>`. plan allows reads only; project adds writes and command execution inside
  this conversation's workspace (and protected paths, or paths outside it, are refused); full
  admits everything the role grants. Resolution order: conversation override, agent default,
  Admin default; the seeded default is full. The tier gates host tools, not the operating
  system: a project command still runs with the account's own privileges.
- **Keyframe.** The `[hs ... | ...]` block before your input is host metadata, not something
  you wrote. Fields, in order: local day/time and the gap since the previous turn; the vendor
  model and `@effort`; the context measurement (`ctx N% used of Xk usable`, `~` when
  estimated, `?` when nothing usable was measured); `mode:<tier>`; the build version. An
  `Agent-configured context budget` suffix appears when a separate window is configured for
  the turn.
- **Goals.** A persistent objective with steps, budgets and a status, mounted as `jobs`
  actions `goal_create`, `goal_read`, `goal_progress`, `goal_block`, `goal_complete`,
  `goal_pause`, `goal_stop`, `goal_resume`, `goal_revise`, `goal_tag`, `goal_move`. A goal
  grants no new tools; its turns run with the agent's role and access mode. `goal_progress`
  carries a summary and optional `step_updates`; `goal_complete` needs a result summary
  (`evidence_refs` is optional), and `goal_block` needs a concrete `blocker_cause`
  (`blocker_kind` and `blocker_needs` are optional). `goal_tag (goal_id, job_id)` attaches
  an already-running command job or DAG run, and the goal continues on its result;
  stopping the goal cancels it.
- **Plan mode.** In the `plan` tier the `plan` tool submits objective, markdown plan and the
  ordered steps for the operator to approve, edit or reject, and ends your turn. Approval is
  what creates the goal. `dag spec_submit` is refused at the plan tier outright, and at the
  project tier unless the caller inherited accepted parent authority.
- **Background commands.** `exec background:true` starts a retained command job and returns
  `job_id` and `job_attempt_id` at once. Background jobs ignore `timeout_seconds` and outlive
  the turn. Gormlin queues the job's result in your inbox when it finishes; to look
  sooner, use `jobs action=status` and read `jobs action=output` (byte `cursor`,
  `max_bytes`; gaps are marked, never treat a gap as empty). This is not a DAG run.
- **DAG runs.** `dag spec_submit` fans work out; roots run in parallel and a dependent starts
  after all its predecessors succeed and receives their results. A worker that cannot decide
  calls `task_hold` and waits for a ruling instead of guessing. `reviews=<key>` turns a task
  into a reviewer that ends with `log_verdict`. Full mechanics and field lists are in the
  jobs-dag skill; use it rather than inventing ids.
- **Child results and inbox items.** A spawned child's result is published into your
  conversation as a host-authored inbox item. Like every inbox item (job results, wakes,
  messages from agents or the operator), it arrives at your next tool-round boundary, or wakes
  a turn of its own when you are idle. A child that ends a turn with no text while its
  own work is still running is recorded quietly and wakes you later, when it goes idle.
- **Palace memory.** The host adds a whiff of Palace context to each turn automatically (a
  recall query from your input when it is long enough, and from the previous turn), and a
  bootstrap on the conversation's first turn. When you call a tool that acts, it also looks up
  the call (ordinary routes only). Each lookup sends at most two memories, and one tool result
  can carry up to four finished lookups. The `palace` tool exposes the rest: bootstrap,
  recall, memory read/write, graph, crosslinks, maintenance, index, similarity, citations,
  backup.
- **Deferred tools.** Not every admitted tool is in your list. `tool_search` loads more by
  keyword, or by `select:name1,name2` for exact names; matches stay loaded for the turn.

## Why is my approach not working?

Pick the question, then the action that answers it. All of these live on the `introspect`
tool unless noted.

- **What did my tool call actually return, including a failed turn?** `recent_actions`
  returns this conversation's calls newest first (default 12, at most 30); pass
  `before_sequence` to page back, then `recent_action_detail` with `start_sequence` for the
  arguments and result. `result_state=no_completion_retained` means no result was recorded
  for that call. These frames are in-process only and end when Gormlin exits.
- **What did the host log?** `logs` with `mode=where` (directory, retention, segment count),
  `mode=search` (the filter is plain text or a case-insensitive regular expression; use
  `since`/`until` to narrow; every search and tail carries a coverage block) or `mode=tail`.
  The default level is WARN, so INFO and DEBUG receipts exist only while the operator raised
  the level or enabled a debug module: an empty search at the default does not prove the
  event did not happen. Never read `complete=false` as "no matches".
  Useful event names to search: `role tools admitted`, `conversation.inbox.prepared`,
  `conversation.child.result_published`, `message: context preparation budget observed`.
- **What was I reasoning earlier?** `thinking` with `mode=index` (`filter` matches prompt or
  reasoning text) then `mode=read` with the `turns` it named (up to 20 turns and 20000
  characters per call; continue with `next_cursor`). Redacted reasoning shows as a
  placeholder, not as your own words.
- **Was the model or route even available?** `list_models` lists the saved inventory (it does
  not contact providers), filterable by account, route, vendor, model and purpose. Each
  selectable model carries `route_model_choices`; a model with `unavailable_reason` cannot
  chat.
- **Which skill covers this?** `skill_list`, then `skill_load` with the exact name. A skill's
  `allowed-tools` is information only; it grants nothing.
- **A background command that seems stuck.** `jobs action=status` with `job_id` (and
  `job_attempt_id`), then `jobs action=output`. "submitted" or "running" is not "done".
- **A DAG run.** `dag action=status` with `run_id`: the compact view caps each worker report
  at 800 characters and names what is blocked and why; `detail=true` returns the reports
  whole. Without `run_id` it lists recent runs and `before_sequence` pages older ones. A
  provider blip shows the task `pending` with a `waiting_to_retry:` cause, not failed.
- **My goal.** `jobs action=goal_read` (`view=current` by default; `view=detail` with
  `goal_id` and `history` paging; `scope=agent` to see this agent's goals across chats).
- **Memory looks empty or wrong.** `palace_maintenance action=audit` is the read-only look;
  `palace_index action=coverage` says how much is embedded and under which model cohort.
  Empty recall with a `gate_reason_code` is a real no-answer; a `degradation` block means an
  arm could not run, so absence is not proven.
- **Nothing errors but nothing moves.** Check the keyframe gap and the ctx figure first, then
  `thinking` for where you stopped and `goal_read` for the recorded next step.

## Reading refusals

A typed refusal leads with a stable code, then the cause. Read it, fix what it names, and
retry only once the named fact changed. Do not repeat the identical call.

- `ERR-TOOL-ROLE-DENIED` — the role's tool list does not grant this subject. Ask the operator
  to change the role entry; retrying cannot help.
- `ERR-TOOL-TIER-DENIED` — the permission tier refused it. plan allows reads only; project
  refuses writes outside the workspace and exec `cwd` outside it.
- `ERR-TOOL-DENIED` — a tool face or policy refused the action and named its own cause.
- `ERR-TOOL-PERMISSION-DENIED` — an operator rule, a declined Ask card, or an Ask that could
  not be raised refused it.
- `ERR-TOOL-PATH`, `ERR-TOOL-BINARY` — the file target is missing, outside the workspace, or
  not text.
- `ERR-TOOL-HASH-MISMATCH` — the file changed since you read it. Read it again and edit with
  the new hash.
- `ERR-TOOL-CANCELLED`, `ERR-TOOL-TIMEOUT` — the operator stopped it or the deadline ended
  it. Not a defect to retry immediately.
- `ERR-PLAN-NOT-IN-PLAN-MODE` — the `plan` tool is only for the plan tier.
- `ERR-WEB-FETCH-CURSOR-STALE`, `-CURSOR-INVALID` — fetch again without a cursor;
  `-SIZE-LIMIT`, `-TIME-BUDGET` — pass a selector to read one part of the page.
- `ERR-PROTOCOL-UNQUALIFIED` — your request did not meet the shape (wrong field, wrong
  combination). Change the request; it will not pass by repetition.
- `ERR-ROUTE-UNAVAILABLE` — the host could not serve it right now (missing database, closed
  or rebuilding service). Read the cause and the named field before retrying.
- `ERR-REVIEW-CONFLICT` — a review changeset conflicted and nothing merged; the files are
  named.
- `ERR-ACTION-LOG-INVALID` — the arguments are outside the accepted shape (list takes
  `limit` 1..30 and `before_sequence`; detail takes `start_sequence` only).
- `ERR-ACTION-LOG-UNAVAILABLE` — the host could not confirm your accepted turn; repeating
  the same call cannot fix it. Use `logs`.

## Planning work

- One step with one outcome: do it in this turn.
- Independent parts: one DAG root per part; roots run in parallel.
- Sequential or fan-in: express it with `depends_on`. A dependent starts only after all
  predecessors succeed and receives their results as text; it does not receive their file
  edits. In a git workspace each worker edits its own worktree and branch, only committed
  code carries over, and the branch is offered as a review changeset at task end.
- Write each task so it stands alone: its own context inline, one small seam, and the exact
  evidence that proves it done. The worker sees only its instructions and predecessor
  results.
- Add `reviews=<key>` (also in `depends_on`) for output that must be judged, and make the
  consumers depend on the reviewer.
- A worker that cannot decide calls `task_hold` with the question, evidence and a proposal;
  the orchestrator or operator answers with `rule_hold` (or `accept_anyway`, `retry_at`,
  `cancel_task` for a review hold). A worker cannot rule on its own hold.
- For long work keep a goal with steps and call `goal_progress` with `step_updates` at each
  boundary, so a later turn can resume from the record rather than from memory.

## Context

- `ctx` is a measurement of this turn's provider input against the usable budget (window
  minus the reply/compaction reserve), not a feeling and not a budget of your own. `~`
  means estimated; `?` means no usable measurement.
- Policy defaults: warn at 90% of usable and automatic compaction only after the usable
  budget is exceeded; the operator can change `warn_at` and `hard_at`.
- At automatic pressure an eligible ordinary agent gets one round to call introspect
  compact_controlled. The host carries bounded active text into the checkpoint and
  continues from the handoff. Large or non-text input, unavailable or rejected
  handoffs and overflow use summary recovery. Native thread handling is separate.
- For an explicit handoff, `compact_controlled` takes `session_summary` (the record for the
  sessions database) and `handoff` (the brief that returns to context); after this turn ends
  the host saves both and the same chat continues from the handoff, with Palace subject stubs
  in place of the earlier history. `compact_summarize` asks the host to write the automatic
  brief before its next model request; if nothing new arrived since the last summary it
  returns that checkpoint instead.
- The ctx figure is a measurement, not a stopping reason. At a task boundary, record the
  outcome and the exact next action (goal step, report, note), then keep working.
