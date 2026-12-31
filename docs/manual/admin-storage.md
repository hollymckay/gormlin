# Admin: Storage

**Admin > Storage** keeps Gormlin's data folder from growing without end. Finished jobs and idle conversations pile up: thousands of small job files and a transcript for every conversation you have had. A cleanup pass deletes finished commands once they are old enough (their result is already in the conversation), moves other old jobs and conversations out of the way (**archives** them), and can delete archived ones for good after a time you choose. Nothing is archived or deleted that something still needs, and every setting does something: there is no control on this page that is only for show.

## What archiving does

- **Jobs** (child agents, DAG runs and goals) are moved, as they are, into an archive folder per month, `jobs/archive/<kind>/<YYYY-MM>/`: the month of the job's last change. They stay listed under their Archived view and stay readable; you can restore one at any time.
- **Conversations** are compressed (gzip) into an archive folder per month, `transcripts/archive/<YYYY-MM>/`: the month of the conversation's last message. They leave the conversation list and appear in the archive list, where you can restore them. Text compresses well: a conversation usually shrinks to a small fraction of its size.
- Archiving never deletes anything.
- **Command jobs** are not archived. A command's result is already in its conversation, so its job file and output log have no further use: the pass deletes them (see the first setting below). Command jobs an earlier version archived are deleted by the same pass.

## The settings

Every box takes a whole number. **0 means never.** A change takes effect at the next cleanup pass; no restart is needed. The page shows the default beside each box.

| Setting | Default | What it does |
| --- | --- | --- |
| Delete finished commands after (hours) | 24 | Each command an agent ran, in the foreground or in the background, counted from when it finished. Removes the job and its output log, archived or not. Kept: a command still running or on hold, one whose result has not reached its conversation yet, and one whose processes may still be running. |
| Archive child, DAG and goal jobs after (days) | 7 | Finished child agents, DAG runs and goals, counted from their last change. |
| Archive conversations after (days) | 7 | A conversation nobody has written to for this long. |
| Delete archived child, DAG and goal jobs after (days) | 0 (never) | Counted from the day it was archived. |
| Delete archived conversations after (days) | 0 (never) | Counted from the day it was archived. |

**Deleting is permanent.** Apart from finished commands, it only ever applies to items that are already archived. An item archived before Gormlin recorded archive times has no clock and is never deleted by age (the cleanup receipt counts these as `archived_age_unknown`).

## What is never touched

The cleanup leaves these alone and says why in its receipt:

- **Conversations**: one open in a tab or selected in the window, an agent's main conversation, one with a reply running or a message waiting to be delivered, one that owns a goal that is not finished, a job or Jobs run that has not finished, or a question waiting for your answer. A conversation that is used again while it is being archived is left in place.
- **Child, DAG and goal jobs**: a goal that is not completed or stopped, and the jobs it uses; a DAG run that has not finished, and its children; a child whose result has not reached its parent conversation yet; anything that is running or on hold.
- **Command jobs**: a job that is running or on hold, one whose result is still owed to a conversation (or whose delivery cannot be checked, for example because that conversation is archived), one an operator resolved while its processes may still be running, one a goal that is not finished lists as its work, and one restored from the archive less than the setting ago. A command interrupted by a restart is finished (commands are never resumed) and is deleted like any other.
- **A restored item** is not archived or deleted again until it is as old as the setting counted from the restore.
- **DAG command records** are not archived or deleted at all: a repeat of an old DAG command is answered from its record instead of starting the work again.
- Deleting also keeps an archived child job that a goal still lists, an archived conversation that a running child still reads, and anything whose owner refuses.

The cleanup also steps aside for you. A pass never waits behind something you are doing: if a conversation action (an archive, a delete, a model change) is running at that moment, that conversation is skipped (`catalog_action_busy`) and tried again at the next pass.

## How much room it takes

The page lists the size and file count of job records, command output logs, conversations, and the archive. The temporary readable copies of archived conversations (made when something has to read one, removed again by themselves) are listed separately. **Measure again** re-reads them.

## Clean up now

**Run now** runs one pass with the saved settings: the same pass that runs by itself about three minutes after start-up and then every hour. Save changes first; unsaved changes are not used. The result lists each kind: how many were archived, deleted or failed (failed ones are tried again next pass), what was left alone and why, and about how much less the files take now, by their sizes. Moving a job to the archive saves nothing, so a pass that only did that names no amount.

## What the log says

Every pass writes one INFO receipt, including a pass that found nothing:

`storage sweep: finished commands deleted` (module `storage`, `receipt=true`) with `older_than_hours`, `listed_hot` and `listed_archived` (command jobs found), `deleted`, `too_young`, `age_unknown`, `kept_running`, `kept_undelivered`, `kept_resources`, `kept_goal`, `kept_restored`, `failed`, `bytes_freed` and `elapsed_ms`. It is written every pass while the setting is not 0. Each deleted command also leaves the jobs store's own `job deleted` line.

`storage sweep finished` (module `storage`, `receipt=true`) with `trigger` (`scheduled` or `run_now`), the totals (`considered`, `archived`, `deleted`, `failed`, `skipped_by_reason`, `bytes_before`, `bytes_after`, `moved_bytes`, `bytes_freed`, `archived_age_unknown`, `elapsed_ms`), and one attribute per kind (`command`, `child`, `dag`, `goal`, `transcript`) holding that kind's own row, for example `transcript="considered=12 archived=9 deleted=0 failed=0 skipped=[open_in_tab=2,queued_inbox=1] bytes_before=… bytes_after=… freed=0"`.

At debug level (`--log-level=debug`; there is no `storage` debug module) each item has its own line: `storage sweep: command job kept` (with `reason` and `cause`), `storage sweep: conversation archived`, `storage sweep: archived job deleted`, `storage sweep: archived conversation deleted` (with `bytes_freed`), `storage sweep: conversation in use` (with `reasons`). A refusal or failure of one item is a WARN the first time (`storage sweep: item not changed`, with `cause`) and a debug line when the same cause repeats.

Each archive is kept by month so a whole month of old items can go at once: delete its month folder (`jobs/archive/<kind>/<YYYY-MM>/` or `transcripts/archive/<YYYY-MM>/`) by hand, or use **Delete this month** in an archived list (**Manage archives** on this page, **Archived jobs** on Board, or **Archived…** in the conversation picker), which deletes each item through its own Delete. For archives that predate month folders, [offline preparation](install.md#upgrading-a-jobs-profile) files jobs by month. Chat transcripts are filed in the background after the chat is shown. Each store writes one INFO receipt, `jobs archive filed by month` (module `jobs`) and `conversation archive filed by month` (module `conversation`), with `listed`, `moved`, `already_monthly`, `months` (for example `[2026-10=12 2026-11=40]`), `gone`, `failed` with a `failed_sample`, and `elapsed_ms`; the jobs receipt also has `busy` and `skipped_kinds` (finished commands an earlier version archived are left flat for the pass above to delete). If job filing fails, preparation stops. Correct the cause and repeat preparation with the app closed. Chat filing retries on the next start.

**Delete this month** reports how many items were deleted, already gone, kept, or could not be deleted. The `archive.month.deleted` INFO receipt carries the same totals. Correlated `archive.month.item_kept` and `archive.month.item_failed` receipts identify the item and cause.

A month folder that disappears while Gormlin is running drops out of the next read. Look for the INFO receipts `conversation archive month folder is gone` or `jobs archive month folders gone, forgotten`. A job whose `.json` is gone is never listed; the stamps it left are removed with one INFO line, `job stamps removed, their job files are gone` (module `jobs`, `removed`, `sample`), and a job that disappears in the middle of a pass is `storage sweep: archived job already gone` (INFO). Every pass also removes the summaries of archived conversations whose transcript is gone: `conversation: leftover summaries of deleted archived chats removed` (INFO, `removed`, `sample`).

The conversation store writes its own lines for the conversations it archives or deletes (`conversation: archived`, `conversation: deleted`, `conversation: archive by the storage sweep skipped`), and the pass that trims child agents' saved results writes `child results slimmed` every 30 minutes (`candidates`, `changed`, bytes before and after).

## See also

- [Admin](admin.md)
- [Diagnostics and Runs](admin-diagnostics.md) (Storage and settings file shows the data folder itself)
- [Troubleshooting](troubleshooting.md)
