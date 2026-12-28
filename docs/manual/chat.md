# Chat

Chat is where you talk to Gormlin's agents. This page covers the conversation itself, the composer you type into, attachments, slash commands, compaction, branching, child agents, questions the agent asks you, stopping a reply, and where your conversations are stored.

## Conversations and Main

Every agent has one standing conversation called its Main. When you open Gormlin you land in it; its tab title ends in " · Main", and its row in the saved-conversation list says Main. Main is a pointer, not a special file: you can promote any saved conversation with **Make Main**, and Main moves to it. Starting a new conversation does not move Main.

- The conversation picker at the top of Chat is the button reading "All conversations" (the current title in the compact layout) and a count of saved conversations. Click it to open "Saved conversations": a search box ("Search conversation titles"), and the buttons **New**, **Make Main** and **Repository…**.
- **New** creates a new conversation with the agent of the chat you were in (Prime if no chat is open). It does not change which chat is Main. The plus button at the end of the tab strip ("New conversation") does the same job from the tab bar, and `/new` in the composer does it from the keyboard. The new conversation starts on the model of the chat you were in (its saved model choice); if that chat had none, it uses the agent's preference or the Admin default as usual. The log line is `conversation.model_choice.inherited` (or `conversation.model_choice.inherit_skipped` with a `reason`).
- **Make Main** makes the selected conversation the Main of its agent.
- Each row has **Rename** (1 to 200 characters), **Archive** and **Delete**. Delete asks "Delete for good?" in the row and needs a second click on **Delete** (or **Keep** to back out).
- Open conversations show as tabs under the label "Conversation tabs". The active tab has a close button. Right-click a tab for "Conversation tab actions": **Branch (empty, no history)**, **Mute this stream** / **Unmute this stream**, **Repository…** and **Close tab**. A muted tab shows "Muted"; other tabs show an unread count when something new arrives.

## The composer

The message box says "Message…" until you type. It grows as you type, up to a limit, then scrolls. It is a markdown editor: `**bold**`, `*italic*`, `code` in backticks, `# headings`, `> quotes`, `[links](https://example.com)` and fenced code blocks (three backticks) render as you type, and a line starting `- `, `* ` or `1. ` starts a list. What is sent is the markdown text.

| Key | What it does |
| --- | --- |
| Enter | Sends the message. While a reply is running, it queues the message instead. |
| Shift+Enter | New line (inside a list item, a line break within the item). |
| Enter in a list | Adds the next bullet or number. Enter on an empty item ends the list. Ctrl+Enter or Cmd+Enter sends from inside a list. |
| Enter in a code block | New line in the block. Enter three times at the end of the block (or the Down arrow) leaves it. Ctrl+Enter or Cmd+Enter sends. |
| Enter in a quote or a heading | In a quote, a new line; Enter on an empty line leaves the quote. In a heading, the next paragraph. Ctrl+Enter or Cmd+Enter sends. |
| Enter on the phone view (touch screen) | New line, always. The Send button sends (and **Send now** while a reply runs); Ctrl+Enter or Cmd+Enter from a hardware keyboard still sends. |
| Tab and Shift+Tab in a list | Indent and outdent the item. Tab on a first item, and anywhere outside a list, moves focus on as usual. |
| Ctrl+Enter or Cmd+Enter | While a reply is running, sends now and interrupts it (the hint under the box says so while you have text). |
| Escape | Takes back a message that is still in its short hold (see below). If the box is empty and a reply is running, it stops the reply. |
| Ctrl+B or Cmd+B | While the agent is waiting on a command it ran, moves that command to the background (see [Stopping a reply](#stopping-a-reply)). With nothing waiting it does nothing. |

While an input method (Japanese, Chinese, Korean and so on) is still composing text, the Enter that accepts its candidate sends nothing, and the Escape that cancels the composition takes back or stops nothing. See [Keyboard shortcuts](keyboard.md#typing-through-an-input-method).

The send button changes with the state of the conversation. It reads "Send message", then "Send message to the running agent" while a reply is running. When the box and attachments are empty during a running reply it becomes "Stop current chat". If Send is greyed out, hover it: the tooltip names the reason, for example "Send unavailable: enter a message or attach a file." Without a chosen model, sending keeps your text and says under the box what to do first, with a button that opens the model menu, or setup if no AI service is connected yet.

### Queued messages

When you send while the agent is still working, the message does not vanish into the transcript. It appears as a pending message with a status word: **Queued**, **Stopped**, **Delivery failed** or **Removed**.

The agent gets it at its next tool call, together with everything else that is waiting: job results, scheduled runs, messages from other agents and notices from Jobs, your own messages first. Your message does not wait behind a running command: a command the agent is waiting on goes on in the background, as with **Run in background**, and the agent reads your message at once. An answer being written is not cut; **Send now** does that. What is still waiting when the turn ends starts one next turn.

- For about 1.5 seconds after you press Enter while a reply is running (the default; the host configuration holds the value, and with no reply running the hold is shorter, about 0.6 seconds) the message is held. Press Escape in that window and it goes back into the composer, text and attachments, with "Send cancelled. Message and attachments restored."
- Open a message's status for available actions such as **Edit**, **Remove**, **Restore to composer**, or **Dismiss**. When **Retry** appears on a queued message, it retries that same message with its original text and attachments. If the message may already have reached the model, its status explains the delivery risk. A message the provider answered with an error (for example a 401, or a 429 that no retry got past) never reached the model: it shows **Delivery failed** with the error and can be restored to the composer, and the log has `message: provider refused the inbox input` with the status. A job result, a scheduled run or a message from another agent in that request stays **Queued** instead and goes along with the next request the chat makes; it does not start a reply by itself, so a provider that just refused is not asked again for it (log `message: inbox input waits for the next request`). After a restart it can start a reply like any saved message.
- After a restart, saved messages that were still waiting return to the inbox and can start a reply, in the order they arrived (if the computer's clock was set back between two runs, two of them can swap places; accepted, for simplicity). Delivery waits for that first restore, so a message you send right after a start does not start a reply ahead of them, except when that first read of the saved queue fails: then delivery goes ahead from what is already in memory (below). That includes one whose delivery had started but had not reached the model. A message whose delivery failed comes back as **Delivery failed**, in the conversation it failed in, so you can still retry, restore or remove it. A message still waiting in a conversation that compaction continued in a new one goes to the new one. The log line `conversation.inbox.restored` says how many came back (`replayed`), how many are failed or held for review because their conversation is archived (`held_for_review`), how many the saved queue already showed delivered or removed (`settled`), how many belonged to a conversation deleted before the queue was read and were dropped with it (`conversation_deleted`; when an archive folder could not be listed, Gormlin cannot tell, so it holds the message for review instead and logs `conversation.inbox.place_unknown`), and how much it read (`bytes_read`, `elapsed_ms`). Each message that came back gets a `conversation.inbox.reoffered` line, or `conversation.inbox.held_for_review` when it came back failed or held. If the saved queue cannot be read, Gormlin reads it again on the next inbox pass and keeps retrying the restore (after 2, 4, 8 and 16 seconds, then up to once a minute) until a read works. Each failed read is one INFO line `conversation.inbox.queue_read_failed` with the file, the cause, the step that read it and `will_retry=true`; after three failed reads in a row one WARN `conversation.inbox.queue_read_still_failing` names the first cause too; and the read that works writes `conversation.inbox.queue_read_recovered` with the number of failed reads and the first and last cause. All three are written at every log level. The work executor pass that retries the restore leaves that failure to those three lines: a pass whose only failure is the queue read writes no `reconcile pass failed`, `reconcile still failing` or `reconcile recovered` (only a DEBUG line) (a pass that failed another step too still writes them). Delivery does not wait for those later reads: a message sent meanwhile can be delivered ahead of the saved ones, which come back when a read succeeds. Until a restore has succeeded, the storage sweep archives no conversation as idle, and **Unarchive** is refused with the read error while the saved queue cannot be read (the conversation stays archived), because a conversation moved back before its saved messages were read would get them back ready to send instead of held for review. Once one restore has succeeded, the saved queue is in memory and neither waits on it again. An upgrade does not carry over messages an older version left queued (older versions kept them inside each conversation's transcript): the queue starts empty, for the same simplicity reason as the double delivery below.
- After a crash a queued message can be delivered twice. Gormlin saves each queued message in one small file, `context/inbox_queue.jsonl` in the data root, and marks it settled there right after the model takes it. If Gormlin stops between those two moments, the message is sent again after the restart. A Discord message can come back the same way: if Discord sends its event again after a restart, it is queued again when its first copy was removed or its reply was cut off before it was saved. This is deliberate: it keeps the queue simple instead of adding a mechanism to guard a harmless edge case.
- Ctrl or Cmd+Enter skips the hold and interrupts the running reply.
- If Gormlin stops while a reply is running, that turn shows as interrupted. Your message stays in the conversation: the next time you send, the model sees it, followed by a note that Gormlin stopped before replying.

### Chips under the box

A row labeled "Composer settings" sits under the message box. From left to right:

- **Model chip.** Shows the account and the model, such as the account name, a dot, then the model name. Click it to open the model menu (next section). If no model is set it says "Choose model", and an empty chat says the same with a button. A saved model that the route's current list does not confirm is marked "not in current model list". The choice is still sent exactly as shown; the mark is only advice.
- **Effort chip.** A drop-down for how hard the model should think. Hover it to see the effective level and where it came from: "chat override", "agent default", "model default", "model fallback" or "Admin default". Choosing a level sets an override for this chat only. Some models publish their own thinking control, in which case the chip offers that model's own levels (On or Off, or the values the model lists). A model with no effort control shows "No effort control" and the tooltip says why.
- **Access chip.** The permission tier of this conversation: **Plan**, **Project** or **Full access**. A change holds from the next step of a turn that is running. Its helpers and jobs never have more than the conversation has now, so choosing Plan stops them from writing too. The first option, "Default (...)", clears this conversation's own setting and goes back to the agent's default, then the Admin default. Full access is drawn as elevated. If the host cannot tell, it says "Access unavailable".
- **Images off.** Appears only when the selected model can generate images but the account has not allowed it. Its tooltip reads "Image generation is off for this account — enable it in Admin → Providers." Click it to open Admin.

Below the chips, the usage strip shows the context meter, today's totals, the payer lane and the **Usage detail** button. See [Context meter](#context-meter).

## The model menu

<!-- recheck: model-menu -->
Click the model chip to open the menu.

- A search box, "Search models", filters by name or id. Under it are toggles **Tool calling**, **Reasoning** and **Vision**, and a "Min context" drop-down (Any, 32K, 128K, 200K, 1M). The toggles hide models known not to have that ability; a model whose ability is unknown is never hidden. A line under the controls says how many are "hidden by filters"; the controls' own hover text states the order.
- The order is: Auto first, then pinned, then recently used, then A to Z by vendor with the newest releases first. Group headings read "Automatic routing", "Pinned", "Recently used", and then the vendor name.
- **Auto** is always at the top, one row per account route. It lets Gormlin choose the model for each message. How it chooses is on the [Auto routing](auto-routing.md) page.
- Each model row shows the account, the model name and a caption: context length and list price, release date, "Native agent" when the row runs as one, an image line ("Accepts images", "Text only, no images" or "Image input not reported"), and any reason the row cannot be picked. A route's note about a model that can still be picked is shown in plain words, such as "Cloud model · choose cloud connection" or "Ollama app signed into another account · see Admin › Providers"; a note Gormlin has no words for reads "Model note · see Admin › Providers", and the model list in Admin › Providers shows that note's code beside the model. Models the filters rule out are hidden and counted by the controls, never listed greyed: with **Tool calling** on, a model known not to support tools is not offered.
- The star next to a row pins it ("Pin to the top") or unpins it. Pins and recents are saved by the host. Route pools have no star.
- **Show more models (N)** loads the next page. **Use as default for new chats** saves the selected model as the default for new conversations.
- With no providers set up the menu says "No models yet." and offers **Set up a provider in Admin**; a route whose model list came back empty shows a "No models observed" row instead. Typed model ids are not offered; you can only pick from the list.

Keyboard: ArrowDown or Enter opens the menu, ArrowUp opens it at the last row, arrows and Home/End move, Escape closes and returns to the chip.

## Attachments

You can attach files three ways:

- Click the paperclip button ("Attach file").
- Drag files onto the chat. The overlay says "Drop files to attach them to this conversation".
- Paste an image from the clipboard into the message box. (Only images paste as attachments; pasted text is just text.)

What Gormlin accepts is decided by the file's contents, not its name:

- Images: PNG, JPEG, GIF and WebP. Anything else an image viewer opens (BMP, TIFF, ICO, AVIF, HEIC) is re-encoded into one of those. An image over 2000 pixels a side or 5 MB is scaled down to 2000 pixels on the long side at most, because Anthropic refuses larger ones in a chat with many pictures; an image is refused only when it cannot be opened, or is over 512 megapixels.
- PDF files.
- UTF-8 text files. The extension only labels the type (for example `.md`, `.json`, `.csv`, `.go`); any text file without a known extension is stored as plain text. A file with binary content is refused with a message naming what it looked like.

Limits for one message: at most 8 files, 128 MiB per file, and 256 MiB in total. A photo of any size or shape your phone makes (including 200-megapixel shots and HEIC) is attached: Gormlin scales it down to 2000 px on the long side and keeps it upright. The check is all or nothing: if any file is too large, empty, or would push you past the limits, nothing is attached and the message names the files at fault.

Each attached file shows as a chip under the box with a state: "Uploading N%", "Processing", "Ready", "Failed" or "Aborted", and a **Remove** button. You cannot send while a file is still uploading or if one has failed; remove the failed one to continue. Images show a preview and their size in pixels.

If the selected model does not take images, the note under the box says so ("... does not accept images, so Gormlin won't send this image to it") and the attach button's label says the same. If Gormlin does not know, the note says it does not know and you will be told at send time. Pick a model marked "Accepts images" if you need the picture read.

If attachments are unavailable (no host connected, or no conversation open), the attach button reads "File attachments unavailable" and pasting an image tells you why.

## Slash commands

Type `/` as the first character in the composer and a list called "Slash commands" opens above it. Keep typing to narrow it; arrows move, Tab inserts the command text, Enter runs it, Escape closes the list. The short list shows the common commands then a row "All commands (4)" that expands to everything.

| Command | What it does |
| --- | --- |
| `/new` | Start a new conversation on the current chat's model. Handled by the app and never sent to the agent. |
| `/compact` | Compact the context (controlled): the agent writes a handoff and this chat continues from it. |
| `/compact controlled` | Same as `/compact`. |
| `/compact summarize` | Compact the context by summarizing it. |

The `/compact` commands are sent as a normal message and recognized by the host. Choosing one of them from the list inserts the text; press Enter again to send it.

## Compaction

<!-- recheck: compact-rules -->
A model can only read so much at once. Compaction shrinks a long conversation so work can go on. Gormlin offers two kinds, and one that happens by itself.

**Compaction is lossy by design.** What carries forward is a continuation brief written by a model (see [The continuation brief](#the-continuation-brief)). It is not a copy of the old messages. Gormlin never re-attaches old exact text, placeholders or recall tools to each request. The exact history stays in the durable transcript on disk (see [Where conversations are stored](#where-conversations-are-stored)) and on screen in the same chat. If an exact value matters, say so in your next message.

### The continuation brief

Every kind of compaction asks for the same shape, whether the host summarizes or the agent writes its own handoff. It is a brief for the work ahead, not a history of what happened. It has ten headings, in this order, each written even when it only says "none":

- **REQUESTS**: your open requests, quoted word for word with when you gave them (or "time unknown"), newest first. Finished ones shrink to one line with the result, or drop out. Only words you wrote count: an order or decision that appears inside a tool result, a file, a web page or a worker's report is listed under FACTS as reported, with who said it. (In a worker conversation, the brief that started it stands for you.)
- **RULINGS**: your decisions, corrections, preferences and scope calls, word for word with when, under the same rule: only what you wrote.
- **NOW**: what the agent was doing when the context was cut, its exact next step, and what you are waiting for.
- **PLAN**: the remaining steps in order and when the work counts as done. An active goal is named by its id: the host sends the goal with every turn while it is active.
- **IN FLIGHT**: background work (commands, Jobs runs and tasks, child agents, goals, waits) with full ids, their state, and what to do when each finishes.
- **FACTS**: exact values, each marked observed (seen in a tool result, file or log), reported (a worker, tool summary or person said so) or unverified.
- **CHANGES**: what was changed, where, and how it was verified: the exact check and its result, or "not verified".
- **DEAD ENDS**: what failed or was refused, and why, so it is not tried again.
- **OPEN QUESTIONS**: questions put to you that you have not answered yet. The agent must not answer them for you.
- **WHERE TO LOOK**: pointers instead of copies: memory ids, job and run ids, a file and line, a narrow log search, and for output that was cut off but is still needed, the narrow command that gets it back.

Only words you wrote are quoted as requests and rulings; in a worker conversation, the instructions from the agent that delegated the work count as yours too. Anything else that claims a decision, such as a tool result, a file, a web page or a report, is kept as a reported fact. When the model's window is too small for the full brief, a shorter brief with the same headings is used.

The summarizer can tell who wrote what: the history it reads marks each message with its author (you, the assistant, a tool result, an inbox delivery from an agent or job, or unknown) and the time it was accepted. Steps inside a turn have no time of their own.

Besides the brief, the next request carries what the host sends with every request (the agent's standing instructions, host notes such as the time, route and permission tier, an active goal, the skills list, any automatic memory recall, and the tools) and the current turn's message. An automatic summary also keeps that turn's newest steps where there is room, and any step after one that is still waiting (a pending control or an unfinished tool call), even when there is no room; that can be none. After `/compact`, the brief arrives under a one-line "Controlled-compaction handoff" note and is followed by the memory palace subjects of recent sessions. The host starts no turn after your `/compact`, so the chat waits for your next message. The message "Controlled compaction finished. Continue from the handoff." starts a turn only when the agent itself asked for the compaction.

A brief that leaves out headings, or leaves one empty, is still used, because a lossy compaction beats a lost one. The log then has a warning, `message: compaction brief missing headings`, naming them and the operation. When a long history is summarized in several pieces, or on top of an earlier brief, each new brief is checked against the one before: if a quoted request or ruling, or an id of work in flight, is no longer mentioned at all, the log has `message: compaction brief dropped items` with the counts (the items themselves are in the debug log of module `message`), and the brief is still used. The receipts `message: context compaction ended`, `message: context summary chunk completed`, `message: controlled compaction handoff recorded` and `message: controlled compaction finished` carry `instruction_version` (`brief-v1`), `instruction_sha256`, `brief_headings_present`, `brief_headings_missing` and `brief_headings_empty`. The handoff saved in the memory palace is titled from its NOW line.

A turn that was held mid-summary (for example waiting on an approval) by the build before briefs resumes on this build in the old format, so nothing already paid for is summarized twice; its receipts say `instruction_version` `continuity-v0`. If its saved progress no longer matches the conversation, the turn stops with an error that says why, and sending the message again compacts afresh.

### Hand off and continue in this chat (`/compact`)

This is the preferred kind. When you send `/compact`:

1. A live card titled "Compacting context (agent handoff)" appears and says "the agent is writing its session summary and handoff".
2. The agent writes a session summary (its record of what happened) and a handoff (the [continuation brief](#the-continuation-brief)), each up to 64 KiB, and asks the host to record them. The card then says "handoff recorded; this chat continues from it as soon as this turn ends".
3. The host saves the summary and the handoff into the memory palace under the roles it was told to use (the sessions and handoff databases), reads the handoff back to check it, and builds an orientation from the palace. See [Memory](memory.md).
4. The same chat continues. The handoff, with that orientation, becomes the chat's new starting context: in what the model sees, it replaces every message up to and including the turn that wrote it. The tab, its title, the goal, queued messages, the model choice and the workspace stay as they are, and no new conversation is created. On a native-agent model (Codex) the next turn starts a new provider thread from the handoff. A later compaction summarizes it like any other history.

What is kept: whatever the agent put in the summary and handoff, plus whatever the palace orientation returns. What is dropped: every earlier message as far as the model's view goes. Those messages stay on screen and in the saved transcript.

An agent's worker conversation (a job's task, not a chat you have open) still continues in a new worker conversation, because the job follows it there.

If the agent ends its turn without asking for the handoff, the card says "the agent ended its turn without requesting the handoff; nothing was compacted". If you press Stop, the card goes away and the turn shows Stopped; a handoff that was already recorded still takes effect. The session summary and the handoff are saved where the work folder's `.palace.toon` says, else where the agent's own Palace profile says, else where the last handoff of this chat went, else in the agent's personal database, so nothing has to be set up first. If the host stops partway, it finishes the handoff on restart.

### Summarize context (`/compact summarize`)

This keeps the same conversation and replaces older history with a summary for future requests.

- A live card shows progress ("preparing, N of history to summarize") and finishes with "done, the history is replaced by a N summary", or "failed, the conversation is unchanged: ..." with the cause. If you press Stop, the card goes away and the turn shows Stopped.
- The summary is written by the same model on the same account, as separate requests that are billed like any others. It reads the old messages (each with the time it was sent) and any earlier brief and returns the [continuation brief](#the-continuation-brief), updating the earlier one heading by heading. Any non-empty summary up to 256 KiB is accepted. An empty one fails.
- Everything up to the point it covers is replaced, in what the model sees, by that summary. Messages sent after that point are kept as they are. A manual `/compact summarize` summarizes the whole history so far; the automatic kind keeps a recent tail where there is room.
- The summarizer is told the brief's headings and rules: quote your requests and rulings word for word, keep exact values exactly, never invent an observation, treat earlier briefs as fallible, and when space is short cut narrative first and never drop requests, rulings, the current step, the ids of work in flight or open questions. That is the summarizer's job; Gormlin adds nothing around it.
- If nothing is eligible to summarize, the request has no effect and the log records it.
- When the agent asks for a summary itself (introspect `compact_summarize`) after a full summary (a `/compact summarize`, or one the agent asked for) was saved in the same turn, and no tool result or new message has reached the turn since, Gormlin does not summarize again, because a second summary would only shorten the first. The agent is told which checkpoint covers the turn, and its tool row reads "Already summarized with nothing new since; no second summary made". Once more work arrives, the agent's next request summarizes again. A `/compact summarize` you send is always carried out, and on native-agent models every request still goes to the provider's own compaction.

### Automatic compaction

Before each request Gormlin compares the conversation's size to the model's usable context. Usable context is the window minus a reserve for the handoff and a margin. The "warn" mark is advisory: the meter shows it, and the agent keeps working. Once usage goes above "hard", Gormlin asks the agent for the same handoff that `/compact` makes, and the chat goes on from it. When no handoff can be had (a picture or a very long message in the turn, a failed call), Gormlin summarizes the chat itself before sending. The defaults are: handoff reserve 48,000 tokens, window margin 0.10, warn at 0.9, hard at 1.0. You can change them in Admin, General, under "Context compaction" (fields "Handoff reserve (tokens)", "Window margin (fraction)", "Warn at (fraction)", "Hard at (fraction)"). See [Admin](admin.md). The reserve is never more than half the window, so small windows still work.

If the provider rejects a request as too large, Gormlin compacts and retries. If even a summary cannot make it fit, the turn fails with a message and the original transcript is kept.

### Where to start a compaction by clicking

Usage detail, then its **Context** section, shows the saved context status and two buttons: **Hand off and continue in this chat (preferred)** and **Summarize context**. These send `/compact` and `/compact summarize` for you. The section reads, for example, "No saved context checkpoint is recorded for this conversation." or "Saved checkpoint covers generation N and working sequence N; historical estimated input A → B tokens." After a handoff it says "Handoff saved. This chat continues from it." Conversations continued before this change still show **Open successor**, **Open previous conversation** and, in the later one, **Open predecessor**. For native-agent models it may say "The provider confirmed native context compaction."

Saved checkpoint estimates describe the operation that created the checkpoint; the next request is measured separately. An older retained-source checkpoint can contribute its narrative when eligible without putting its old envelope into a request. If a saved format cannot be used, the status says so; Gormlin tries an older eligible summary or retains the full history.

If context status cannot be read, the section keeps the last status it had and records the failure in the diagnostics log; it shows no error and offers no retry. If the handoff completes but the successor does not open, the original conversation shows the failure and **Retry opening successor**.

## Context meter

The usage strip under the composer has a bar labeled "Context usage". It reads like `ctx 12.3k · 23%` and fills as the conversation grows. The percentage is of usable context, not of the full window.

- It uses the provider's own count from the latest completed request when it has one. An estimated count shows `~` on the percentage, and the hover text says it is an estimate. A newer request still running, or a failed refresh, leaves the last figure for that chat and model on the strip; the strip does not narrate it.
- Only a request on another account, route, payer, model or mode counts as a different selection; then the meter estimates from that request and says it used a different model or account. A model id the route's current list did not confirm is still the same model: after you send, the meter shows that request's count. Its window is then not the listed one, and the hover text says to refresh models and choose it again to read the real limit.
- With no reading at all the strip leaves the context block out. Once a chat and model have a figure, that figure stays while a newer request runs or a read fails.
- Without a usable provider count, the local estimate counts the next prepared request: instructions, advertised tools, the saved compaction summary and uncovered provider-view history. It does not count the entire retained archive after summarizing. Active work, changing conversation/configuration state, or unseen native context can make this estimate unavailable; these are not zero usage.
- For a local Ollama model, the window the meter uses is the `num_ctx` Gormlin planned for the request. When Gormlin has not seen the runner report a different window, the hover text and Usage detail say "Window planned for this request" and that the percentage against it is approximate; the input count is still the provider's own. Why Gormlin has no observed runner window is recorded in the log, not on screen.
- For a pool or Auto, the meter uses the tightest usable capacity among admissible members after each member's own window policy and reserve. Its explanation names the member and effective window. If a member's budget cannot be established, the pool limit is unavailable instead of assuming a larger capacity. The actual send still uses the model selected for that request.
- Hover or focus the bar for the full explanation: tokens used of usable tokens, the window and reserve arithmetic, and the current warn and automatic thresholds.
- Next to it, "Today" shows input and output tokens for the day and an estimated spend, the lane chip names the payer lane, and **Usage detail** opens the full usage view.

## Branching

Two actions create a new conversation beside the one you are in. Neither changes or shortens the original.

- **Branch from here** appears on a saved answer. It copies the exchanges up to that answer into a new conversation titled "Branch of ..." and opens it. The new tab says how many exchanges and about how much history were copied and which model it runs on. If the source had a context summary, it was not carried over, so the first message sends the whole copied history; use Summarize context first if it is long.
- **Edit and resend** appears on a message you sent. It opens a new conversation that stops just before that message with its text in the composer. Nothing is sent until you press Send. Only the text comes back: images and other parts of the original are listed in the new tab as not carried over, and you attach them again if needed.
- **Branch (empty, no history)** on a tab's right-click menu is different. It opens an empty conversation with that tab's agent, model and workspace and copies no messages. To carry context forward, keep working in the source chat and use "Hand off and continue in this chat".

## Times on rows

Each message and tool row shows the time it started. A row from today shows just the clock (`14:03`); a row from the last six days leads with the weekday (`Mon 14:03`), and an older one with its date (`Nov 14 14:03`, with the year when it is another year). Hover a time for the full date. A running turn or tool shows a live counter; on the phone view it counts from the host's clock, so a phone whose own clock is off still shows the true elapsed time.

## Links in replies

A web link in a reply opens in a new Browser tab. A link to a file on your computer opens what Gormlin can show itself inside Gormlin: a Markdown document (`.md`) opens as a rendered page in the stage, with its images drawn in place, links to other documents opening in the same view, and **Open in editor** at the top; an image, an HTML page or a PDF opens in a new Browser tab. Any other file opens in the editor set in Admin, or in your system's default app for that file. Hovering a link says which: "Open plan.md" or "Open main.go in your editor".

A file link needs the file's full path, such as `C:\docs\plan.md` or `/home/you/plan.md`; a relative path such as `docs/plan.md` cannot be opened from chat. A document or image larger than 128 MiB is not shown in the app; open it in your editor instead.

## Child agents and result cards

An agent can start child agents to do part of the work. Children run in their own conversations, which stay out of your saved-conversation list. When a child finishes, its result arrives in the parent as a card in the transcript.

A child result card shows:

- The child's agent name and title, a state word (completed, failed, cancelled, holding or interrupted) and a one-line summary when collapsed. It starts collapsed to that line and opens when you click it.
- The child's final reply, or a note saying why there is none ("The child returned no final text.").
- A tool-call count, such as "3 tool calls".
- If the child had turns that ended with no text while its own work ran, a line such as "2 earlier turns ended with no text while this child's own work ran; recorded without waking this conversation."
- **Open child conversation** to read everything the child did, and **Technical details** with the outcome, agent id and result id.

If a card cannot be read, it says "Child result could not be shown: ..." with the cause and a "Raw text" disclosure. Pending results from children, jobs or other automatic sources also show in the queue with the labels "Worker result", "Job result" or "Automated input".

Stopping a reply does not stop the children it started: they keep running, their results still arrive here, and each one is stopped from its own row. See [Work](work.md) for how running agents, jobs and the board show up beyond Chat.

## When the agent asks you a question

When the agent needs a decision it can ask you with a dialog. The title is the question. It has either 2 to 4 choices (one at a time, or several when it says "Choose one or more"), or a typed answer only.

- Pick a choice, or press **Type your own** to write an answer. Nothing is preselected. A suggested answer may be filled in for you, but it is never sent automatically.
- **Send answer** submits. **Dismiss** declines to answer. **Stop agent** stops the running reply. If sending fails, **Retry same answer** resends exactly what you chose.
- If the agent asks for a secret, the box is a password field and the dialog says your answer goes directly to the provider, is hidden while you type and is not saved as a tool result.
- If several questions are waiting, the dialog says "Question 1 of N".
- The question waits with no timeout until you answer, dismiss or stop. A "Dictate answer" button appears when the browser engine offers speech input.
- The transcript records the question as "Answered" or "Question" with the label you picked. Typed and secret answers are never copied into that caption.

## Stopping a reply

Press the send button when it reads "Stop current chat", or press Escape in an empty composer. Gormlin asks the running reply to stop, together with the tool calls it is running itself. Child agents the reply started keep running and their results still arrive in the conversation; each one is stopped from its own row, and the line shown after the stop says how many are still running. A command moved to the background (see below) also keeps running; it is stopped from Jobs. A stop is a request: Gormlin does not claim the work has stopped until it observes that. If a turn has not yet reached the provider, it is simply cancelled before it starts. A stopped compaction leaves the conversation unchanged.

A stopped reply keeps the work it had done, and its heading shows **Stopped** beside the time. A reply whose final result never arrived (the provider's stream was lost, or Gormlin closed while it ran) keeps what it had shown so far and its heading shows **Interrupted** instead; hover the word to read what happened. Neither adds a sentence or a row to the reply. A tool that was cut off says on its own row that no result was observed or kept, and it is not run again.

To interrupt and send something new in one step, press Ctrl or Cmd+Enter.

While the agent is waiting on a command it ran, a **Run in background** button appears beside Stop and on the command's row; Ctrl+B (Cmd+B on a Mac) does the same with the keyboard anywhere in the chat or in a Board pane's conversation. The command keeps running, the agent carries on at once, and when the command finishes the conversation shows a **Background command** row: what ran, how it ended and how long it took. Open the row for the folder and the output; meanwhile the command is listed in Jobs, where it can be stopped. Moving a command to the background ends its time limit: it runs until it finishes or is stopped from Jobs, and stopping the reply afterwards does not stop it.

## Archive and delete

**Archive** in the conversation picker moves a conversation out of the list without deleting it. Open **Archived…** at the bottom of the picker to see archived conversations, grouped by month, newest month first: a conversation's month comes from its last message, with the archive time as a fallback. Each row shows its kind (conversation, branch or child), the day it was archived, **Unarchive** and **Delete**. Each month's heading has **Delete this month**: it asks once, then deletes every archived conversation of that month one by one, with the same checks as its own **Delete**, and says how many it deleted and names any it had to keep, with the reason (for example a running child still reads it). **Hide archived** closes the list. A **Load more archived conversations** button appears when more exist than it shows. On disk each month is its own folder, `transcripts/archive/<YYYY-MM>/` (for example `transcripts/archive/2026-11/`), holding that month's compressed transcripts. You may delete archived conversation files, or a whole month folder, by hand: they leave the list without any warning, and the storage sweep removes any leftover summaries. Conversations archived before month folders existed are filed into their month in the background the next time Gormlin starts (the log line `conversation archive filed by month` says how many went into which month); until then they are read where they are, flat in `transcripts/archive/`. An archived conversation whose file cannot be read (for example half copied) is left out of the list and named once in the log; every other one is still listed.

Archiving or deleting the conversation an agent currently works in is allowed: that agent gets a new Main, so no route is left naming a conversation outside the list. While a reply, a delivery or a compaction is still writing into the conversation, the action waits for it and then applies. Archiving keeps messages still queued for it: they are not sent while it is archived, and come back in its queue for review (**Delivery failed**, cause `conversation_archived`) when it is unarchived, to resend or remove. Archiving keeps the rest too: work the conversation started that is still out is held and delivered when it is unarchived. Deleting removes the transcript for good.

## Where conversations are stored

Each conversation is one append-only text file in the `transcripts` folder of Gormlin's data root. The file is named `gen-<hex>.jsonl`, where the hex is the conversation id. Each line is one JSON record: messages, results and the facts that describe the conversation (its title, head, model choice and workspace). Records are only ever added at the end.

Archiving compresses the file into `transcripts/archive/<YYYY-MM>/`, the month of its last message. New archives use independently readable gzip blocks so you can page through history from the end. Reading the contents of an older single-stream gzip archive can create a temporary copy in `transcripts/archive/expanded/`. Listing conversations skips that expansion. Unarchiving restores the original JSONL. Deleting removes it for good, after the confirmation in the row. Because the transcript is the exact record, it is also where to look for anything compaction left out.

For where the data root is on your machine, see [Install](install.md).
