# Troubleshooting

Gormlin explains itself through its log. When something goes wrong you should be able to find out what happened by reading what the running app wrote, not by reading source code. This page shows where that evidence is, how to turn up the detail without restarting, and what the common warnings and errors mean.

Logging uses the standard levels TRACE < DEBUG < INFO < WARN < ERROR, and the default level is WARN: out of the box only warnings and errors are written. Raise the detail with the **Level** setting (Admin, General, Logging, or `--log-level`) or with debug modules; both are live and need no restart. Operation receipts are ordinary INFO lines, so at the WARN default they are not written either; set the level to INFO to see them. The Level set in Admin is read from the settings a moment into startup; what Gormlin logs before that (opening its data folders, a one-time move of old job files) is held and written once the level is known, if it passes it, marked `held_until_level_known` `true` (so its time can be earlier than the lines around it), followed by a `boot log hold released` receipt with the counts.

## The quick way: Admin, Diagnostics

Open Admin, then Diagnostics. Three panels matter here:

- **Recent problems** lists what you can do something about, newest first, each with a sentence that says what to do. "Details" expands the level, the module, the message, the operation ID and every other field. Everything else goes only to the log file; the panel shows its full path and the session ID. Rows from the session before this one are not kept, except crash reports, which are marked "Previous session". A row goes away as soon as the problem it describes is over.
- **Build and host** shows the running build and host values. "Copy all" copies them, which is useful when you ask someone for help.
- **Storage and settings file** shows the data root, each home on disk, and the latest result of reading `gormlin.json`, including any keys that were skipped and why.

The Admin rail shows a red badge with the number of unseen problems on Diagnostics (a screen reader reads it as "N unseen problems").

## Debug modules

A debug module is a named area of Gormlin (the browser, the message pipeline, the Memory palace and so on). Naming a module asks for its detailed records.

### Start Gormlin with a selection

```
gormlin --debug=browser,bridge
```

- `--debug` takes a comma-separated list of module names. Spaces around a name are ignored. A name may not repeat and may not be empty.
- `--debug-list` prints every valid module name, one per line in alphabetical order, ending with the line `all: enable all registered debug modules`, then exits.
- `--debug=all` turns on every module. It is only accepted by itself (`--debug=browser,all` is refused). You have to ask for it.
- A bare `--debug` with no value does not turn anything on. It prints the usage line below and exits with code 2:

```
gormlin (*diag.UsageError): usage: gormlin --debug=<module,...|all>
```

- An unknown name is rejected and Gormlin exits with code 2. The message names the bad value and lists every valid module:

```
gormlin (*diag.UnknownModuleError): unknown debug module "browsr"; valid modules: cli, config, diag, ...
```

The other malformed forms read `usage: gormlin --debug=<module,...|all>: debug module names may not be empty`, `...: all must be requested by itself` and `...: debug module names may not repeat`.

A selected module also turns on the modules under it. `browser` covers `browser.webmcp` and any other `browser.` descendant, `palace` covers every `palace.` family, and `provider.codex` covers its managed-process records. Select a child on its own (for example `palace.recall`) to trace just that family.

### Change the selection while Gormlin is running

You do not have to restart.

1. Open Admin, then Diagnostics, then **Debug modules**.
2. Tick the modules you want. **All modules** ticks everything and disables the individual boxes.
3. Click **Save changes** (or **Discard** to throw the edits away). The status line above the list reads "Saved." When a consumer reports a problem after the change was applied, it reads "Saved. Consumers reported: ..." instead; a change the host refuses reads "Debug modules were not saved: <why>. Your selection is kept; review it and retry."

The new selection takes effect at once. Every settings change, this one included, writes one receipt:

```
msg="configuration action committed" module=config receipt=true command_id=... observed_revision=41 resulting_revision=42 outcome=applied error_code=
msg="debug selection applied" module=config receipt=true revision=42 modules=[browser bridge] count=2 source=...
```

If the stored selection names something this build does not register (for example after an older build opens settings written by a newer one), startup drops that name with a WARN `config: saved debug module is unknown to this build and was dropped` (`name`; `effect` "its debug output is not enabled; the app starts") and enables the rest. In `gormlin.json`, an unregistered name makes the `debugModules` key invalid, so that key is skipped and reported like any other bad key (see Gormlin did not pick up a setting from `gormlin.json`); the rest of the file applies. A live settings change that names an unknown module is refused with `ERR-CONFIG-INVALID`, "Choose registered debug module names.", and the current selection stays in force.

You can also set it in the settings file. Put `"debugModules": ["browser", "bridge"]` in `gormlin.json` in the data root; Gormlin watches the file, and Diagnostics, Storage and settings file shows what it did with each key. Launch flags only seed the starting selection. A later edit in Admin or in the file changes it, and the flag is not re-applied.

### Log level and debug modules

Admin, General, Logging has a **Level** (trace, debug, info, warn, error; default warn). It is a live setting, and `gormlin --log-level=info` seeds it at launch the same way `--debug` seeds the module list.

- A record is written when its level is at or above the Level. At **info**, INFO lines from every module are written, whether or not the module is in the debug list.
- A module you named in the debug list (or `all`) also writes its DEBUG records at any Level. The Level setting does not hide what you asked for. TRACE needs the Level set to trace.
- Receipts get two exceptions: an ordinary receipt is an INFO line and needs Level info or lower, but the boot, window and shutdown receipts are crash evidence and are written at every level (see Receipts you can always find), and so are the lines of work that retries a failure: each retried failure (`will_retry=true`), its WARNs (at most one start-failing WARN and one give-up WARN per wait), and the receipt when the work recovers (`durable=true`), below. The first line about something Gormlin handled by itself is written at every level too (`durable=true`): an effort left to Gormlin, older images left out of a chat's requests, and the kept Claude session in use. Repeats need Level info or lower.
- **Verbose** means a Level below warn, or any debug module on. Verbose logging does not change retention: rotated logs at every level are removed when they exceed **Keep logs for (days)** or the compressed **Retention budget (MiB)**. A `diag.log.pruned` receipt uses cause `age` for the age limit or `budget` for the size limit. Pruning runs during rotation and scheduled maintenance.
- **INFO means something happened.** The per-request lines that fire for every page request or browser action (`job.started`, `job.settled`, `bridge: receive`, `cef.dispatch.settled`, `pricing.estimate.observed` for a fully priced estimate, `usage query reply`) are DEBUG. They appear at Level info only when they carry a cause: a job that waited 500 ms or more to start (`cause=slow_queue_ms`), a job that ended cancelled (`cause=context_canceled`), a browser action that took 1 s or more (`cause=slow_elapsed_ms`) or was abandoned by its caller (`cause=caller_gave_up`), a usage reply that took 250 ms or more (`cause=slow_read_ms`), and a partly priced or unpriced estimate. A failed browser action is a WARN (`cause=dispatch_failed`). Turn on `--debug=bridge`, `--debug=browser` or `--debug=poll` to see every one.
- **A failure that will be tried again is not an ERROR.** Inside work that tries again on its own (provider route recovery, an automatic provider activation, startup, Ollama setup reading its server, the work executor's pass over queued work (`reconcile pass failed`), the carry-over of older credentials into accounts (`legacy source adoption failed`, `legacy adoption retry pending`), a page update the page cannot take yet, a read attempt that is sent again), each failed read, attempt, poll or post is one INFO line with `will_retry=true` and its own cause, written at every level, so the cause of every retried failure is in the log; none is a Recent problems row. A reply that answered and still said no (Ollama cloud disabled, an HTTP 401) counts too: `Ollama relay refused the observation`. The work that retries writes at most one start-failing WARN and one give-up WARN per wait, each with the real cause and besides the INFO line of the failure it is written on: the last thing that failed (`failure` or `last_failure` on most lines, `error` and `cause_type` on startup lines, `cause` on page-update lines, such as a refused connection and the address it went to, a reply that did not decode, or cloud disabled) and the first (`first_failure`, or `first_cause` for a page update), for example `provider route recovery retry bound reached`, `startup still failing`, `headless provider startup still failing`, `onboarding local daemon not answering`, `reconcile still failing` (a pass whose only failure is the inbox queue read writes no `reconcile` line above DEBUG, not even `reconcile recovered`: that read writes its own `conversation.inbox.queue_read_*` lines), `legacy adoption still failing` or `state.push.still_failing`, and it is written at every level like the retried lines, so `--log-level error` keeps the summary with the details; when Ollama setup gives up right after a failed read of its server, its `onboarding local model pull failed` WARN names that read's `failure`. Work that starts failing and later gives up writes at most two: the start-failing WARN and one give-up WARN, for example `onboarding local daemon not answering` and then `onboarding local model pull failed` with `cause=daemon_start_failed` when the Ollama server setup started has stopped. A Codex route whose saved executable is missing is not tried again until the file exists, so its one WARN is `provider route recovery waiting for its executable`, with `executable_path`. When it recovers after failures, its receipt (`provider route recovered`, `startup recovered`, `reconcile recovered`, `legacy adoption retry recovered`, `state.push.recovered`, a read answered after retried attempts) names the first failure and is written at every level with `durable=true`. Whoever posts to the page decides whether a failed post is tried again: a post that is posted again (a page update, the startup state reposted before the next startup attempt) that fails, whatever refused it, is `cef.dispatch.settled` INFO with `will_retry=true` and its cause (`shell_not_ready` when the page's renderer is not active yet). State the shell holds until the page can take it (startup state, ready, browser tabs, config file status) is held, and replayed when the renderer activates or the page finishes loading, only when the renderer is not active yet, so the shell itself retries only that refusal, whether it was posted or replayed. The generic WARN `Browser action failed; retry it. If it keeps failing, restart the browser.`, with its `error` and `cause`, is for a post nothing tries again: a right-click menu command, or held state the shell refused for another reason when its poster does not post it again (a retried startup repost stays INFO). A post goes back to whoever posted it: the menu command's own line, `shell.context_menu.command`, is a WARN with `cause=dispatch_refused` and the `error`; a final ready post the shell refuses and returns (for any reason but a renderer not active yet, which it holds) is the ERROR `window ready post failed`. Held state whose replay the shell refuses for another reason stays held for the next page load or activation, which may never come, so it is not a retried try: it is the ERROR `shell state replay failed` (when the renderer activated) or `shell state replay after load failed` (when the page finished loading), with `cause_type` and `cause` naming the state and the shell's refusal. Inside such work a panic and a partial or unknown outcome are still an ERROR, and an unknown effect a WARN. A failure nothing tries again, such as a Diagnostics probe or a model list you asked for, is still an ERROR.

### The module list

Run `gormlin --debug-list` for the current list. It prints every valid module name, one per line, then `all`. That output is the only list; this page does not repeat it, so it cannot go stale. A name that is not in it is rejected.

Names are dotted. Selecting a module also enables its dotted descendants: `browser` includes `browser.webmcp`, `palace` includes every `palace.` family, and `provider.codex` includes the records under it. Selecting a descendant alone traces just that part.

These modules have a meaning worth knowing, taken from where the registry defines them:

| Module | What it carries |
| --- | --- |
| `poll` | The per-request lines of routine reads the page repeats on a timer, kept out of `bridge` so an idle window stays quiet. Ask for it by name. |
| `tools` | The shared tool surface: permission decisions, the artifact store and the workspace-root receipt. `tools.exec`, `tools.fs` and `tools.web_search` carry the per-action records of those tool families. |
| `browser` | The embedded browser host, its page bridge and the browser tools. |
| `browser.webmcp` | WebMCP: the page's tool channel, consent, calls, audit and discovery. |
| `routing` | Route pools and Auto: each decision-model request and its probabilities, Auto's members and prices, the decision model's status and download, rejections and fallback. |
| `process` | Child-process creation. On macOS every start, failure and exit, by program name only. |
| `claudecode` | Claude Code setup: the consented install and the launch of its sign-in. |
| `securejar` | The secure browser profile's cookie jar: counts and durations only, never cookie names, values or domains. |
| `artifacts` | The Artifacts panel's host side: list and read, preview cache hits and misses with timings, preview-engine outages (one WARN per outage), and a receipt for each open-in-default-app and show-in-folder. The page's side is in `ui.events`: `artifact.shown` (debug), `artifact.auto_open` (debug, why a new text artifact opened in the Board slot or badged the Artifacts tab), `artifact.opened` (info, `ui.surface=chat\|artifacts_tab\|board_slot`) and `artifact.render_failed` (with the cause; Download stays offered): debug for each failed image, media, preview or list, warn once per outage (3 of one cause, or 2+ over 30 s; an outage with no failure for 30 s is over and closed by `artifact.render_recovered`, info, `recovered_by=quiet`), info when the artifact's own page threw (`page_script_exception`) or tried to navigate (`navigation_blocked`), and error when the app itself broke: `mermaid_script_load_failed` (once per page load), `receipt_invalid` and `card_parse_failed` (once per artifact). |
| `artifactpreview` | The PDF, spreadsheet and Office preview engines under it, including `artifactpreview.office`. |
| `sso` | The identity authority: discovery, sign-in, ID token checks, refresh, sign-out and each secure-browsing reach decision. |
| `teams`, `discord` | Team channels, wakes and reply posting; and the operator Discord gateway. |
| `palace` | The memory palace, with its families `palace.recall`, `palace.similarity`, `palace.citations`, `palace.crosslink`, `palace.backup`, `palace.toolface` and `palace.index_coverage`. |

For any other module, the name is the area: the records say what they are. Turn the module on and read them.

<!-- recheck: cpu-decision -->
`routing` is where to look when Auto or a pool refuses a message; see [Auto routing](auto-routing.md).

## Where the logs live

Everything is under the data root: `%LOCALAPPDATA%\Gormlin` on Windows, `~/.gormlin` on macOS and Linux, or the folder you gave with `--data-root`. The files are in its `logs` folder.

| File | What it is |
| --- | --- |
| `gormlin.log.jsonl` | The main log. One JSON object per line by default. |
| `gormlin.log.jsonl.segment-<start>-<end>.gz` | Closed, compressed pieces of the main log |
| `cef.log`, `cef.log.1` to `cef.log.3` | The browser engine's own log, with the previous three runs kept |
| `crash-output.txt` | This session's Go crash trace file (see Gormlin vanished or the window closed by itself, below) |
| `crash-<UTC date-time>-<session>.txt` | A previous session's crash trace, archived at the next start. The newest 5 are kept. |
| `goroutines-<unix time>.txt` | A stack dump of every running task, written only when you ask for it |

Admin, General, Logging lets you change the log's **Format** (text or json), **File path** (relative paths resolve under the data root; blank uses `logs/gormlin.log.jsonl`), **Retention budget (MiB)** and **Keep logs for (days)**. The new sink takes over without a restart. A line under the fields says what is being written and how much is kept, and, if the saved settings could not be applied, "Saved logging settings could not be applied." with a **Retry saved logging settings** button.

### How big the logs get

- The active file rotates at 8 MiB.
- Closed pieces are compressed. They are kept until the compressed total passes the retention budget (default 1 GiB, allowed 1 to 65536 MiB) or they are older than **Keep logs for (days)** (default 30, allowed 1 to 3650). Shortening it deletes the older pieces as soon as you save.
- Writing is queued in memory (4096 records). If a very noisy module fills the queue, the extra records are dropped and a WARN `diag.file_sink_overflow` records how many (`dropped`). Chat and everything else keep running.
- Rotation and cleanup write receipts, `diag.log.rotated` and `diag.log.pruned`. A rotation with cause `oversized_at_open` means the previous run left the active file past 8 MiB; the segment holds that run's output, and its start time is when the previous segment ended.

Gormlin never writes credentials, secret material or page and transcript bodies to the log by default.

## Reading a log line

Each line in the JSON log has `time`, `level`, `msg`, plus the fields below. The same records go to the terminal as `key=value` text when you start Gormlin from a shell. On Windows a launch from Explorer, Start, the taskbar, a notification or a link has no terminal, so only the log file has them; the `launch-console` boot receipt says where this launch's output went (`decision` is `attached_parent_console` for a terminal, `no_parent_console` for Explorer and the like, `os_activation_no_console` for a notification or link, or `kept_handed_over_streams` when the starting program captured the output itself).

| Field | Meaning |
| --- | --- |
| `module` | The debug module that wrote it (the table above) |
| `session_id` | Identifies this run of Gormlin. All lines from one run share it. |
| `op_id` or `operation_id` | The operation this line belongs to. Search for it to follow one action across modules. Some receipts use `command_id` instead. |
| `trace_id` | Groups the lines of one traced request |
| `receipt` | `true` marks an operation receipt. It is an ordinary INFO line: written at Level info or lower, not at the WARN default |
| `effect` | What the problem means for you, in words |
| `cause` / `error` / `error_type` | Why it happened |
| `revision` | The configuration revision in force |
| `generation` | The exact generation of the thing acted on, where there is one (for example `generation` on the standing conversation) |
| `stage` | The boot or shutdown stage, on startup receipts |

Timings, queue depths and target identity appear as extra fields on the lines that make a decision, with names such as `elapsed_ms`, `attempts` or `source_id`. They vary by module; the log line holds all of them.

A WARN or ERROR line almost always has an `effect` field. Read `msg`, then `effect`, then `cause`.

### Receipts you can always find

Startup writes one `boot receipt` per stage, each with `receipt=true`. The first ones are in order: `diag-sinks`, on Windows `launch-console` (see Reading a log line), the browser-engine check (`cef-gate`), `config-seed` and `homes-open`. The stores then run together with the window prelude (the `jobs-interrupted` and `standing-main` receipts are among them), and `goals-interrupted` is written while the window is composed, so those receipts can interleave. A `--no-window` launch is not the window recovery owner, so it writes `jobs-interrupted` with `skipped=true` and `reason=not_window_recovery_owner`, and leaves jobs and goals as a running window has them; `--dump-transcript` prints the transcript and exits before the stores open. A usage line that could not be written to its month file is kept in memory and written once more when Gormlin closes, for up to 3 seconds. If that fails, the log has the ERROR `held usage lines not written at exit` with the cause; the ERROR `usage: append failed` from when each line was refused names it. A clean shutdown writes `shutdown receipt` at stage `shutdown-diag` (with `dropped` and `stderr_dropped` counts) and then stage `exit` with `code=0`. If you see the boot receipts but no shutdown receipt for an earlier session, that session ended abruptly. Gormlin says so itself at the next start (see Gormlin vanished or the window closed by itself).

## Symptom, what the log says, what to do

### Gormlin will not start

An alert titled **Gormlin could not start** appears with a short heading naming what was starting, the cause, and a `Log:` line giving the log file's path (left out when the data folder itself could not be found). The log has an ERROR:

```
msg="boot failed" effect=gormlin_did_not_start module=cli receipt=true stage=<stage> error_type=<type> error=<cause>
```

The process exits with code 1. The exit codes are 0 for success, 1 for a boot failure (the typed cause is printed on stderr), and 2 for a command-line mistake (a usage error or an unknown debug module). The last line the log gets before the exit names the stage, the cause and the code:

```
msg="shutdown receipt" module=cli receipt=true stage=exit code=1 boot_stage=<stage> outcome=boot_failed error_type=<type> cause=<cause> alert=shown alert_wait_ms=<ms>
```

On Windows and macOS the process ends when you dismiss the alert. On Linux the alert is its own window (zenity, kdialog or xmessage) that stays on screen after Gormlin has exited, so a failed start ends within about a second even when nobody is watching the screen. Ctrl-C or SIGTERM during startup cancels it (`stage=quit-signal route=boot_cancel`, then `outcome=boot_cancelled code=0`); once the window is up the same signal closes it in order (`route=window_quit_request`).

The alert's heading is the stage in plain words:

| `stage` | Alert heading | What failed |
| --- | --- | --- |
| `user-home`, `profile-selector` | Choosing the data folder | Your home folder or the profile selector could not be resolved |
| `cef-main-thread` | Starting the application | The application thread could not start |
| `profile-adoption` | Copying the existing profile | `--adopt-profile-from` could not copy the profile |
| `single-instance` | Checking for a running Gormlin | The running copy of Gormlin for this data folder could not be reached |
| `diag-sinks` | Starting diagnostics | The log folder or file under the data root could not be created or opened |
| `config-seed` | Loading configuration | The starting configuration could not be read |
| `profile-relocation` | Updating the copied profile's folders | The copied profile's saved paths could not be moved to the new folder |
| `homes-open` | Opening the data folders | The data folders under the data root could not be opened |
| `jobs-interrupted` | Checking jobs from the last session | Jobs left running by the last session could not be marked interrupted |
| `goals-interrupted` | Checking goals from the last session | Goals left active by the last session could not be marked interrupted |
| `config-authority` | Loading settings | The settings could not be loaded |
| `transcript-authority` | Opening the conversations | The conversation files could not be opened |
| `standing-main` | Opening the main conversation | The main conversation could not be opened |
| `diagnostic-wiring` | Preparing diagnostics | The diagnostics view could not be prepared |
| `cef-gate` | Starting the browser engine | The browser engine is missing (see below) |
| `window-assets` | Unpacking the app's files | The window's files could not be written under the data root |
| `window-jobs` | Starting background jobs | Background jobs could not be started |
| `window-tools` | Loading tools | The tools could not be loaded |
| `window-computer-use` | Starting computer use | Computer use could not be started |
| `window-conversation` | Opening the conversation | The conversation could not be opened for the window |
| `window-usage` | Loading usage records | The usage records could not be loaded |
| `window-objects` | Opening the image store | The image store under the data root could not be opened |
| `window-shell-start` | Opening the window | The window could not be created |
| `window-shell-attach` | Loading the window | The window could not load the app |

The `stage` and `error` fields in the log say which one failed. A failure after the window opened (`stage=window`) shows no alert. Anything that looks like a key or token in the error text is replaced with `[redacted]` in the alert.

What to do: read the `error` field, fix the named folder or file (check disk space and folder permissions first), and start again. If the data root is the problem, `--data-root DIR` starts Gormlin on a different folder.

If Gormlin exits with code 2 immediately, you typed a flag wrong. Read the line it printed; for `--debug` see above.

### The browser engine is missing

Symptom: a normal launch stops at once with the alert "Starting the browser engine". Log:

```
msg="cef gate degraded" effect=browser_unavailable_until_cef_is_present stage=cef-gate error="ERR-BROWSER-ENGINE-MISSING: <reason>"
msg="boot failed" effect=gormlin_did_not_start stage=cef-gate ...
```

The reason usually reads `<path>\libcef.dll is unavailable` (the exact file depends on the platform). The `cef-gate` boot receipt also records `release_dir` and `engine_missing`.

What to do: the engine (the `cef` folder) must sit beside the Gormlin program. Reinstall or rebuild so it is there. The same `cef` folder is needed on every launch because the browser engine runs as helper copies of the Gormlin program.

Headless runs (`--no-window` and `--dump-transcript`) do not need the browser and keep working without it. In a windowed run that reaches browser setup without the engine, the log says `browser wiring degraded` with `effect=browser_unavailable_until_engine_is_present`.

### The browser pane will not load pages, or I need network detail

The browser engine writes its own `cef.log` in the logs folder. If a page will not load, read it together with the `browser` module (`--debug=browser`, or tick `browser` in Debug modules).

To capture what the engine did on the network, start Gormlin with `--net-log=<absolute file>`, for example `--net-log=C:/logs/net.json`. The path must be absolute, ASCII, at most 1023 bytes, and inside an existing folder. The capture records Chromium's NetLog without the bytes of the traffic. The `cef.host.start` receipt names the file. `--net-log` is refused with `--no-window` and `--dump-transcript`, since they do not start the browser.

### 3D sites, WebGL and video are slow or do not work on Windows

On Windows the browser currently draws pages without the graphics card: the engine starts with hardware acceleration off. Sites that need WebGL (3D maps, Figma, three.js scenes, browser games) get no WebGL context, and scrolling, canvas and video run on the processor. On macOS and Linux the engine starts with hardware acceleration on.

Why: with hardware acceleration on, the engine's GPU helper process on Windows ends itself on a failed internal check (exit code -2147483645) as soon as the first page asks for the graphics card. Chromium restarts it, and after the third end it turns acceleration off for the rest of the session anyway. Until the check that fails is known and fixed, Gormlin starts with acceleration off rather than have the engine's drawing restart three times at every start.

What the logs show:

- `cef.host.start` lists `disable-gpu,disable-gpu-compositing` in `process_switches`.
- `cef.gpu_process.launch` (a receipt) records the GPU process's start and the switches that set its mode: `disable_gpu`, `disable_gpu_compositing`, `use_gl`, `use_angle`. A WARN `cef.gpu_process.relaunch` with `launch` 2 or more means the previous GPU process ended; `cef.log` has its exit code on a `GPU process exited unexpectedly` line.
- `cef.host.windows_version` puts the Windows version the engine is told (`windows_version_seen_by_engine`) next to the system's (`windows_version`). It is a WARN when the engine is told an older version.
- In `cef.log`, every engine helper process writes a `gormlin_child_crash` line when it starts (`recorder=installed`). If Chromium ends that process on purpose, it writes a second one with `exception`, `kind`, `module`, `offset`, `module_timestamp`, `module_size` and `thread`. Looked up in the published symbols of the CEF build shown in Admin, Diagnostics (`cef_build`), that offset names the check that failed. Include both lines when you report this problem.

### Auto or a pool will not send: Ollama is too old, off, or missing the model

Auto asks a small decision model (Tev1, in a 4B build for a GPU or a 0.8B build for a CPU-only Ollama) on your own machine's Ollama before it picks a model. When it cannot, the send is refused, the chat says why, and the log has a WARN `routing: decision failed` with `effect` "the send is refused and the chat says why". The status is also logged once per change as `routing: decision model status` with a `cause`.

<!-- recheck: cpu-decision -->
| `cause` | What the message says | What to do |
| --- | --- | --- |
| `decider_ollama_too_old` | "This machine runs Ollama X; jeffrpierce/gormlin-router:4b-q4_k_m needs Ollama 0.40.4 or newer. Update Ollama to use Auto." | Update Ollama |
| `decider_unreachable` | "...which could not be reached (...). Start Ollama to use Auto." | Start Ollama |
| `decider_ollama_not_local` | "Auto asks only this machine's Ollama; the configured Ollama URL ... is not this machine. Point it at localhost to use Auto." | Set the Ollama URL (Admin, General, Memory palace, "Embedding ollama URL") to localhost |
| `decider_model_absent` | "The decision model jeffrpierce/gormlin-router:4b-q4_k_m is not in this machine's Ollama. Download it (...) to use Auto." | Download the decision model (Gormlin offers the download; `ollama pull` of the tag named in the message also fetches it: `jeffrpierce/gormlin-router:4b-q4_k_m` on a GPU, `jeffrpierce/gormlin-router:0.8b-q8_0` on a CPU-only Ollama) |
| `decider_digest_mismatch` | "Ollama's jeffrpierce/gormlin-router:4b-q4_k_m is ..., not the pinned ..., so Gormlin does not ask it. Download the pinned model to use Auto." | Download the pinned model again |
| `decider_status_unreadable` | "Ollama's model list could not be read (...)." | Check Ollama is healthy, then retry |
| `decider_timeout`, `decider_http_status`, `decider_bad_reply`, `decider_request_failed` | The decision request timed out, returned an error status or an unreadable reply, or could not be made | Read the message in the chat; it names the question and the cause |

A failed download logs WARN `routing: decision model download failed`; a started or finished one logs `routing: decision model download started` and `routing: decision model download finished`. Run with `--debug=routing` to see each decision request.

The embedding side of Memory also uses Ollama. A WARN `ollama request send failed` (with `effect` "turn failed") means the Ollama server answered badly or did not answer. A WARN `ollama model facts unavailable` means one model's listing facts could not be read: it names the `model_id` and `cause`, and that model's thinking values, vision and runtime context come from the listing only until Refresh models reads them again. An `owned Ollama serve process ended with an error` WARN means Gormlin started the Ollama server and it stopped, so pulls and local chat fail until it is started again.

Ollama cloud models through the Ollama on this computer: before each turn Gormlin reads the Ollama app's cloud status. It refuses the turn, before anything is sent, only when the app says cloud is off, the app is signed into a different account (or the account cannot be confirmed), or the app cannot be reached; the chat names which. If the status itself cannot be read, the log has a WARN `ollama relay cloud status unavailable` (module `provider.ollama`, with `cause` and `effect` "the turn is sent; if cloud is off in the Ollama app, the app's own error is shown") and the turn is sent anyway. When the status is read, the turn logs INFO `ollama relay cloud status observed` with the `observation` and `decision`. A turn that is sent logs INFO `ollama model destination observed` with `destination` (`remote` for Ollama's cloud, `local` for a model on this computer, empty when unknown) and the `basis`; Usage prices the request from that destination.

### A Teams send is refused or a delivery fails

- `teams.send_directory_refreshed_for_route` records the directory and qualified route revisions. Gormlin refreshes the recipient directory and uses the qualified account, route, and billing lane for wake admission.
- `teams.admitted` records the channel revision and delivery count. For named channels, that revision identifies the active membership used for the send. Channel management commands identify the channel and requested change by ID. The host applies them to the current channel, and the reply reports its revision.
- `teams.wake_failed` identifies the failed delivery and its cause. `teams.send_replayed` ties an unconfirmed send's command ID to its existing message without queuing another wake.
- `teams.admission_write_uncertain` means the transcript append may have reached disk. Until restart, writes to that transcript and retries of the command are refused. After restart, a complete set retains its delivery IDs. Pending deliveries load as interrupted, and recovery reads any recorded results. If no complete message row survived, the same command can admit a fresh send.
- `teams.send_replay_unproven` means the retained message is visible in Teams history and its full recipient set cannot be verified. This can happen when a write left only some rows or when older fan-out rows have no delivery count. The exact retry returns an error and queues no wakes.
- New sends retain the original transcript row kinds. An optional count on the message row (`initial_delivery_count`) lets Gormlin verify the initial delivery set on replay.
<!-- docs-check: could not find the claim that "Version 0.1.453 can read these rows" in code (searched git grep 0.1.453 across the repo); it is a compatibility note about an older build, so a human should confirm the version and whether the note is still wanted. -->

### A route's model list is missing or stale

When a route's model list cannot be read (Ollama is off, a key is refused, the provider answers with an error), Admin names the route and the reason, and the log keeps the cause without any debug module turned on:

- WARN `route model discovery failed` (module `modeldiscovery`), `effect` "this route's model list was not refreshed; its choices stay stale or absent until a listing succeeds". `cause` is the fixed reason (for example `provider_unreachable`, `provider_http_502`, `credential_rejected`); `route_instance_id`, `observation_id`, `route_generation` and `credential_generation` name the exact route. It is written when a route starts failing or fails for a new reason. While the same failure repeats it is logged again as a WARN every 15 minutes with `failures_since_warning`; the repeats in between are INFO `route model discovery failed again` (`--debug=modeldiscovery`).
- INFO `route model discovery recovered`, `receipt=true`, with `prior_outcome` and `prior_cause`: the first successful listing after a failure.
- WARN `source models route discovery unavailable` (module `providerhost`) is the reply to the screen that asked, with the same `observation_id`.
- WARN `request_policy.inventory.refresh_partial` comes from Admin's Policy limits form; `ui.route_causes` lists each failed route as `route_instance_id:cause_type:cause_detail`.

### A turn did not see its skills

Every turn reads its skill catalog from the live settings, even when a setting was saved after the message was accepted.

- INFO `message: skill catalog captured` (module `message`) with `operation_id`, `skill_count` and `catalog_digest`: the skills that turn had.
- INFO `configuration moved on; acting on the current revision` (module `config`) with `operation` `skill_catalog`, `observed_revision` and `live_revision`: a save landed between accepting the message and reading its skills; the turn used the live settings.
- WARN `message: skill catalog unavailable`, `effect` "this turn runs without the skill catalog": the catalog itself could not be read; `cause_type` names why.

### A Claude or Codex account stops working: sign-in expired

Gormlin reads the Claude sign-in that Claude Code keeps (a file, or on macOS the keychain). When it is close to expiring, Gormlin refreshes it and keeps the refreshed session itself; Claude Code's own saved sign-in is left unchanged, and a newer Claude Code sign-in is adopted on its next use. Look for these in the log, all under module `credential`:

| `msg` | Meaning |
| --- | --- |
| `Claude refreshed session retained by Gormlin` (INFO) | A refresh worked. Gormlin keeps the refreshed session itself and leaves Claude Code's saved sign-in unchanged. Nothing to do. |
| `Claude session refresh failed` (WARN) | `effect`: "trying usable retained or external credentials; a lost response may have changed provider refresh state". `cause` names why, for example `refresh_token_unavailable`. Sign in again with Claude Code, then try again. |
| `Claude Code and Gormlin now have separate local refresh state` (WARN) | Gormlin refreshed the session for its own use and did not write Claude Code's store. A provider rotation may require a fresh Claude Code sign-in, which Gormlin adopts on its next use. |
| `Claude Code's saved sign-in is blank; using the session Gormlin kept` (INFO) | Claude Code cleared its saved sign-in (for example after its own refresh was refused). Requests continue on the session Gormlin kept for as long as it can be refreshed. Nothing to do. When that session can no longer be renewed, `The Claude session Gormlin kept cannot be renewed; sign in to Claude Code again` (WARN) says so before it ends. When it can no longer be used, `Claude session refresh failed` or `Claude sign-in is not usable for this request` (WARN) says so: sign in to Claude Code again. If nothing was kept, the request fails with "The Claude sign-in has no usable subscription sign-in record." |
| `Claude session is usable again` / `Claude session refresh recovered` / `Claude external sign-in selected` (INFO) | A previously reported Claude read or refresh problem cleared. Nothing to do. |
| `credential read retried` (WARN) | A read of the credential file or keychain needed retries, so the request was delayed |
| `message: credential resolution failed` (WARN) | The turn failed before anything was sent; nothing reached the provider. The `err` field says why. |
| `codex token refresh did not complete` (WARN) | The ChatGPT sign-in may expire and not survive the session. Sign in to Codex again. |
| `codex sign-in now belongs to a different ChatGPT account` (WARN) | The login on this machine changed to another ChatGPT account |

### macOS keychain trouble

Gormlin uses the macOS keychain for the Claude sign-in and for keys it stores. Log lines to look for:

- WARN `claude sign-in keychain read failed`, `effect`: "the Claude sign-in cannot be read from the keychain; requests through this account fail". The `cause` is one of `keychain_locked` (unlock the keychain), `keychain_denied` (access was refused; allow Gormlin when macOS asks, or in Keychain Access), or `keychain_unreadable`. A `security_exit` field carries the exit code of the macOS `security` command.
- WARN `credential.material.unprotected`, `effect` "secret kept in plaintext": the keychain could not store a key, so Gormlin kept the key instead of refusing it. The `subject` says which key (for example "provider key ..."). Admin shows the same notice as "... is stored unprotected: ... failed: ...". Fix the keychain problem and re-save the key.
- WARN `provider material keychain item not removed`: removing a key left a keychain item behind. Delete it in Keychain Access if you want it gone.
- WARN `sso: refresh token cannot be sealed; sessions end when Gormlin exits`: you will have to sign in again at the next start.
<!-- docs-check: could not find "mcp environment keychain item not removed" or "web search keychain item not removed" in code (searched git grep "keychain item not removed" across internal/); only the provider-material message exists. A human should check whether those two removals log under another name before restoring them. -->

### A model shows no cost ("unpriced")

Usage and limits shows "unpriced" or "estimate unavailable" when Gormlin has no usable price. Usage rows say "Unpriced because: ..." with the reasons. The log records each decision as `pricing.estimate.observed` with `decision=unpriced` and a `cause` naming the missing price categories. Related lines:

- INFO `Ollama cloud pricing rate row missing`, `effect` "the request is shown unpriced": the price list has no row for that Ollama cloud model.
- INFO `pricing estimate left a context-banded request unpriced`, `effect` "the request is shown unpriced".
- WARN `published long-context prices unavailable; long-context requests stay unpriced`, `published pricing sources disagree; affected bands stay unpriced`, `context-banded rates have no published threshold; those bands stay unpriced`: the published price pages are incomplete or conflict, so those bands are left unpriced rather than guessed.
- WARN `pricing refresh did not settle` or `pricing refresh status unavailable`, with `effect` "prices_not_refreshed_this_cycle": the price refresh will try again on its next cycle.
- WARN `<vendor>'s price page could not be read`, with `failure_code` and `failure_cause`: the page loaded, but its prices, or the unit they are in, were not found on it. The last prices read stay in use and Gormlin keeps trying. It warns once; tries that fail the same way on the same page text log at INFO. It warns again when the text changes, or when the page fails after it was read again. A page that could not be fetched at all is INFO `published pricing source refresh failed`.
- WARN `Ollama's off-peak hours could not be read`: only models with an off-peak price are unpriced; all other Ollama prices were read. A WARN `published image-token rates unavailable` leaves only images made by OpenAI's hosted image tool unpriced.

An unpriced request is still counted; only its money value is missing. For a compatible host you add yourself, the price is on the host form and on the account's **Set price**. "No price: runs on this computer" is offered only for a host on this computer; its requests count as local. A host elsewhere needs a price (0 if it is free). One saved without a price before that rule logs WARN `openai-compat account has no price` once at start, with `account_id`, `route_instance_id` and `host_class=remote`, and its row offers **Set price**; a price change logs INFO `openai-compat account price set` with `previous_price_source` and `price_source`. In `routing`, a candidate without a price is logged as `routing: candidate unpriced`, with `effect` "left out of the cost comparison".

### Gormlin vanished or the window closed by itself

At the next start Gormlin checks what the last session left behind and writes receipts about it. They are in the log; a crash report also shows in Diagnostics, Recent problems, with a sentence that says where to send it. A crash found at this start is an ordinary new row; the mark "Previous session" appears on it only after a further restart.

| `msg` | Meaning |
| --- | --- |
| `previous session crashed` (WARN) | A Go runtime crash. The fields give the kind (`crash_kind`), message, the goroutine, the top frame and place, the old version and session, and `crash_file`: the archived trace in the logs folder. Send that file with a bug report. |
| `previous crash report` (WARN) | A native crash of the main process, read from the operating system's report: Windows Error Reporting's "Application Error" record on Windows, a `.ips` report in `~/Library/Logs/DiagnosticReports` on macOS. It names the exception, the faulting module or thread and the top frames. Crashes of the browser engine's helper processes are named as helper crashes at INFO and are not blamed for ending the session. |
| `previous session ended without a clean shutdown` (WARN) | Its records stop with no shutdown receipt: it was killed, lost power, or crashed in a way that left no report. `cause` is `records_stop_without_shutdown`. |
| `previous session ended during browser input dispatch` or `previous session browser input dispatch never completed` (WARN; the first is INFO while that session may still be running) | The last thing it was doing was sending input to a web page |
| `crash output unavailable` (WARN) | The crash-trace file could not be armed; a Go crash in this session would show only on stderr |

Crash traces list every task (`traceback=all`), not just the one that failed, because the cause of a fatal error is often another task.

### Gormlin seems stuck

A dump can only be armed when Gormlin starts, and a second launch on the same data root hands over to the running one and exits (see [Starting a second copy](#starting-a-second-copy)), so it cannot capture the stuck process itself. End the stuck Gormlin first (Task Manager on Windows, Force Quit in Activity Monitor on macOS, or `kill` with its process ID on Linux). Then start it from a terminal with a dump armed, and make it stop responding again before the dump is taken:

```
gormlin --dump-goroutines-after-seconds 60
```

Sixty seconds after boot Gormlin writes `logs/goroutines-<unix time>.txt` holding the stack of every running task and logs `boot receipt` stage `goroutine-dump` with the `path`, `bytes` and `goroutines` count. Send the file with your report. `--exit-after-seconds N` closes Gormlin N seconds after boot (0 means immediately).

### Gormlin is busy or large while nothing is happening

The log says what the process itself costs. At boot (`boot receipt` with `stage` `runtime` and `trigger` `armed`, `homes-open`, `stores-ready` or `window-handoff`) and every three minutes after (`runtime receipt`, `trigger` `periodic`) it records the Go heap (`heap_live_bytes` is what is still reachable, `heap_inuse_bytes` the pages its spans hold, `heap_sys_bytes` the whole heap address space Go has reserved from the system, in use plus idle), `gc_count`, `gc_pause_total_ms`, `goroutines`, and processor time: `process_cpu_s_since_start` for the whole process, browser engine included, and `go_busy_s_since_start`, how long Go's processor slots (GOMAXPROCS) were busy by the Go runtime's own count. That is not processor time: a slot whose goroutine waits in a system call (a file open, a pipe read) counts as busy, so it can be larger than `process_cpu_s_since_start`. The periodic one also gives the interval: `interval_process_cpu_s` and `interval_go_busy_s` over `interval_s`, and `interval_gc_share_of_go_busy`, how much of Go's busy time went to collecting garbage. It is a WARN, with `effect` `host_memory_high` or `host_cpu_spent_collecting_garbage`, when the heap in use passes 2 GB or that share passes 25%. `heap_sys_bytes` is address space, not physical use: its idle part may never be touched, and the process's real memory use (RSS) is a different number, one the log does not take from the Go heap.

When the primary host samples at least 2 GiB of Go heap in use, it writes `logs/heap-high.pprof` in the data root. Look for `high heap profile captured` and its process ID. Open the file with `go tool pprof -top -sample_index=inuse_space <profile>` to see sampled live allocations by call site. Automatic capture uses the runtime's existing heap samples without forcing garbage collection. While heap use stays high, the host refreshes the file at most once every 30 minutes. Use `--heap-profile-threshold-mib` to change the capture threshold, or set it to 0 to disable automatic capture.

To see where the time or memory goes, start Gormlin from a terminal with `--cpu-profile-after-seconds 0 --cpu-profile-seconds 120` (a CPU profile of the first two minutes) and `--heap-profile-at-seconds 30,120,300` (heap profiles at those seconds). They land in the logs folder; their `boot receipt` lines (`stage` `cpu-profile`, `heap-profile`) give the paths.

A scheduled heap profile runs a garbage collection first, so what it samples as `inuse_space` is what was still reachable at that moment. Its receipt carries the heap on both sides of that collection. Alongside the allocation and in-use figures it has four fields about the memory Go is holding but not using: `heap_idle_before_gc_bytes` and `heap_released_before_gc_bytes` for the moment the collection began, `heap_idle_after_gc_bytes` and `heap_released_after_gc_bytes` for the moment it ended. In either pair, before or after, idle minus released is the free heap Go still keeps its claim on: pages it has taken from the system and emptied but not handed back, kept for the next burst of allocation. That figure is the Go heap's own bookkeeping only; it is not the memory the process occupies (RSS), and it says nothing about the browser engine or any page, which are not part of the Go heap at all. The collection in a scheduled profile is a forced garbage collection and nothing more: it does not force every idle page back to the system, and Go's own scavenger returns them on its own schedule. So a high idle figure is worth watching over several profiles, not a leak on its own. The profiles and their receipts stay under your data root; read them there.

### Gormlin did not pick up a setting from `gormlin.json`

Open Diagnostics, Storage and settings file. It shows the result of the last read, and lists any skipped key with the reason. In the log the WARN is `configuration file key skipped` (`effect`: the skipped key is not applied; the rest of the file input is). An unknown key reads `"<key>" is not a gormlin.json setting`, with `; did you mean "<key>"?` appended when a close name exists. A file that is not valid JSON reads `gormlin.json is not valid JSON at line N, column M`.

### Starting a second copy

One Gormlin owns each data root. A second launch for the same root hands over to the running one and prints `gormlin: launch acknowledged by the running host (root ...)`, then exits with code 0. The running window comes to the front as it was: a maximized or full-screen window stays that way, and a minimized one comes back at the size it had. Clicking a Gormlin notification or opening a link from another app brings it forward the same way. To run two at once, give each its own `--data-root`. `--debug=singleinstance` shows the claim being made.

## When you report a problem

Send what the app already collected:

- The build from Diagnostics, Build and host ("Copy all").
- The rows from Recent problems around the time it happened, with their operation IDs.
- The relevant part of `gormlin.log.jsonl`, found by searching for the operation ID. Turn on the module involved first, repeat the action, then read again.
- Any `crash-*.txt`, `goroutines-*.txt` or `cef.log` that the sections above point to.

`gormlin --version` prints the build (`gormlin version ...`).
