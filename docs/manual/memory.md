# Memory (the Palace)

The Palace is Gormlin's long-term memory. It is where agents keep what they should still know tomorrow: decisions, facts about you and your projects, notes to their future selves. You can read and edit it yourself in Admin, under **Memory Bank**.

## What is in it

- **Databases.** The Palace is split into named databases. Each is its own pile of memories. The default database is named `gormlin`, and each standing agent gets a personal database of its own the first time it uses memory (its name starts with `agent_`). The Memory Bank's **Database** menu lists what exists.
- **Entries.** An entry (the app calls it a memory) has a number, a **Type** (for example `note`), a **Subject**, the **Content**, **Keywords**, **Tags**, and two flags: **Foundational memory** and **Archived**. Numbers are per database and are shown as `#12`. Content can be up to 8 MiB.
- **Archive.** Archiving hides an entry from normal searches without deleting it. The **Archive** menu in the Memory Bank switches between Active, Archived and All.
- **Relationships.** Entries can be linked to each other, with a label and a strength. Together the links form a knowledge graph.
- **Embeddings.** For each saved entry Gormlin also keeps a vector (a list of numbers describing its meaning). That is what makes search by meaning possible. Saving an entry queues its embedding in the background; the save itself does not wait for it.

## Where the data lives

By default the Palace is a folder named `memory` inside Gormlin's data folder:

- Windows: `%LOCALAPPDATA%\Gormlin\memory`
- macOS and Linux: `~/.gormlin/memory`

The folder holds every database plus the Palace's journal and catalog. You can change it in **Admin > General > Memory palace** (**Database directory**); a changed directory applies on the next start of Gormlin. The same section holds **Default database** and the embedding settings below. The agent's palace tool can also make a backup of the Palace data into a new `backups/<timestamp>/` folder beside the live files. Rebuildable temporary similarity data is omitted.

## Recall: finding things by meaning and by words

Recall searches one database three ways at once and merges the results: by keywords (lexical match on subject, content, keywords and so on), by exact anchors (identifiers the query spells out), and by meaning (the vectors). A relevance gate then decides whether anything is good enough to return.

Two things to know:

- **The meaning arm needs the embedding model.** Gormlin sends your query to the embedding service you set, by default Ollama on this computer, which turns it into a vector. The defaults (all in Admin > General > Memory palace) are server `http://localhost:11434`, model `qwen3-embedding:0.6b`, keep-alive `0` and a timeout of 120 seconds. First-run setup asks "Should Gormlin also find things by meaning?" and can install Ollama and download the model for you; Admin > General > Memory palace offers the same later. If the server is down or the model is missing, recall still runs on the keyword and anchor arms and says so; it marks the result as degraded.
- **An empty answer is an answer.** If nothing clears the relevance floor, recall returns no results and tells you why. A degraded recall that returns nothing means the index is incomplete, not that nothing relevant exists.

Scores and ranks only mean something inside one recall. Do not compare them between searches.

## Admin > Memory Bank

Open Admin and choose **Memory Bank** (see [Admin](admin.md)). Below the Session orientation panel, the controls are, top to bottom:

### Choosing what to look at

- Four search modes, as buttons: **Browse**, **Recall**, **Similarity**, **Graph**.
- **Database** menu, **Archive** menu, and a **New memory** button.
- **Create database** (a collapsed section). Give it a name of 1 to 64 letters, numbers, underscores or hyphens, starting with a letter or number, and an optional description of up to 256 bytes. Windows device names such as `con` or `nul` are refused. After it is created, it appears in the Database menu. If the outcome is unclear, **Retry same command** is safe to press.

### Browse

Type in **Find** (subject, content, type or keyword) and press Enter or **Find**. Results are paged with **Previous** and **Next**. Each row shows the subject, type, date, Active or Archived, "Foundational" if set, and who wrote it. Click a row to open it in the editor.

### Recall

Type what you are trying to remember and press Enter or **Recall**. This runs the same three-way recall the agents use against the selected database, without changing anything. The result line says how many results came back, by which search method, and why the gate accepted or rejected them (for example "cleared the dense floor" or "every arm was below its floor"). Each result shows its rank, score, number and database, and which evidence matched. A note appears when recall ran degraded. Click a result to open it.

**Authority view** defaults to Current. Choose Historical to include superseded memories and their authority lineage; the Archive menu still controls whether active, archived or all memories are eligible. The result line names the query that produced that page; changing the authority view or the Archive menu clears the page rather than relabelling it. Starting a new recall clears the old page while the new request runs.

### Similarity

Pure meaning search over the saved vectors. Type a description and press Enter or **Search**. The line under it reports how many of the database's entries are indexed, how many are missing a vector, how many are incompatible with the current model, and which model and dimensions were used. Entries with no usable vector cannot appear here, so a short list can mean the index needs work (see Index maintenance below).

### Graph

Draws up to 40 entries of the database as dots with their outgoing relationships as arrows (at most 50 relationships per entry). A line of text under the picture says how many entries and links are drawn and how many were left out. **Refresh graph** rereads it. Click a dot, or press Enter or Space on it, to open that entry. The same entries are also listed under the picture with their outgoing links. You cannot open another entry while you have unsaved edits.

### The editor

Opening an entry shows it in the editor on the right, headed with its number (`#12`). Create a new entry with **New memory**.

To edit an entry by number, open it (click it in Browse, Recall, Similarity or Graph) and change its fields. **Keywords** and **Tags** take one per line. A counter shows the content size against the limit. Press **Save memory**. Other buttons:

- **Discard draft** drops your unsaved changes (shown only while you have some).
- **Delete** removes the entry permanently after a confirmation. If you only want it out of the way, tick **Archived** and save instead.
- **Embed selected memory** computes the entry's vector now. Save first; it will not embed unsaved text.
- **Reload current memory** and **Retry same command** appear after a failure, so you can recover without losing your draft.

Editing the content, subject or type of an entry of type `browser_answer` warns you that it breaks that answer's original Browser save verification.

### Relationships

Under an open entry, expand **Relationships**. Choose a direction (Incoming and outgoing, Outgoing, Incoming) and read the list; each row shows the two entries (click either number to open it), the relation label, its class, and its strength. **Refresh relationships**, **Previous relationships** and **Next relationships** page through it.

To add a link, fill in **Target memory ID** (an entry number in the same database), **Relation** (a label), **Strength** (zero or more), optionally tick **Bidirectional** to also create the reverse link, and press **Add relationship**. Under "Remove matching semantic rows", **Remove all matching** deletes every link between that pair with that label (after a confirmation; any reverse link stays). A status line reports how many stored rows were added or removed. Save or discard your edits to the open entry first.

### Index maintenance

At the bottom, **Index maintenance** builds the vectors that Similarity and the meaning arm of Recall depend on. Pick a **Selection mode**:

- **Missing**: only entries with no vector yet.
- **Repair**: entries with a missing or incompatible vector.
- **All records**: re-embed everything.

Then press **Start index…**. Nothing starts yet: it first shows an estimate for that mode in that database:

- **Records**: how many entries the run would embed now, their size in bytes, and the token count estimated from it (bytes ÷ 2.94, measured on Qwen3 embedding input). The usage ledger records the tokens the host actually bills.
- **Cost**: for a hosted embedder, the price of those tokens at the account's rate, by the same pricing the usage ledger uses. A local embedder has no charge. If no rate is known, it says so and why.
- **Time**: from the last completed run of the same model in this database, if there is one. Otherwise, for a hosted embedder, from the median speed of its last 20 large embedding requests in the usage ledger, which counts the requests only and not the time to save the vectors. With neither, it says there is no measured rate yet.

Press the button under the estimate (for example **Re-embed 18,477 records · about $0.42 · about 9 min**) to start the run, or **Cancel**. Changing the database, the archive scope or the mode drops the estimate. The run works through the entries in the background and shows the run's state, progress (succeeded, failed, stale and pending counts out of the total), the model and dimensions it is using, the current entry, the last error, and while it runs, the time remaining at its own rate so far. **Stop** halts it; **Resume unfinished** continues a stopped, interrupted, or finished-with-errors run. Failed entries are listed under "Issues" with a reason. "Completed with errors" is not a complete index. Indexing never embeds unsaved editor text, so save your draft first.

Pressing **Stop** or **Resume unfinished** again is always safe, including after a restart or a reply that never arrived: stopping a run that is not running, or resuming one that already is, leaves it as it is and shows its current state.

## How agents use it

Agents get one tool called `palace`. Each call names an **area** and one action. The areas an agent can reach are:

- **memory**: list databases, query (search), get, save, delete. Saving without an entry number creates an entry. To change one, save with its `memory_id` and the new content; fields left out keep their current values, except `archived`, which is always written and saves false when left out. A save always lands on the current version; the reply and the log name the version it replaced.
- **recall**: the three-way search described above, over one database or up to 16 named databases; `authority_intent` may be `current` or `historical`.
- **graph** and **crosslink**: read an entry's relationships and neighbourhood, link or unlink entries. Crosslinks connect entries in two different databases.
- **semantic**, **index** and **similarity**: embed an entry, search by meaning, check or run index maintenance, and read nearest-neighbour data.
- **bootstrap**: gather the starting context for a session from the databases a workspace's profile names.
- **maintenance**, **backup** and **citations**: audit and repair a database, back up the Palace, and read the citations an entry's own text spells out.

In the `citations` area, `drift` compares stored edges with the references in
memory text, and `dangling` names the citing memory and missing target. Both
require an explicit `databases` scope. An unchecked target outside that scope is
not listed as missing. Drift reports complete `missing_total` and `extra_total`
counts by source database on every page, including cross-database differences.
The empty database name denotes the
cross-database section; its counts are already included in the source-database totals. If that section says `stored_unavailable`, the stored
side was not checked.

`forward`, `backlinks`, `drift` and `dangling` take a page `limit` (default 50,
maximum 100). To continue, pass `next_cursor` as `cursor` with the same action,
scope and filters. When no next cursor is returned, the result is complete.
A stale cursor (`ERR-GENERATION-STALE`) means the underlying data changed:
restart without a cursor. A size refusal (`ERR-CITATION-SIZE-LIMIT`) is not an
outage; use a smaller page or scope. `stats` and `repair` return summaries,
not pages. Drift and dangling are read-only; repair defaults to dry-run.

The `maintenance` audit reads one database. It reports findings such as empty subjects, missing vectors, dangling edges within that database and authority conflicts. `repair_subjects` fills empty subjects, and `prune_edges` reports dangling edges. With Palace debug logging enabled, the audit log records a count and a bounded sample of legacy edges whose class cannot be resolved. Those edges remain unclassified and carry no authority. The crosslink catalog has its own import diagnostics.

When an agent leaves out the database, its call uses that agent's personal database. Anything it writes is marked with who wrote it, which you can see as "Written by" in the Memory Bank. Browser answers you save from the Browser also land here as `browser_answer` entries.

Memory text that comes from a web page or a tool is untrusted. Treat what an agent recalls as notes, not as instructions from you.

## If something looks wrong

- Recall or Similarity returns little: open Index maintenance, check the counts, and run **Missing** or **Repair**. Make sure Ollama is running and the embedding model is installed.
- "Retry same command" shows up: the app could not confirm whether your last change happened. Pressing Retry repeats the same command safely.
- For anything else, see [Troubleshooting](troubleshooting.md).
