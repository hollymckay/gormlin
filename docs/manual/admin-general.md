# Admin: General and Sessions

## General

**Admin > General** holds the defaults every agent inherits unless it sets its own. At the top right is **Open setup wizard**, which reopens the first-run setup.

The page is a form made of titled groups. Edit any field and a small mark shows which fields differ from what is saved. A bar at the bottom says either `All changes saved` or `N unsaved changes` and then the names of the changed fields and groups. Press **Save changes** to apply everything at once, or **Discard** to throw your edits away; the bar goes back to `All changes saved`. A field that cannot be read from the host shows `Unavailable`.

If a value is invalid, saving is refused with a message that names the field and the allowed range, for example `Sidebar width must be a whole number from 180 to 360 pixels.` Your draft stays on screen.

### You

| Label | What it does |
| --- | --- |
| What to call you | The name your agents use for you, the same one setup asks for. It takes effect with your next message, with no restart. Optional: leave it blank and no name is sent. Up to 64 characters of letters in any script, spaces, apostrophes and hyphens. |

### Model defaults

The fallback model settings, used when a chat or an agent does not say otherwise.

| Label | What it does |
| --- | --- |
| Primary agent ID | Read-only. The standing agent this Gormlin is attached to. Edit that agent under [Admin > Agents](admin-agents.md). |
| Max tokens | Longest reply allowed, as a whole number from 1 to 1000000. Takes effect on the next request. Claude requests are lowered to the model's own output limit (a warning goes to the log). It is not sent on Codex, which sets its own limit. |
| Temperature | A number from 0 to 2. Claude uses it only on older models (Haiku 4.5, Sonnet and Opus 4.6 and earlier) and only when thinking is off, capped at 1; otherwise it is left off and the log says why. Codex has no temperature setting. Ollama models keep their own temperature unless this is set to something other than 1, or the agent sets one. |

### Memory palace

Where the Palace lives and how it finds things by meaning. See [Memory](memory.md).

| Label | What it does |
| --- | --- |
| Database directory | Where Palace snapshots are stored. Applied at the next start of Gormlin. |
| Default database | The database a Palace call uses when it names none. |
| Embedding ollama URL | The Ollama address used to turn text into embeddings. Used by the next embedding or semantic search, no restart. It must be an absolute `http` or `https` URL. The same address is what [Auto routing](auto-routing.md) uses to reach its decision model. |
| Embedding model | The embedding model name. Must not be empty. |
| Embedder | A drop-down of the embedding models Gormlin can use: models on the local Ollama whose capabilities include `embedding`, serverless embedding models on each Fireworks account (rerankers are left out), and models whose id contains `embed` on other OpenAI-compatible accounts (marked "not confirmed as an embedding model"). Picking one sets the account and the model together. A model on an account is sent to that account's `/embeddings` endpoint with its key, and each request is recorded in usage and priced from the account's price table (Admin › Providers › Set price). While an account's model is the embedder, the Ollama embedding setup below the field is hidden, and the host refuses to start it: the model belongs to the account, not to the local Ollama. Refresh lists again. |
| Embedding context (tokens) | The embedder's context window. Blank uses the model's maximum. Otherwise a whole number from 512 to the model's stated maximum (1,048,576 when the model states none). Local Ollama receives it as `num_ctx`; for a hosted model Gormlin refuses a text estimated to be longer before sending it. |
| Embedding keep-alive | Ollama's keep-alive value, taken by the next embedding or search. |
| Embedding timeout (s) | Whole seconds an embedding or search may take, connection setup included. A whole number from 1 to 9,223,372,036 inclusive. That ceiling is the largest span a 64-bit duration can hold, not a cap Gormlin chose. That timeout is the only deadline the request has, and nothing else shortens it. Stop or cancel still ends the work sooner. |

### Browser

Defaults for the built-in browser (see [Browser](browser.md)).

| Label | What it does |
| --- | --- |
| Homepage | What the Browser tab's Home action opens, immediately. A new session also starts its first tab here. Must be `gormlin://home` or an absolute `https` URL. |
| Search engine | An absolute `http(s)` URL. What you type in the address bar is escaped and appended to it as-is. |
| Sidebar width | Default width of the history sidebar in pixels, 180 to 360. A width you have already dragged to wins. |
| Download folder | Where downloads are saved. Blank uses your Downloads folder. Read at each download, no restart; the folder must already exist and be writable, checked when you save and again at each download. |
| Sidebar collapsed by default | On or Off. The initial state for a history sidebar with no saved layout. Your own saved width and collapse choice win. |

### Logging

Where diagnostic output goes and how much of it. At the default level, warnings and errors from every module are written.

| Label | What it does |
| --- | --- |
| Level | `trace`, `debug`, `info`, `warn` (default) or `error`. Live. A record is written when its level is at or above this. `info` writes INFO from every module regardless of the debug module list; named debug modules still reach DEBUG. Receipts are INFO lines and print only at `info` or lower. The level and debug module list do not change log retention; the age limit and compressed-size budget below apply at every level. `gormlin --log-level` seeds it. |
| Format | `text` or `json`. The log file is switched to the new format live. |
| File path | The log file. A relative path is under the data root. Blank means `logs/gormlin.log.jsonl`. Live. |
| Retention budget (MiB) | Total size kept for rotated, compressed logs, 1 to 65536. Logs older than **Keep logs for (days)** are removed too. The active file rotates at 8 MiB. |
| Keep logs for (days) | How long rotated logs are kept, 1 to 3650 days. Default 30. Live: saving it applies at once, no restart. Shortening it deletes the older logs right away. The retention budget can delete logs sooner. Both limits apply at every log level. |

Under the fields a status line tells you what is happening now: the format and path being written, and how much is being kept (`Keeping 3.2 days, 40 MB of 512 MB (30-day age cap).`, where the age cap is **Keep logs for (days)**). If a saved logging setting could not be applied, the line turns into a warning, says what logging continues with, and offers **Retry saved logging settings** (available once your draft is saved or discarded).

To turn on debug output for specific parts of Gormlin without touching these fields, see the **Debug modules** panel in [Diagnostics](admin-diagnostics.md#debug-modules).

### Thinking

<!-- recheck: model-menu -->
| Label | What it does |
| --- | --- |
| Default thinking level | The effort used when neither the chat nor the agent sets one, from the next request. Choices: **Model default** (`provider_default`), `minimal`, `low`, `medium`, `high`, `max`, or **Other (native token)…**, which lets you type a provider's own effort token. If a model lists its effort levels and yours is not among them (including `provider_default`), Gormlin uses the model's own default, then `medium`, then the model's first level. A model that lists no levels gets no effort setting. On Ollama, a value is sent only when the model advertises exactly that thinking value. The composer's Thinking chip shows the level actually sent and where it came from. |
| Show thinking by default | On: model thinking shows expanded in the transcript. Off: each thinking block starts collapsed; click it to read it. Nothing is hidden or removed either way. |

### Session

| Label | What it does |
| --- | --- |
| Default mode | `auto` resumes the standing agent's current conversation when Gormlin starts. `manual` opens a fresh conversation at the next shell start. |
| Session token budget | A warning budget for input plus output tokens per conversation. Leave it empty for no budget. Gormlin warns at the 80% and 100% thresholds; turns are never held or stopped. Saving a change immediately reconciles standing and active alerts for every retained conversation, including idle ones. Raising the budget removes obsolete warnings; disabling it clears them. Lowering it updates reached thresholds without requiring another request. Unrelated configuration changes do not repeat a delivered toast. The whole-number limit is 1 to 1000000000000. |

### Text size

Three number fields, each a percentage from 50 to 200 in steps of 5:

- **Menus and controls (%)**
- **Chat prose (%)**
- **Code (%)**

These apply the moment you type a valid number; they do not wait for **Save changes**. They are remembered by the browser engine on this computer, not in the Gormlin configuration, so they are not part of the revision and do not appear in `gormlin.json`. **Reset text sizes** puts all three back to 100. If the browser cannot store the choice, a message says so.

### Context compaction

<!-- recheck: compact-rules -->
How Gormlin measures how much of a model's window is usable, and when it recommends compacting. Usable capacity is the model's window minus the handoff reserve and the margin. What compaction does to a conversation is described in [Chat](chat.md#compaction).

| Label | What it does | Default |
| --- | --- | --- |
| Handoff reserve (tokens) | Tokens kept free in the window for the agent's handoff notes, so they do not count as usable context. A whole number, zero or more. Lower it for models with small windows. | 48000 |
| Window margin (fraction) | An extra share of the window that is not counted as usable, on top of the reserve. | 0.10 |
| Warn at (fraction) | At this fill of usable capacity the context meter recommends compacting. | 0.9 |
| Hard at (fraction) | At this fill of usable capacity, automatic summarize starts. | 1.0 |

Saving is refused unless margin ≥ 0 and 0 ≤ warn ≤ hard ≤ 1, with hard above 0: `Compaction fractions must satisfy margin ≥ 0 and 0 ≤ warn ≤ hard ≤ 1, with hard above 0.` A reserve that is not a whole number of tokens, zero or more, gets its own sentence. The group is saved with the rest of General and counts as one unsaved change when edited.

## Sessions

**Admin > Sessions** shows which chat is open, how sessions start, and lists your durable conversations. Everything here is read from the host.

The first card lists:

- **When Gormlin starts**: the saved Default mode in words, `Resume the last chat` for `auto` or `Start a new chat` for `manual`.
- **Attached agent**: the agent this Gormlin is attached to, by its display name.
- **Open conversation**: the conversation the chat view has open, as its title and agent; `Not in the conversations loaded below` when the list does not hold it.
- **Agent's main conversation**: the attached agent's own main conversation, in the same form.
- **Enabled agents**: how many standing agents are enabled.

**Open selected conversation** brings the open conversation into the chat view.

The second card is **Conversations**: up to 100 recorded conversations, newest first. Each row shows the title (or `Untitled conversation`), then `Main conversation of <agent>` or just the agent's name, then a token line such as `12,400 recorded. 6% of 200,000 budget. Within budget. Complete measured coverage. 12 counted requests.` The token line distinguishes recorded counters, host estimates, missing input/output coverage and unavailable usage. Only complete measured coverage below the warning threshold says **Within budget**. Recorded zero is different from missing counters. Missing rows are not called unused if replay is incomplete or only the largest subtotals are listed. Budget changes and finished requests refresh these figures automatically; failed refreshes retain clearly stale readings. The conversation that is open shows **Open now**; every other row has **Resume**. **Refresh list** rereads the list and the token figures, and **Older conversations** loads the next page.

For what "Main" means, see [Chat](chat.md#conversations-and-main).
