# The Board, Jobs and runs

This page covers everything Gormlin is doing besides the conversation in front of you: background commands, helper agents, multi-task runs, heartbeats and goals. You watch it on the Board, dig into it on the Jobs tab, and answer its questions when it needs you. Goals have their own page: [Goals](goals.md).

## What a job is

A job is a piece of work Gormlin keeps a record of, so it survives closing the app. Each job is one file, `jobs/<kind>/<id>.json`, in the `jobs` folder of Gormlin's data folder, with one folder per kind of job (`command`, `child`, `dag`, `goal`, ...). A command job's output sits beside it as `jobs/command/<id>.log`, and a run's review changesets as `jobs/dag/<run id>.review`. A change an agent proposes from a conversation has no run and is kept in `reviews/<id>.json`. Archived jobs move, with their side files, into `jobs/archive/<kind>/<YYYY-MM>/`, the month of the job's last change, or the archive month when its last change is unknown (for example `jobs/archive/child/2026-11/`); jobs archived before month folders existed are filed into their month in the background the next time Gormlin starts (log line `jobs archive filed by month`) and are read where they are until then. A finished command job is not archived: its result is already in its conversation, so the storage cleanup deletes it, with its output log, a day after it finished (the age is a setting; see [Admin: Storage](admin-storage.md)). A data folder from before the kind folders is sorted into them once, the first time this version starts (the log says how many files of each kind it moved).

There are four kinds of job file:

| Kind | What it is |
|---|---|
| Command job | A shell command an agent started in the background. |
| Job run | A set of tasks with dependencies between them (a DAG), each task done by an agent. Agents create runs; you can also create one by hand in Admin. |
| Goal | A standing objective an agent keeps working toward. See [Goals](goals.md). |
| Child agent | One assignment given to a helper agent. |

A job file records one of these states: `running`, `held`, `done`, `failed`, `cancelled`, `interrupted`. If Gormlin quits while a child agent's job is running or held, it comes back marked `interrupted` with the cause "Gormlin stopped while this job was running." Command jobs, runs and goals settle their own interruption when Gormlin starts again.

You cannot archive or delete a job that is still `running` or `held`. The host refuses with "job ... is still running; stop it before it can be archived." Stop it first.

## Where to look

The stage tabs along the top are, in order, **Board**, **Browser**, **Jobs** and **Admin**. Chat stays beside them in the wide layout.

- **Board**: what is working now, what is waiting on you, what finished lately.
- **Jobs**: one run at a time, with its task graph, task details, results and cost.
- **Admin, Runs & worker controls**: the raw views. It has the worker holds list, the **Job runs** panel (where **Create job run** lives), stop diagnostics <!-- docs-check: could not find a "Stop diagnostics" control in code (searched frontend/src/admin, frontend/src/dag and frontend/src/jobs; the name appears only in the Admin search index) --> and the **Command jobs** panel.

When something needs your answer, an alerts badge on the Board tab shows it even from Chat, and a banner reads "N rulings waiting" with a **Rule on it** button. The button takes you to the first waiting hold.

### Row menus

Right-click a row on the Board or in Jobs (an agent, a run, a task or graph node, a hold or ceiling ruling, a recent or archived job, and a command job in Admin) for a menu of what you can do with that row right now: open it or its conversation, the Stop, Archive, Delete or ruling its own buttons offer, and copy its ID. An action that does not apply in the row's current state is left out rather than greyed, and a destructive one (Stop, Cancel, Delete…) is last and in red; Delete still asks you to confirm. From the keyboard, put focus anywhere in the row and press **Shift+F10** or the context-menu key; the arrow keys move, **Enter** chooses, and **Escape** closes the menu and puts you back where you were. Where a row's name does nothing else, the name itself opens the menu. Right-clicking a link, a saved result, selected text or a text box in a row still opens the usual Copy menu.

## The Board

The Board reads top to bottom.

### Summary cards

Two cards sit at the top, under the label "Overall status".

- **Needs your ruling**: held runs plus parked policy ceilings waiting on you. It is highlighted when the count is above zero, and reads "—" until the host has reported.
- **Failed recently**: failed rows in Recent jobs. A command an agent ran as a tool step is left out, because that agent got the failure back and may fix and rerun it.

How many things are running and today's spend are not repeated here: the top bar's running chip and the usage strip already report them.

### Needs your ruling

This section opens when something is waiting and disappears when nothing is. Its heading is **NEEDS YOUR RULING** with a count. It can contain three kinds of card:

- **Worker hold** cards, a question an agent in a run asked you. See [Holds](#holds).
- **Stuck run** cards, a held run with no worker question. A run that a restart cut off is not one of them: it is in Recent jobs with a **Retry**. See [Stuck runs](#stuck-runs).
- Policy ceiling cards, headed "A policy ceiling is waiting for your decision." with the buttons **Raise the ceiling**, **Send once** and **Cancel**. These are covered with the other limits in [Admin](admin.md).

Beneath the cards, **Show settled history** reveals holds that are already answered, and **More holds** and **First holds** page through them.

### Active agents

If one of the sources behind these lists (command jobs, goals, child agents, heartbeats) cannot be read, a line above **Active agents** names the source and the cause, for example `Child agents: Spawned worker roster could not be read: conversation "…" not found`. The other sources still show, and the line goes away at the next read that succeeds. Right after Gormlin starts, the child agents can take longer than a few seconds to load; the Board then says "Child agents are still loading after startup" instead of showing an error, keeps whatever it already shows, and fills in by itself when they are ready.

The heading is **Active agents** with a count, and the empty text is "Nothing is working right now." Each row is one live piece of work, with these columns: agent, state, current task, progress, elapsed, and buttons. A small label under the name says what the row is:

| Label | What it is |
|---|---|
| Main | The main conversation, mid-turn. |
| Tab | Another conversation, mid-turn. |
| Child agent | A helper agent. |
| Job worker | An agent working one task of a run. |
| Job run | A whole run. |
| Command job | A background command. |
| Heartbeat | A scheduled wake-up. |
| Goal | A goal that is not completed or stopped. |

The state word is one of `running`, `pending`, `holding`, `completed`, `failed`, `cancelled` or `interrupted`, sometimes with a plain note beside it: "starting", "queued", "waiting for you", "stopping", or for a conversation waiting on its provider "waiting on provider cooldown" or "waiting on account pace".

Buttons on a row:

- **Open tab** opens the conversation behind the row. It is greyed out, with the reason on hover, when the host did not report one.
- **Stop** asks the host to stop that exact piece of work (a conversation turn, a helper, a whole run, a command, a goal). It reads "Stopping…" while the request is in flight. Stop is never greyed out because a read failed, a refresh is pending or a Stop was already sent: it is offered whenever the work is still going, it acts at once, and pressing it again is fine. A repeat says so in plain words ("Already stopping", "Already stopped"). If a row cannot be stopped because the work is over, the reason shows under the row: "This worker is not running.", "This run has finished." and so on.
- **Pause** and **Resume** appear on goal rows only. See [Goals](goals.md).

Clicking a run's name opens its detail underneath the lists (see [Run detail](#run-detail-on-the-board)).

### Recent jobs

The heading is **Recent jobs** with a count and the empty text is "No finished jobs or runs yet." It lists the 20 most recently finished rows. **Show more** at the bottom adds the next 20 older rows below the ones already shown, so the list stays where you were reading; when the Board has shown everything it read, it asks Gormlin for older command jobs, 100 at a time. When there is nothing older it reads "No older runs". **Failed recently** counts only the newest 20. Rows backed by a job file add two buttons:

- **Archive** moves the job out of this list into the archive. Nothing is lost.
- **Delete** asks "Delete <name> and its log for good?" with **Delete for good** and **Keep**. Any finished job deletes, including one a goal used: the goal keeps its own record and lists the job by id. Only a job that is still running or held is refused; stop it first.

A job worker has no file of its own, so its Archive and Delete are greyed out with the note "A job worker has no job file of its own; archive or delete its run instead."

### Archived jobs

**Show archived jobs** reads the archive when you open it and shows "Nothing is archived." if it is empty. The rows are grouped by month, newest month first: the month of each job's last change, the same month as its folder on disk. Each archived row says when it was last updated and when it was archived, and has **Unarchive**, which returns it to Recent jobs, and **Delete** with the same **Delete for good** confirmation. Each month's heading has **Delete this month**: it asks once, then deletes the month's archived child jobs, DAG runs, and goal jobs one by one through each job's own Delete (a job that cannot be deleted, for example one still running, is kept), and says how many it deleted and names any it kept, with the reason. A long archive shows the newest rows with **Load more archived jobs** under them, and each month's heading says how much of that month is drawn, for example "12 shown". The open list reads the archive again when you come back to the window and when you press **Refresh**; if the archive changed while you were loading more rows, the list starts again from the top. You may also delete archived job files, or a whole month folder such as `jobs/archive/child/2026-11/`, by hand: the list simply stops showing them, with no warning, files a job leaves behind appear under leftover files with **Delete leftover files**, and the storage sweep removes a leftover `.archived` or `.restored` stamp by itself.

If an [upgrade](install.md#upgrading-a-jobs-profile) finds loose files without a job, it saves them in `.leftovers/` outside the job kinds. These files, including any action history and stamps, stay until you remove them. Under **Files left by incomplete job deletion**, check the ID and paths, then choose **Delete leftover files** and **Delete these files for good** to remove the group.

### Run detail on the Board

Choose a run (click its name, or use the **Selected run** menu) and **Run detail** opens with:

- the run title under a label for its state (**ACTIVE JOB** while it runs), a progress bar and the count, for example `3/5`, plus a tally of **Active**, **Held**, **Failed**, **Cancelled** and **Interrupted** tasks that are not zero;
- **Stop all** (see [Stopping](#stopping-and-cancelling)); **Newest runs** and **Older runs** to page through runs;
- **Run history**, a folded section with when the run was created, the transitions it logged and any artifact command that failed;
- **Agents**, one lane per agent with columns AGENT, STATE, CURRENT TASK, PROGRESS and ELAPSED. **Restore dismissed lanes (N)** brings back lanes you dismissed, and **View all tasks in Jobs** jumps to the Jobs tab.

## Job runs

A run is a list of tasks. Each task has a key, a title, instructions, an agent, a model, and the keys of the tasks it depends on. A task starts only when everything it depends on has finished. A task can also be marked as reviewing another task, which is covered in [Reviewer verdicts](#reviewer-verdicts-and-escalation).

If Gormlin cannot confirm that a run you created by hand was saved, Admin says "Run creation was not confirmed. Send it again" and offers **Send again**. It is the same request with the same command id, and the host recognizes that id, so sending it again cannot create the run twice. Nothing is held for you to reconcile.

### Run and task states

A run shows one of: Pending, Running, Complete, Failed, Canceled, `held` or `interrupted`. A task shows `pending`, `ready`, `running`, `held`, `completed`, `failed`, `cancelled` or `interrupted`. When a task's reason adds something, it shows under the task as "Reason: ...".

A task ends when its worker says it is finished, not when one of its turns ends. If a turn ends before that, Gormlin starts another turn in the same worker conversation and tells the worker its task is still open; that message reads **Automated work**, not **You**. If you typed something to the worker in the meantime, your message starts the next turn instead. An answer to a worker's question that came after its turn had ended goes with your message. The task stays `running` throughout, and its state shows the turn it is on: "turn 2", or "turn 2 of 5" when the task has a turn limit (`max_turns`, set by the agent that submits the run). Cancel, Stop and a paused goal prevent the next turn. Once the worker has said it is finished, the task is completed however its last message ends, also when you stop that message.

An agent that manages a run can correct a worker while it works. The worker reads the correction at once. If it is waiting on a command, the command goes on in the background and the worker reads the correction in the same turn. If it is writing, or waiting on something that cannot go to the background, its turn is cut and the task goes on: the next turn of the same attempt starts with the correction, and what the cut turn did stays in the worker's conversation. The correction box under a worker's controls does the same. If that turn had not sent its request to the model yet, for example because it waited for a rate limit, the next turn starts with everything it had been given (the brief, an earlier correction, what you typed) and then the correction. A question the worker was holding for (see [Holds](#holds)) is withdrawn without an answer. A correction that comes after the task has ended is refused, says so, and starts no turn. Your own **Stop** and **Send now** in a worker's conversation do more: they end the attempt as `cancelled`, and what you sent with **Send now** is answered in that conversation outside the task.

An attempt that uses all its turns, or has three turns in a row without a successful tool call, fails: "Not finished: it used all its turns without completing the task" or "Not finished: three turns in a row without a successful tool call". Its worktree, commits and conversation are kept, tasks that depend on it do not start, and you can retry it.

### The Jobs tab

The left column is **Job run list** with the filters **All**, **Running**, **Holds** and **Failed**, each with a count. Runs are grouped under **Active**, **Today** and **Earlier**. Choose one to see:

- the run header: title, state, "started 12m ago", **Stop DAG**, and a task tally (`running`, `completed`, `holding`, `failed`, `pending`, plus `cancelled` and `interrupted` when not zero);
- **Graph** and **Table** buttons. The graph shows the dependency arrows between tasks; on a narrower window the Table is the default and **Open graph full screen** opens the graph in a window of its own. The table has the columns Task, Agent, State, Result and Elapsed;
- the selected task's details;
- **ARTIFACTS**, the files the run produced, grouped under UNCOMMITTED IN YOUR WORKING TREE ("needs a decision before this DAG lands"), COMMITTED THIS RUN (its note reads "already landed — nothing to decide", and is left off while a file in it has not landed), OUTSIDE THE REPO, and LOGS & TRANSCRIPTS. A file a worker attaches to the run is copied when it is attached, so it can be opened after the worker's worktree is gone; one that git ignores is listed under OUTSIDE THE REPO. A worktree in which nothing changed is removed when its task ends, with the files git ignores in it. LOGS & TRANSCRIPTS also lists each transition log published with **Export transition log**, as `transition-log-r<revision>-<id>.json`, and the TRANSITION LOG EXPORT panel shows the latest one, also after a restart. **Diff** and **Open** work per file, and **Review as one change** reviews all the run's uncommitted changes together. When part of the list could not be read, the panel draws no warning of its own: the shortfall is recorded once in the app log (event `jobs.artifacts.partial_read`) and the list is read again on its own, while a group with nothing to show is not drawn at all.

Opening a task in the table expands it with **Rule on it** (when it has an open hold), **Open tab** (its helper's conversation) and **Copy log path**.

### Task details

Selecting a task shows its key, **Depends on**, **Reviews** (for a reviewer task), the instructions, and then:

- **Cancel task** sends a cancel request at once while the attempt is pending, ready, running or held, or while a Retry is queued. It stays available after a cancel or a run Stop was already requested (a repeat answers "Already stopping"). Wording is deliberate: the request is not the same as the attempt being cancelled; the attempt's own outcome decides.
- **Start fresh retry** queues a new attempt of the same task after a failure or cancellation. You can cancel the queued retry while it prepares. For an interrupted attempt, **Retry interrupted attempt** accepts that the previous attempt's outcome is unknown.
- **Rule on it** appears when the task has an open hold and takes you to the Board.
- Click **Retry as new task** after an attempt was abandoned locally. The previous outcome is unknown, and retrying may repeat external effects.

Under the buttons are **Cost & coverage** (see [Usage per job](#usage-per-job)), worker controls for a live attempt, and **Attempts, results, and dependency evidence (N)**. Each attempt lists its state, its turn, child conversation (**Open child conversation**), worktree and changeset, **Worker reports** (kinds "Completed" and "Suggested next") and its results. A result reading "Turn 1 ended; the task went on" is a turn after which the task continued.

## Holds

A hold is a worker stopping to ask you something. The task goes to `held` and a card appears under **NEEDS YOUR RULING** titled "Worker hold: <the question>". The run remains running while another task is running; it is held when its remaining work is held.

A card shows the question, the evidence the worker gave, and **Show the order** (the task's original instructions). If the worker cannot receive your answer it says "Worker unavailable". Your choices:

- **Reply & release** sends your reply text (up to 8192 bytes) to the worker and releases the hold. In the box, "Reply to worker", Ctrl+Enter does the same.
- **Approve as proposed** accepts the resolution the worker proposed, shown under **Proposed resolution**. If the worker stored none, the card says "No proposed resolution is stored; approval unavailable."
- **Cancel task** cancels the held task.

Each card's status line tells you where it stands: "Waiting for your decision.", "Ruling recorded.", "Ruling delivered to worker.", "Cancel requested; waiting for the outcome.", or the worker's own end ("Worker completed." / "Worker failed." / "Worker cancelled." / "Worker interrupted."). If the host does not answer a ruling, the card keeps your exact command and shows **Retry exact ruling**. It resends the same command so it cannot be applied twice, and the warning says it will not be retargeted. <!-- docs-check: could not find "Retry exact ruling" or that warning in code (searched frontend/src for "Retry exact", "retarget" and the hold card's buttons; the only "Retry exact request" is the review command's) -->

### What the agent that started the run is told

An agent that started a run gets each task's result, and a notice in its Main when the run needs it:

- a worker is on hold, or a reviewer's reject holds a task;
- a task is held because its git worktree could not be made (reason `worktree_add`), for its first start or for an attempt a reviewer's reject ordered. Nothing ran. What the failed checkout left behind, a folder or a branch, stays: Gormlin cannot be sure it is its own. In Jobs, the task's details and its menu offer **Start fresh retry**, which makes a worktree under a new name and starts the task, and **Cancel task**, which ends it. It does not start again by itself. Gormlin gives one checkout 60 seconds, so a large repository on a busy disk can cause this: retry it when the disk is quieter;
- an attempt was admitted but has not started after three minutes. Time in which Gormlin was closed does not count. It stays pending and can still start late;
- a finished task's work could not be offered for review. The work is kept: the notice names the branch and the commit that hold it.

A notice comes from the host and is marked as such; it never speaks for you. If it cannot be saved in the agent's inbox, Gormlin tries again until it is in or its cause is gone, also after a restart. A notice whose cause is gone before the agent reads it, for example a hold you answered in Jobs, is taken back and starts no turn. If the agent's Main moves to another conversation, or you archive or delete it, before the notice is read, the new Main gets it. An agent that has no Main is nobody to tell: that is logged once, and the agent is told if it gets a Main while the cause is still there. A run you started by hand has no such agent: you see its holds on the Board, a failed offer in Diagnostics, and an attempt that does not start in the log.

## Reviewer verdicts and escalation

<!-- recheck: review-hold-actions -->
A task can be a reviewer of another task. When the reviewer finishes, it logs a verdict: accept or reject (a reject needs reasons). The host acts when the reviewer's attempt completes:

- **Accept**: nothing further; work depending on the reviewed task proceeds.
- **Reject, task on an automatic model choice**: the host orders a fresh attempt of the reviewed task one level up, with the reviewer's reasons passed to the new worker. It will go up at most two steps above the task's first level, and never above level 3. When the new attempt completes, the reviewer runs again over the new result; it gets its own earlier verdicts, oldest first and each with the ruling on it, and is asked to check each finding before it looks for new ones. No task behind the rejected one starts in the meantime.
- **Reject, task pinned to one model**: the host cannot move it up, so it holds the reviewed task and its reviewer for you.
- **Reject with no level left**: the same hold, when the ladder is used up or the level is unknown.
- **Reviewer finished without any verdict**: the reviewer holds, and so do tasks behind it. Silence is not approval.
- A verdict about an attempt that has since been replaced is recorded as stale and does nothing.

An attempt created by a rejection shows a **Review evidence** block: "Escalated by reviewer rejection: level A → B · model ... · account ... · reasons ..." and "Review verdict: reject · escalating · reasons ...". The host's outcome words are accepted, escalating, held and stale.

A review hold is not a worker question, so it has no reply box. The task's reason reads `review_rejected_pinned_model`, `review_rejected_level_unknown`, `review_rejected_exhausted`, `review_no_higher_member` or `review_no_verdict` (with the reviewer's reasons after the colon). In the task details in Jobs, or on a stuck-run card when the run is held, you can **Accept anyway**, choose an available retry and **Retry**, or **Cancel task**. Retry choices reflect the current pool; when none can be read, retry is unavailable until the pool is available. You can also stop the run.

The agent that started the run, and every agent above it in the spawn chain up to Prime, can make the same three rulings on the run's review holds, from their own conversations; a reason is optional. The text of a retry goes to the new attempt after the reviewer's reasons, and where the two disagree the worker is told to follow the ruling. A worker in the run is refused, including on its own hold. Rulings act on the task's current hold with no ids to match, and a repeat (already ruled, already over) is a success. The attempt's **Review evidence** block then says who ruled and why, for example "Accepted by an agent that started or supervises this run: fixed the contract break and re-ran the check" or "Accepted by the operator".

## Stuck runs

A run can be `held` with no worker question to answer, for example when a task failed and others depend on it. Those runs are still waiting on you, so the Board shows a **Stuck run: <title>** card marked "Waiting on you" with a sentence saying why. The sentence is built from the run's tasks, for example:

- "build failed; test and package wait on it."
- "build failed and lint was cancelled; deploy waits on them."
- "No task is running and the run has not finished."
- "review-step is waiting to start (review_rejected_exhausted: ...)."

A run whose tasks stopped before they finished, for example because Gormlin was closed, is not held and is not counted as waiting for you: nothing in it asks a question. It shows as `interrupted` in Recent jobs, with a line under its row ("Cut off by a restart while <task> was running.", or "<task> stopped before it finished." for another cause) and **Retry <task>** or **Retry <n> interrupted tasks**, which starts each of them again; if the host refuses, its reason is shown there. The agent that started the run is told and can retry or stop it itself. Tasks that depend on the interrupted one keep waiting. If the same run also has a held task, it stays held until that is settled.

The card has **Open run** (to the Run detail) and **Stop run** ("Stopping…", then "Stopping"). If the run's tasks cannot be read, the card says "The run's tasks could not be read. Open the run to see why it waits."

## Stopping and cancelling

There are four distinct requests, and the app words them differently on purpose.

- **Stop job / Stop run** (a whole run). The host fences the run: nothing new starts, tasks that never had an attempt become cancelled, and every live attempt gets a cancel request. Commands a stopped worker had left in the background stop too, and nothing that still arrives in its chat starts a reply there until you write in it. While it stops, its Stop button reads **Stopping** and its row says `stopping` until its last live attempt reports. A run already finished cannot be stopped. Stop needs no revision and is never held back by a failed read or a Stop already sent: the second Stop on a run is not an error, it answers "Already stopping" (or "Already stopped" once nothing is left running). A stopped run starts nothing by itself, but its tasks keep their retry buttons: retrying one (from Jobs, or by the agent that started the run) reopens the run, and the tasks the Stop cancelled before they started wait for their dependencies again.
- **Cancel current attempt** (one task). Same idea for one attempt.
- **Cancel task** (a held task's hold card). Cancels through the hold ruling; the plain cancel button also works on a held task. Both act at once on the task's current attempt, and cancelling again answers "Already stopping".
- **Cancel command** (a command job, in Admin, Command jobs). It is available on any command that has not finished, whether or not its status has been refreshed, and it stops the command at once; pressing it again is safe. It shows "Stopping the command." and then "Stop sent.", "The command was already being stopped." or "The command had already finished.". The job's latest action line then follows the stop:
  - "Cancellation admitted; process stop is still being observed."
  - "Termination requested; process stop is still being observed."
  - "Process stop observed."
  - "Command completed before cancellation."
  - "No owned process was available to cancel."
  - "Cancellation failed (reason)."

Nothing is called stopped until Gormlin has seen it stop, so these messages can lag the click by a moment.

If older control history is unreadable, a Stop or Detach receipt can say that prior use of the command identity could not be verified. The current request and its observed effect remain separate from that warning. The damaged history is retained, and Control history says when it is incomplete. If the earlier evidence later reveals the same identity on another job, the receipt reports the conflict and both records are retained.

## Restarting work

There is no single Restart button. What exists:

- **Start fresh retry** on a failed or cancelled task attempt, and **Retry interrupted attempt** on an interrupted one. The earlier attempts stay in the task's history.
- **Retry as new task** for an abandoned attempt. Its outcome is unknown, and retrying may repeat external effects.
- **Resume** on a paused, blocked or out-of-budget goal.
- **Unarchive** to bring an archived job back to Recent jobs.

If Gormlin itself was closed while work ran, that work comes back `interrupted` and is not resumed automatically. To start it again, click **Retry** under the run's row in **Recent jobs** on the Board (it retries every interrupted task of the run) or **Retry interrupted attempt** on one task in Jobs. The agent that started the run can do the same with its dag tool's `retry`.

## Command jobs

Admin, then **Runs & worker controls**, ends with **Command jobs**. The list shows each command with a state indicator and a short job id; choose one to see:

- **State** (accepted, starting, running, terminal), **Revision**, **Outcome** (succeeded, failed, cancelled, interrupted) and **Reason**;
- **Cancel command**, if it can still be cancelled;
- **Control history**, newest first. **Load older actions** reads the next page; if a read fails, the already observed entries remain and **Retry older actions** retries that page. A new action returns the history to its latest page so no entries are skipped;
- **Output**, the retained output per source, with **Reload output view**, **Load more output** and a note when only a recent window is shown ("Rendered output is clipped to a bounded recent view.") or when the end is missing ("Output has an incomplete tail."); the **Retained**, **Dropped**, **Drain** and **Tail** figures say exactly how much was kept;
- **Execution and provenance**: arguments, runtime, working folder, and which conversation and operation started it.

If you archive or delete the selected job, the panel says "The selected job was archived or deleted."

## Usage per job

On the Jobs tab, choose a task and look at **Cost & coverage**. It reads the usage recorded for that attempt's own helper conversation and shows **Tokens**, **Cost** (or "not observed" when no price applies) and **Attempts** with how many are complete, partial and unobserved. A status marker shows whether the usage evidence is complete. For goals, the same idea is summed over the whole goal. See [Goals](goals.md#cost-and-limits). The totals across everything live in the Usage view; see [Admin](admin.md).

## Reviewing a run's changes

When a run's agents edit files, the changes come back as a proposal you approve before they land. It shows on the Board next to the run, in the **What changes** review pane: the change's intent is its heading, with the file count and `+`/`-` line totals, a file index, and the diffs of all its files in one continuous scroll; choosing a file in the index jumps to it. A change can have any number of files: each file's lines are read as you come near it, and a binary or very large file shows its size instead. The layout buttons are **Board only**, **Board over diff** and **Board beside diff**.

The pane shows a change that needs you: one waiting for your decision, or one whose landing or revert needs a recovery. When the Board opens, after a restart, and when you choose another run, it opens the run's newest such change; a change still landing is shown so you see it land. With none, it reads "No change to review."

When the conversation that started the run has **Full access**, a task's change is not offered for your approval: the pane does not open on it, nothing counts or announces it, and it stays on the task's own branch, not landed. Under **REVIEW PROPOSALS** in the run's detail it reads "On its branch · not landed", and **Review this change** opens it with the same buttons if you want to land it yourself. Below Full access, each task's change waits for your decision as described here.

An agent you are talking to can use the same pane. It can propose the files it changed for your approval, shown under its name, or open the difference between any two commits for you to read. A commit range has nothing to approve; **Close** puts it away, and a proposed change stays undecided if you close it.

The buttons on a proposal are the ones its state can use:

- **Approve change** lands the change. While landing it shows "Approving…"; if only some repositories landed it becomes **Retry remaining repositories**.
- **Request changes** (then **Send feedback**) sends your comments back to the agent, which can propose a replacement.
- **Reject change** (optionally with a reason).
- **Revert this change** on a landed change: it creates an inverse commit and keeps unrelated work.
- **Open in editor** opens the file you are on in your editor.
- **Refresh changes** re-reads the proposal. <!-- docs-check: could not find a "Refresh changes" button in code (searched frontend/src for the label; the review pane's own buttons are Approve change, Request changes, Reject change, Revert this change, Open in editor and Cancel landing) -->

States read as "Approved · waiting for landing", "Landing approved change", "Change partially landed", "Creating the inverse commit", and on a finished change you open again "Change landed", "Change rejected" or "Change reverted by an inverse commit". A landing or revert that was cut off shows "Landing interrupted" (or "Revert interrupted") and a recovery panel where you record what actually happened; a change that failed to land stays in the pane with that panel.

When a change you are looking at lands, is rejected or is reverted, it leaves the pane at once: the pane moves to the run's next change that needs you, or reads "No change to review." A line at the top says what happened, for example "Change landed: Docs site: read-only MVP", for about ten seconds, and a screen reader hears it once.

To undo a landed change, open it again on purpose: under **REVIEW PROPOSALS** in the run's detail on the Board, each change shows its state ("Landed") and **Review this change**; or, under **Saved review requests**, the approval you sent has **Open original review**. A change opened this way stays in the pane, with **Revert this change** and **Open in editor**, until you open something else or it is reverted.

## See also

- [Goals](goals.md) for objectives that keep running.
- [Admin](admin.md) for limits, usage and diagnostics.
- [Troubleshooting](troubleshooting.md) when work seems stuck.
