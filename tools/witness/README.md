# Witness harness (Linux in WSL, and macOS)

Drives the real Gormlin UI controls in the Linux build or the Mac app and prints the host log's timings for
each press. Everything is scratch: its own data root under the WSL home, loopback only, a
scripted local model, no credentials, nothing of the Windows install or its data is touched.

```
wsl -d Ubuntu -- sh tools/build-linux.sh          # once per source change; prints the package dir
wsl -d Ubuntu -- sh tools/witness/setup.sh        # once: Playwright Chromium in ~/gormlin-witness-tools
wsl -d Ubuntu -- node tools/witness/ui-controls.mjs                 # all scenarios
wsl -d Ubuntu -- node tools/witness/ui-controls.mjs --scenarios stop,dag-stop
```

(Run from the repo or worktree root; under WSL a Windows path is `/mnt/c/...`.)

On a Mac the same three commands run without `wsl` and with `tools/build-macos.sh`: the default `--pkg` is the
checkout's `dist/Gormlin.app`, its window opens on the logged-in desktop, and it runs with `--browser-mock-keychain`
so macOS does not ask for the Keychain password. CI runs `ci-scenarios.txt` on both systems (`ci.sh`).

Flags: `--pkg <dir>` (default: the newest `~/.cache/gormlin-linux-build-*/package/Gormlin`),
`--out <dir>` (default `~/gormlin-witness-out/<time>`), `--data-root <dir>` (default
`~/.gormlin-witness`, wiped each run unless `--keep-data`; the name must contain "witness" or
"scratch"), `--port` (default: a free port the OS picks; WSL here uses mirrored networking, so
127.0.0.1 is shared with Windows and no fixed port is used), `--app-args` (default
`--debug=bridge,dag,goals --log-level=info`: the DAG and bridge route lines are debug-gated, and the
default WARN level would hide the INFO receipts the harness waits for).
Scenario `compact-in-place` sends `/compact`-style work through the mock (`WITNESS_COMPACT`) and
checks that the same chat continues and the next request carries the handoff, not the old history.
Scenario `compact-brief` runs compact_controlled and compact_summarize through the mock, once with a
brief in the host's shape (internal/contextbrief) and once without headings (`WITNESS_COMPACT_BAD`,
`WITNESS_SUMMARIZE_BAD <tag>`), once with a brief that drops the previous brief's ruling and in-flight id
(`WITNESS_SUMMARIZE_DROP <tag>`), and prints the brief receipts, the missing-headings and dropped-items WARNs,
the authors and times the summary source names, and what the next request carries. The mock answers every
host summary request with its canned brief.

## What runs

* **Xvfb** on a free display from `:90` (not WSLg: nothing appears on the operator's desktop).
  WSLg mounts `/tmp/.X11-unix` read-only, so `Xvfb -displayfd` fails; an explicit display number
  works over the abstract socket.
* **The Linux CEF build** with `--data-root`, `--remote-listen 127.0.0.1:<port>`; the harness
  waits for the `host-ready` window receipt and `remote listener serving` in the jsonl log.
* **mock-model.mjs**: an OpenAI-compatible server on a free loopback port. The harness adds it
  by walking through all of first-run setup (`first-day.mjs`: Custom host, "No price: runs on this
  computer", `witness-model`), so a turn needs no provider credentials. The prompt picks the behaviour:
  `WITNESS_EXEC n` (an exec tool call running `sleep n`), `WITNESS_DAG n` (loads the `dag` tool,
  submits a one-task run whose worker sleeps n), `WITNESS_GOAL n` (in a goal objective),
  `WITNESS_SLOW n` (a slowly streamed text reply, not used by a scenario yet).
* **Playwright headless Chromium** opens the remote view (the same React bundle over `/lan/ws`)
  and clicks the real buttons. Screenshots go to the out folder, one per step.

## In CI

`ci.sh` runs every scenario named in `ci-scenarios.txt` against the newest build, one per processor at a time, each in an
app of its own. It is CI's test of the app (the `app` and `app (macOS)` jobs). One that fails, or is still running when the
step's time is up, leaves its output and screenshots in `~/gormlin-witness-out/failed`; the app's log is in
`~/gormlin-witness-out/witness-ci-<scenario>/logs`. CI keeps both as `app-failures` and `app-macos-failures`;
a green Mac run keeps the window check's picture and logs as `app-macos-window`.

On a Mac `ci.sh` then runs `mac-window.swift`, alone: it starts the packaged app with `open`, opens a magenta local page in
it, and looks at the screen until the app's own window shows the interface (its tabs, read from the picture) and the page
(the middle of the magenta area). Then it uses the mouse on what it can read on the whole screen: a link that opens a tab, a
link in that tab that opens another (the app's address bar must show each), and a link that opens a small window with its
title and in the size the page asked for, closed once by the page and once with its close button. It signs in as with Google, on a
stand-in: a small window goes to another site, "Continue" is clicked there, and the first page is signed in with the window gone
(the real Google is not asked). Shift+click opens a window, a small window stands where the page asked, middle click opens a tab. Eight files (three ordinary links, one the page made, one behind a new tab, one behind a window
of its own, one clicked with Cmd that takes 10 s, one opened from the page's menu) must be in `~/Downloads` with their bytes and be listed by Cmd+J; after the last four the page the link was on must
be on the screen again, with no tab more in the strip and no window. A ninth file comes slowly from a new tab: the page is back while it comes,
its row counts on, stops at Pause, goes on at Resume and ends as Done. A page clicked with Cmd opens in a tab beside. It keeps a picture of
every step, prints what stands in `~/Downloads` each second, and says WORKS or BROKEN for every step: a broken one does not end the walk. While a tenth file
still comes it presses Cmd+Q and requires that the app is gone within 60 s, that macOS recorded an end without a signal, that the app's log says
Cmd+Q ended it, and that no crash report appeared. It fails when there is no logged-in desktop. Not checked there: where
exactly the page sits in its pane, the Dock, and typing.

## Scenarios (each prints its host log lines and client-measured timings)

| name | control pressed | proves |
| --- | --- | --- |
| `first-day` | first-run setup to its last page, "Skip setup", Send without a model, "Choose a model" | setup stays open after its first page connects an account, and a message is then answered; the app closed after page 1 goes on with setup at the next start, with the account chosen, and a message is then answered (at phone width); **Open Gormlin** waits for the model's save, which the harness holds and refuses once, until **Try again**; the footer's buttons are never cut off; Escape in the model menu returns to its button; a profile that has an account gets no setup; without a model the empty chat and the message box say what to do, the text stays, and the button opens setup or the model menu |
| `setup-reconnect` | first-run setup in a fresh profile while the page's connection is cut for some seconds and comes back: with a form half filled in, with an account being connected, and with **Continue** pressed while it is down; on Linux also with a ChatGPT sign-in waiting (its browser is a script that notes the address), with the app restarted under it, and with **Continue** and **Cancel** pressed while it is down; then **Continue** with a connection the page is told not to try again | the page says that the connection is lost while it is, and no red box is left when it is back; what was typed stays; by keyboard, **Retry** keeps the focus from one try to the next, and the focus is back in the field when the connection is; a screen reader is told that it is back; the sign-in still waits, in the one page that was opened, and the page says that it does; the account is connected and setup goes on; after a restart the page says to press **Continue** again and opens no page by itself; after a cancel the page says whether an account was added; a save without an answer is called unconfirmed, and the lost connection is told in plain words; each time the focus is on **Continue** again; with an account connected and another service picked, **Continue** goes on with the connected account, and the host picked again has its account; the same key a second time, in setup and in Admin > Providers, is said to be connected already; in Admin, a save the app has answered is shown as saved though the reading after it is cut twice, and a new memory whose answer was lost with a restart is found, not saved a second time |
| `work-folder` | the app started in a project folder, then without a folder (`open` on a Mac, in `/` on Linux) | an agent's `pwd` and a relative file write land in the project folder, then in `~/Gormlin` |
| `stop` | composer Stop | exec child killed, composer idle |
| `background` | row "Run in background" | process keeps running, turn continues |
| `send-now` | composer "Send now" | running turn interrupted, follow-up delivered |
| `dag-stop` | Board run row Stop | DAG run cancelled, worker exec killed |
| `dag-stop-all` | Board run detail "Stop all" | same |
| `dag-stop-jobs` | Jobs tab "Stop DAG" | same |
| `dag-cancel-task` | Jobs tab task "Cancel task" | task cancelled, worker exec killed |
| `goal-pause-resume` | Goals panel Pause, Resume, Stop goal | goal control receipts, exec killed on Stop |
| `phone-retry` | phone view Retry while its connection is refused | reconnects; host log has ui event `bridge.runtime.restart` with `ui.who=Retry button`, cause and `ui.sent_after_reconnect_ms` |
| `goal-count-closed` | in-chat goal line Pause, Resume, Stop goal with the Goals panel closed | the closed Goals button's count follows each press; its lists are unfinished `summary` reads, without Jobs or history |
| `dag-evidence` | Jobs tab, the finished run's row | the worker's command output is listed under LOGS & TRANSCRIPTS (`job-output-...json`, `exit 0`); host log has `run output evidence exported` for the run |
| `archive-months` | Archive two chats and two child jobs, move one of each back to the legacy flat layout and age their activity in scratch, prepare job recovery offline, restart, delete the older month from both lists, then remove the other month from disk and restart | Last-activity month folders, offline job filing and chat migration after publish, grouped lists and per-item deletes, INFO receipts for missing month folders, and correct lists without archive warnings after disk removal |
| `child-labels` | Board "Archive" on a finished subagent (mock `WITNESS_CHILD` spawns it), then two host restarts, the second after deleting the archived child job file | the parent chat's worker-result card keeps the child's title and agent after the archive and restart (`conversation.child.result_label_archive_read found=true`), says "a worker" once the file is gone (`conversation.child.result_label_plain`, INFO), and no `child result label unavailable` / `transcript.child_result_label_unavailable` line appears. Uses `ctx.restartApp` (same data root and port) |
| `hidden-screenshot` | none: the agent navigates and takes a screenshot, twice, with the app's Browser panel never opened | both pictures are the page as it is then (its color), host log has `cef.capture.hidden` for each and no `cef.capture.hidden_return_failed` |
| `agent-typing` | none: the agent types into a textarea, an editable box and an input of a page nobody has touched, then presses Enter | a different text per field (each with an upper-case letter, umlauts, an emoji): the page itself reports each field's own text and one submit, and the readback the model was handed after each type call is that field's own text |
| `web-downloads` | none: the agent clicks ordinary links to a text file, an archive and a program, a file the page made, a file link that opens a new tab and a button that opens a file in a window, the last two again with a file that takes 12 s, one of those clicked with Ctrl or Cmd and one in a window that closes itself, closes the tab such a file comes from (also of a page that asks "Leave this page?", with Stay and with Leave) | the files are saved with their bytes; after a file from a new tab or window the tabs, the tab that shows, the page windows and (Linux, `xwininfo`) the windows on the display are as before the click, while a slow file still comes; a closed tab is gone at once and its file still arrives; a file whose page closed itself is asked for again and arrives whole; the app lives on |
| `web-popups` | none: the agent clicks a link with target=_blank, a button that opens a small window, a link with Shift and a sign-in in a small window that goes through another site and back (a stand-in for one like Google's) | the first is a tab beside the page; each of the others is one more window of the size asked for (Linux, `xwininfo`) while the tabs stay; the page sees its window close and is signed in; nothing is left over |
| `find-in-page` | Linux: Ctrl+F, letters, Enter, Shift+Enter and Escape in the app's own window (`xdotool`), after a click in the page | the page that scrolls and the page with a scroller of its own go to the first hit while typing, to each next one, round the end and back; Escape leaves the hit selected; the bar opened again still has the word; a page with a find of its own gets Ctrl+F |
| `quit-after-fetch` | none: the agent opens a tab and fetches a page that replaces itself while it loads, three times; then the build is started again with `--restart-running` | every hidden browser of a fetch closes, the running app ends within 20 s, the next start calls that end clean, and the tab is back |
| `compact-auto` | none: messages, a long tool loop and pictures fill the window of a scripted model that states 64,000 tokens, on the profile setup leaves | the chat compacts by itself four times: the agent's handoff is taken at the first try (saved in the agent's personal database), also when the model made up a profile and a scope, a turn with a picture is summarized; the message that met the full chat is answered, the next two are small and do not compact again, and no row speaks of a failure |
| `goal-move-background` | row "Run in background", then Goals "Move to this chat", then the job ends | the goal waits after the move, continues in the new chat when its job ends, no held child wake |
| `goal-pause-job` | A message redirects a running goal turn, the goal is paused (by the agent, then by the Pause button), and the same turn starts a background command | the command runs, and the log says it started outside the paused goal; Stop goal still ends the command that ran before the pause |
| `goal-stop-worker` | Stop goal with a Jobs worker running, then Pause, restart and Stop goal | the worker stops, no Stop reports a failure, and the next goal shows no error |
| `command-sweep` | Admin > Storage "Run now" after three finished commands, one moved to the background and one still running (the app is restarted with the jobs aged two days and two of them moved into `jobs/archive/command`) | finished commands are deleted, not archived, and the archived ones too; the running one stays; receipt `storage sweep: finished commands deleted` counts it (`deleted`, `kept_running`, `kept_undelivered`, `kept_resources`, `failed`, `elapsed_ms`) and `jobs/archive/command` is empty |
| `subagent-report` | the agent spawns a subagent (mock `WITNESS_SUBREPORT_PARENT`) that starts a worker, says it is waiting and ends its turn; the worker finishes and wakes it; it calls `message_main` to the agent that started it and ends with a final text | the parent holds the first text, the message and the later final text, each once (the mock logs how often each is in a request). Not in `ci-scenarios.txt`: it fails on a build that has gormlin_bugs:802 |
| `jobs-later-turn` | a Jobs worker starts a slow subagent and calls `task_complete`; the subagent's result wakes the worker again | the worker takes a later turn and the host log shows no `conversation_result` captured from it: its parent gets no second result |
| `heartbeat-edit-pause` | Admin > Agents: create a heartbeat, **Edit heartbeat** and change only its Instructions, **Pause all**, then **Save heartbeat changes**; then the agent calls `agents` with `action: schedule_update` to update the prompt alone; then **Resume all** | the save puts no stale pre-pause settings back: the list still says "Paused by Pause all" with the new prompt, the due time did not move, and **Resume all** is offered for it and brings it back with the new prompt; the store's `heartbeat.schedule_created`, `heartbeat.pause_all`, two `heartbeat.schedule_updated` (`fields=[prompt]`, `enabled=false`, `paused_by=pause_all`, `due=kept`, the created `next_due_at`) and `heartbeat.resume_all` lines are all required, correlated by schedule id, and in that order |
| `send-after-access` | with a settings file so large that a save takes seconds: Full access chosen in a chat that is in Plan, Send at once; then Send with the work folder gone | the message is delivered and its command runs with Full access; the message that comes back into the box has its reason in the chat, and is in the box once after a reload; sent again it goes out once and leaves a second window, which keeps what the person typed or changed there; deleted, it does not come back |
| `send-during-save` | the same slow save, of a setting another window changes, and Send in this one | the message is delivered |
| `send-without-access` | an access choice whose save fails, with Send at once, then Retry; then Ctrl+Enter during a slow save and Edit | the message does not go and says why, and goes on Retry; while it is edited nothing goes, then only the edited text |
| `image-notice` | a picture sent to a model that takes pictures, then two messages to one that does not | the notice stands open after its own turn, and is folded after the later one |
| `access-in-turn` | the access chip and the default folder (in `gormlin.json`, which the app follows) while a turn runs, then the chip while a helper runs | the same turn writes after Project, writes in the new folder after the change, reads and writes nothing after Plan, runs a command after Full access; the helper goes on after Plan, reads, writes nothing more and answers; a message that waited on a usage limit goes on with the access and folder chosen while it waited |
| `helper-and-folder` | a chat with its own folder starts a helper with Full access; the folder is deleted while a turn runs, then the default folder too; the helper's own chat goes to Plan, takes a message, and goes back to Project while it works on it | the helper writes in the chat's folder; a tool says that the folder is gone, nothing is written elsewhere or made again, and the reply ends; the helper writes nothing in Plan and writes again after Project |
| `returned-messages` | two messages refused together; one in the box while another turn ends; one sent again during a slow save, then a reload; a returned picture taken out | each has its reason, which stays until the message is sent or cleared; the text outlives the reload; the picture stays out |

`node tools/witness/permissions.mjs <absolute package dir>` is a separate run for permission rules: it adds Ask
and Deny rules in Admin, answers the Ask card (Always allow, Allow once, Deny, and Always allow after a second
window saved a Deny), and tries to delete, move and search a folder that holds a denied one. It checks the files on
disk, the rules in `settings.json` and what the model was told, and exits 1 when a check fails.

`mcp-results.mjs` and `schedule-end.mjs` run the same way and also exit 1 when a check fails. The first adds a
small stdio server in Admin and reads what the model was sent for each kind of MCP result, restarts the server
from one message twenty times, sends a quoted number the server refuses, and checks that `fs` list and search refuse
`directory` and that an edit which changes nothing answers `edits_applied: 0`. The second makes a 30 second schedule in Admin and
follows its runs through a refused request, an answer, the agent turned off, and a restart while a run is
working or queued; it joins the model's requests to the host log by run id (about seven minutes).

Two standalone scripts compare whole requests (`record-mock.mjs` saves every body as `evidence/requests/NNNN.json`,
`record-app.mjs` starts the app). They exit 1 when a check fails, and a failed check can be a product fault:

```
node tools/witness/goal-text.mjs /abs/package/Gormlin            # where a goal's text sits, and what moves the request prefix
node tools/witness/summary-cut.mjs /abs/package/Gormlin          # refused summary requests on the OpenAI route
node tools/witness/summary-cut.mjs /abs/package/Gormlin compat   # the same chat on an OpenAI-compatible host
```

`node tools/witness/task-complete.mjs <absolute package dir>` follows Jobs tasks to their end (about 90 seconds): a turn
without `task_complete` and the host message after it, what the dependent and the chat receive, `max_turns` 1, three turns
without a tool call, and a forceful steer while the worker's command runs.

`summary-cut.mjs` runs itself in a user, network and mount namespace (`unshare`, no root) where `api.openai.com` is the mock
with a throwaway certificate, because the OpenAI route accepts no other address. The namespace has no network at all.

`node tools/witness/browser-batch.mjs <absolute package dir> [part,part]` is a separate run for `browser` batches and for
folder rules on local pages and publications (parts `basic`, `race`, `files`, `publish`, `rules`, `stop`, `covered`;
about 15 minutes for all). It serves its own small site, so what reached a page is known from the page's own
requests, and how long a step waited for its element from the `elapsed_ms` of the host's one `browser batch` line;
`race.json` holds the 40 rounds of a click that leaves the page with a script step after it. It needs `scrot`,
`xdotool` and `unshare` (Xvfb's socket goes into a private `/tmp/.X11-unix`, because the app's page capture opens it by path).

`node tools/witness/webmcp.mjs <absolute package dir> [1,2,3,4,5,6]` is a separate run for site tools (`webmcp_list`, `webmcp_call`,
`webmcp_sites`): Allow once, Always allow, Forget and Deny, a question left open and stopped, a Jobs worker, and folder rules on a local page.

Timings printed are the host's own fields (`queue_ms`, `waited_ms`, `kill_ms`, `serve_ms`,
`save_ms`, `elapsed_ms`, `disposition`, `outcome`, `cause`) next to the client-side
`click_to_process_gone_ms` (the harness's monotonic clock) and `click_to_record_log_clock_ms`
(the record's own log time minus the click's wall time; marked INVALID when the wall clock
stepped meanwhile). The out folder also keeps `results.json`,
`mock-model.jsonl`, `gormlin.log.jsonl` (a copy of the host log) and `gormlin-stderr.log`.

The WSL wall clock steps backwards by 1-3 s, about every 30 s, during runs (seen in every run
on 2026-11-24; dmesg: "Time jumped backwards"). So a scenario never selects host log lines by their time: `ctx.log.mark()` takes
the log's byte length at the click and `ctx.log.after(mark)` returns only lines written after
it. Each scenario ends with a `clock:` line (steady, or how far the wall clock stepped against
the monotonic clock), and the run ends by listing every place the host log's time goes
backwards by more than 250 ms (a lower bound: a step during a quiet stretch of the log leaves
no backwards pair; the `clock:` lines catch it).

## What this cannot witness

* Real providers: no Claude/OpenAI/Gemini credential exists in WSL (and none is copied in), so
  model behaviour, streaming quality, billing lanes and a stop during a real provider stream are
  not exercised. `WITNESS_SLOW` exists in the mock for a Stop-during-stream scenario; none is
  written yet.
* The native window: the CEF shell runs on Xvfb (or a Mac's desktop) but the scenarios drive the remote view, not the
  shell's own page; only `mac-window.swift` looks at the app's window (no keyboard/focus/IME paths, no Windows-only
  code such as the job object).
* Windows process semantics (process groups, `kill_ms` on a real Windows tree) and the packaged
  Windows app's behaviour.
* The Graph canvas has no size in a headless page, so task selection uses the Table view.
