# Admin: Diagnostics and Runs

## Diagnostics

**Admin > Diagnostics** shows what the running Gormlin knows about itself, so that most problems can be understood without reading the code or restarting with different flags. A value the host does not report is shown as `not reported`. The rail badge counts problems you have not yet seen (a screen reader reads it as `N unseen problems`); opening this section marks them as seen. If the host cannot be reached, the last successful readings stay on screen with a note.

The page has four parts. For reading the results, see [Troubleshooting](troubleshooting.md).

### Recent problems

Only what you can do something about, newest first. Every other warning and error goes to the log file and not to this page. With nothing for you to do it reads `Nothing needs you right now.` Each row shows:

- One or two sentences that say what to do.
- The time.
- **Details**, a fold-out with the level, the module, the message, the cause, the raw fields and the operation id. Quote that id when you report a problem; it ties the row to everything else in the log about the same piece of work.
- A **Previous session** mark on a crash report row carried over from before the last restart. No other row is carried over: a problem that is still there shows again in the new session.

A problem that is over leaves the page and the count at once, without a reload: when the thing works again its row is removed, and a new report of the same problem replaces the older row instead of adding a second.

The footer says how many older entries rolled off, the full log path, and the session id. A new row refreshes this list while the page is open; the other parts keep what they read when the page opened, so a new problem never starts another credential-source check.

### Build and host

The running build's identity as the host reports it: version and build fields, plus **Credential sources found** (which provider credential sources exist on this machine) and **Runtime components and queues**. **Copy all** copies the build, host, credential-source and queue observations as text, ready to paste into a report.

### Storage and settings file

The data root, each of its homes on disk (a file's size and last modified, a folder's entry count, and an error if one is unreadable), the journal frames written this session, and **Settings file (gormlin.json)**: the latest result of watching your `gormlin.json`, with the configuration revision and command it produced, and each skipped key with its reason. This is the same information the notice at the top of the window gives (see [Admin](admin.md#your-settings-files-and-the-file-notice)).

### Debug modules

**Choose modules** turns on extra logging for named parts of Gormlin, without restarting. Tick **All modules**, or tick individual module names. **Save changes** applies it at once and says whether it was saved; **Discard** reverts the ticks. A count of unsaved selections shows while you have edits.

This is the live version of the `--debug` launch flag (see [Install](install.md#command-line-flags); `--debug-list` prints the valid names): a flag at launch only sets the starting choice, and a later change here replaces it. With everything off, warnings and errors are still written (the default level is WARN); set the level in [General](admin-general.md#logging) to see INFO lines from every module. Debug module selection does not change log retention: rotated logs at every level follow the configured age limit and compressed-size budget in [General](admin-general.md#logging).

## Runs & worker controls

<!-- recheck: review-hold-actions -->
**Admin > Runs & worker controls** is the operator's view of durable job state. The Board and the Jobs tab show the same runs; they are explained in [Work](work.md). This section has three parts:

- **NEEDS YOUR RULING** (the holds panel) lists tasks whose worker stopped to ask you something, with a count of pending rulings. Each card offers the ruling buttons described in [Work](work.md#holds): **Reply & release**, **Approve as proposed** and **Cancel task**; **Show settled history** also lists rulings that are already made.
- **Job runs**: the run list with **Refresh runs**, **Newest runs** and **Older runs**, a **Run** chooser with the run's detail, and per-task buttons such as **Cancel task** and **Retry task**. A task with a worker attempt also has **Worker controls and retained receipts**: **Request Stop**, detaching a foreground job, a worker correction box, and each Stop's saved receipt. It also holds the **Create job run** form. See [Work](work.md#job-runs). For an ordinary stop, use the Stop control in [Work](work.md#stopping-and-cancelling).
- **Command jobs**: background commands agents started, the same list as in [Work](work.md#command-jobs).

The holds panel and **Job runs** start closed. Once you open or close one, it stays that way when you switch to another Admin section or another tab and come back, until Gormlin restarts. The selected run is kept the same way.

<!-- docs-check: could not find the advanced Stop inspection ("Show advanced Stop inspection", "Capture observed Stop request", "Request Stop at captured revision", "Check original Stop command") in code (searched frontend/src for those names and git grep across the repo); the panel shows the worker controls that exist instead. A human should restore the paragraph if that inspection is still planned. -->

## Memory Bank

**Admin > Memory Bank** browses and edits the Palace. It is documented on the [Memory](memory.md#admin--memory-bank) page.
