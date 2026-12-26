# Goals

A goal is a standing objective for a conversation. You say what you want done and how you will know it is finished, and the agent keeps working until it is done, stuck, out of budget, or you stop it. You do not have to send "keep going" yourself.

Goals sit on top of [jobs and runs](work.md): work a goal starts shows up there, and a goal appears on the Board as a row labelled Goal.

## What a goal holds

- **Objective**: what to achieve (up to 12000 characters).
- **Completion criteria**: how to tell it is done. One item per line.
- **Constraints**: things the agent must respect. One item per line.
- **Budgets** (optional): limits on time, tokens or spend.
- **Steps**: an ordered checklist the agent keeps (at most 50 steps). It is the conversation's to-do list. Each step is `pending`, `in progress` or `done`, shown as "3 of 7 done". Every step being done does not complete the goal; the agent has to declare completion with a summary.

Each goal has a state:

| State | Meaning |
|---|---|
| active | The agent is working, or will continue after the current turn. |
| paused | You paused it. Running work finishes, and the goal starts nothing new. |
| blocked | It cannot continue without you. The reason is shown (see [Blocked](#blocked)). |
| out of budget | A budget you set was used up (the saved state is `budget_exhausted`). |
| completed | The agent declared it done. |
| stopped | You stopped it. Its running work was cancelled. |

A conversation can have only one goal that is not completed or stopped when an agent creates it: the agent is told to revise or complete the existing goal instead.

## Creating a goal

The **Goals** button is in the top bar on every page, left of search and Help (it adds a count badge, read as "Goals, 2 current", when the current conversation has goals). It is greyed out until Gormlin is ready, and it works on the conversation you are in; with none open it says "Open a conversation to manage its goals."

1. Click **Goals**. A panel titled **Goals** opens (its dialog name is "Persistent goals"). It lists the conversation's current goals under "N current goals"; goals in other chats sit under "Goals in other chats (N)" and finished ones under "Earlier goals (N)" ("No current goals." when only finished ones exist). The panel can be moved out of the way: drag its header, or focus the header and use the arrow keys (Shift for bigger steps, Home puts it back). It stays where you left it.
2. Click **New goal**.
3. Fill in **Objective** (required), **Completion criteria** and **Constraints**. "Use one item per line."
4. Optionally add budgets (see [Cost and limits](#cost-and-limits)) with **Add a budget**.
5. Click **Create goal**. **Cancel** backs out.

Escape or the close button (X, "Close goals") closes the panel. The agent can also create, revise, report progress on, block and complete a goal for itself, as part of its tools; what you see in the panel is the same saved goal either way. If you ask an agent in chat to take a goal on, it does it that way.

A completed goal has **Reopen as new goal**, which opens the form pre-filled with the old goal's text and its steps reset to pending. The completed goal and its receipts stay in history.

## What a goal card shows

Each goal in the panel is a card:

- the objective, then its state word, for example "active" (a finished goal reads "Completed (finished)" or "Stopped (finished)"), and who set it ("Set by you" or "Set by the agent");
- **Progress:** the agent's latest report, and **Completion:** its completion summary once done;
- **Budget:** one line per budget (see below);
- **Jobs**, the runs and commands this goal started (see [Jobs of a goal](#jobs-of-a-goal));
- a blocker line with its cause, and "Needs from you: ..." when the goal is blocked;
- **Usage and spend**, the folded accounting section (see [Usage and accounting](#usage-and-accounting));
- the buttons below. Every pause, stop, resume and continuation decision is saved with the goal and written to the log; the panel does not show that receipt log.

Buttons: **Edit** (while the goal is not completed; **Save changes**), **Pause** (while active), **Resume** (while paused, blocked or out of budget), **Stop goal**, and for a completed goal **Reopen as new goal** and **Efficiency comparison**. A goal that lives in another chat also offers **Move to this chat**.

In the chat column the conversation's goal is one line above the message box: the objective, steps done over total and the state. Click it to open the checklist, the goal's Jobs, **Pause** or **Resume** where they apply, and **Stop goal**; click again to fold it away.

On the Board a goal that is not completed or stopped has its own row. It shows `active` or `holding` with a note ("paused", "blocked: <cause>" or "out of budget"). The row shows steps done over total, the current step ("now: ...") unless the agent's latest progress report fills the task line, and has **Pause** or **Resume** and **Stop**. A folded "Progress, steps and Jobs for <objective>" lists the report, the checklist and the goal's jobs.

## The goal loop

A conversation turn is one provider request and whatever tools it runs. When a turn ends on an active goal, the host decides what happens next. In order:

1. If the goal is not active (paused, stopped, completed), nothing continues.
1a. If the turn failed because the model provider was briefly unavailable (overloaded, rate limited, a server error), the goal stays **active** and waits: the host tries again after 30 seconds, then 1, 2, 5 and 10 minutes, then every 10 minutes, with no one needing to click Resume. Pause or Stop ends the wait at once; a message from you starts a turn right away, and that turn's own end decides what comes next. Each wait is saved as a continuation decision with outcome `await_provider` and writes a "goal waiting on the model provider" line (once), a "goal still waiting on the model provider" line for each later wait, and a "goal provider retry started" line (each try) to the log. After 2 hours of failures in a row the goal becomes **blocked** (`provider_unavailable`).
2. If a blocker was reported, or the conversation's follow-up chain cannot be observed, the goal becomes **blocked**.
3. If a budget you set can never be measured (a spend budget on actual billed cost, or in a currency prices are not in, or when prices come in more than one currency), or the goal's usage records could not be read at two boundaries in a row, the goal becomes **blocked** (`budget_not_measurable` or `budget_usage_unreadable`). A count that is only partial never blocks: requests still running are counted at a later boundary.
4. If a budget is used up, the goal becomes **out of budget**. This is judged on what has been measured so far, so a partial count that already reaches the limit is used up.
5. If the goal has running jobs, runs or helper agents, the host **waits for them**. When one ends, the goal continues. While it waits, the host **checks in**: if the agent has been idle for 10 minutes and none of that work has reported, the host starts a turn that tells the agent to look at the actual state of each piece (running, finished, failed, held, never started) and act on it. This repeats every 10 minutes for as long as the goal is active, so a task that never starts or a worker that hangs cannot leave the goal sitting.
6. If you have sent new messages waiting, the next turn **takes them in** instead.
7. Otherwise the host automatically starts the next turn (a continuation) and tells the agent where the goal stands.

Every decision is saved with the goal as a continuation record with its outcome, and the host writes control receipts to the log as it acts. Each check-in also writes a "goal check-in started" line to the log, with how long the agent had been idle.

When you create, resume or revise a goal, the agent is told you did it, so its next turn starts from your change.

### Blocked

A blocked goal waits for you. It stays blocked until you **Resume** or **Stop goal**. Common blockers:

- **repeated_primary_failure**: two consecutive goal turns failed with the same error code and cause. The card shows the cause. A provider outage does not cause it: see `provider_unavailable`. An error the provider did not call retryable still blocks the goal when it repeats.
- **provider_unavailable**: the model provider kept failing for 2 hours in a row. The card shows the last error; Resume once it is back.
- **budget_not_measurable**: the budget can never be measured; the card says what to change (for example, edit a spend budget to **Estimated API cost**).
- **budget_usage_unreadable**: the goal's usage records could not be read at two turn boundaries in a row; the card gives the read error.
- **target_chain_unavailable**: Gormlin cannot follow the conversation across compactions.
- A blocker the agent itself reported, with its own kind and cause.

Blocked and out-of-budget goals raise an alert and count toward the Board's waiting count. A paused goal does not: pausing is your own choice.

## Stopping

- **Pause** stops the loop but lets running work finish. Use it to take a breath. **Resume** continues. The rest of the chat keeps working: a background command the agent starts while the goal is paused runs on its own. The goal does not list it, wait for it or stop it. A Jobs task that was about to start while the goal was paused, blocked or out of budget sends nothing and shows "Waiting for the goal to be resumed"; it starts by itself when you resume the goal, also after a restart.
- **Stop goal** ends the goal. Its hover text says "Stops the goal and cancels its running work". The host cancels the agent's in-flight turn, the goal's command jobs, its runs and its helper agents. Cancellation is requested and then observed, and the host logs how each one ended. The host cancels first and saves the stopped state after, so Stop acts at once even while a lot is running. A stopped goal is final: to continue the work, start a new goal (**Reopen as new goal**).
- Completing a goal also cancels any work it still has running.
- Pause, resume and stop are also on the Board row, so you do not need to open the panel. They never wait for a refresh or for another change: each acts on the goal's latest state the moment you click. If you click **Resume** while the goal's last turn is still running or work is already queued, the goal becomes **active** and continues through that work. It may also wait for child work or a provider retry. The INFO `goal control effect` log line explains why no new turn was queued. If a continuation fails to start or the goal immediately blocks again, the controls show that the Resume was saved and give the cause. If a **Stop** in the chat could not finish its work, the message stays above the message box with the goal's name until you dismiss it or open another chat.
- The agent may pause or stop its own goal, and resume a pause it made itself. It resumes a pause you made, or a blocked or out-of-budget goal, only when you ask it to in your message. The saved pause receipt says whether you or the agent paused.

## Cost and limits

Add as many budgets as you like. Each is a **Measure**, a **Limit** and a unit:

| Measure | Unit |
|---|---|
| Elapsed time | seconds the goal was active while Gormlin ran. Time it was paused, blocked, out of budget or stopped, time the computer slept, time Gormlin was not running and clock changes are not counted. |
| Tokens not read from cache | tokens: new input, cache writes and output. Conversation re-read from cache is not counted. |
| Spend | a three-letter currency such as USD, plus **Cost basis**: **Estimated API cost** (see the note below) |

**Remove this budget** drops one. With none, the card reads "No budget selected".

The host checks budgets at each turn boundary, not continuously, so a goal can pass its limit by whatever one turn costs before it is noticed. A budget line on the card looks like "12.5 USD of 20 · 7.5 USD left". A spend budget on local models notes that the figure is priced at a stated rate, because local models have no bill. A token budget line reads like "1,210,207 of 10,000,000 tokens used · 8,789,793 left · 15,409,725 read from cache, not counted". The goal is judged on what has been measured so far: a request that is still running has no count yet, so the line adds how many requests are not counted yet, and they are counted at a later boundary. While the count is incomplete the line says "at most" before what is left, and a spend budget says how many requests have no price. A budget that can never be measured blocks the goal instead of letting it run unmetered.

**Estimated API cost** is the only cost basis a new spend budget can use. Gormlin has no provider billing data to measure **Actual billed cost** against, so the host refuses that basis on a new budget. A goal saved earlier with it keeps it: the editor shows it as "Actual billed cost (not measurable; the goal blocks until you change it)", and at the next turn boundary the goal blocks with `budget_not_measurable`, its cause saying that actual billed cost cannot be measured. **Edit** the budget to **Estimated API cost**, then **Resume**.

If the budget is why a goal stopped, **Edit** the limit before you **Resume**, or it will be out of budget again at the next boundary.

### Usage and accounting

Open **Usage and spend** on a card for:

- elapsed time (the same active time an elapsed-time budget counts; not shown for a goal from before Gormlin counted active time) and token counters (**Total tokens**, **Input**, **Output**, **Cache read**, **Cache write**, **Reasoning**);
- **Primary and delegated work**, each role's counters when there is more than one role;
- spend, named **API-equivalent estimate**, **Estimated API cost** or **Actual billed cost**;
- attempt, route and receipt detail stays in the host's records; the panel shows the totals.
- **At completion, <date>**, the accounting snapshot taken when the goal completed.

Usage that cannot be attributed to the goal is left out of these totals.

### Efficiency comparison

**Efficiency comparison** (on a completed goal) lets you record how this goal compared with an agreed baseline. It has three parts: **Versioned comparison rules** (a rubric with a scope and a baseline, saved with **Save new version**), **Human acceptance** (**Accept this completion**, with a summary and evidence references) and **Assess accepted completion** (**Append assessment**). The result shows tokens and money as observed against baseline, with a ratio only when the comparison is eligible. Until a baseline and comparable complete usage exist, the card says efficiency is unavailable. **Record later rework** and **Revoke acceptance** correct an acceptance afterwards.

## Jobs of a goal

The card, and the Board row's "Progress, steps and Jobs" section, lists the goal's **Jobs**, newest first: its Jobs runs (click to open one in the Board) and its command jobs ("Command: ..."), each with its state. The host lists at most 20; if there are more it says "Showing the newest 20 jobs; older ones are in Jobs."

A goal waits for these jobs at the end of a turn, continues when one finishes, and checks in on them every 10 minutes until then (see [The goal loop](#the-goal-loop)). It also waits for a running Jobs run its agent started in the goal's chat while the goal was paused; that run is not in the list, and **Stop goal** does not cancel it unless it is added to the goal.

### Add to goal

<!-- recheck: goals-add-to-goal -->
Work that was started outside the goal can be added to it. The agent does this with the goal tool's `tag` action, giving the goal and one running command job or one running Jobs run. After that the job is the goal's: the goal waits for it, continues on its result, and **Stop goal** cancels it. In the goal's Jobs list it shows the prefix "added ·" before its state, so you can tell it from work the goal started itself.

Rules the host applies:

- A Jobs run that already finished is left as it is: there is nothing left for the goal to wait on or stop, so nothing changes (the log says `DAG run goal tag skipped: the run already finished`). A command job that already finished is still refused ("only a running job can be added to a goal").
- A job belongs to one goal. Adding a Jobs run that belongs to another goal moves it to this one (the log line `DAG run attributed to goal` says `attribution=moved` and names the goal it left). A command job of another goal is still refused with that goal named.
- The goal must be active.
- Adding the same job twice does nothing.

In Jobs, or a run's detail on the Board, select a running job and click **Add to goal.** to pick an active goal; the Goals panel itself has no button for this. You can also ask the agent ("add that build to the goal").

## See also

- [The Board, Jobs and runs](work.md)
- [Admin](admin.md) for usage totals and alerts
- [Troubleshooting](troubleshooting.md)
