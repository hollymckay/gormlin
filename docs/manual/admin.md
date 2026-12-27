# Admin

Admin is where you set Gormlin up and look after it: accounts, agents, defaults, limits, security, integrations and diagnostics. It is a permanent tab in the stage tab bar.

Admin has a rail of sections on the left and the open section on the right. The sections, in the order the rail shows them:

| Rail entry | What it is for | Page |
| --- | --- | --- |
| General | Defaults every agent inherits, memory-palace paths, browser defaults, logging, thinking, sessions, text size, context compaction | [General and Sessions](admin-general.md) |
| Providers | Your accounts with AI providers | [Providers and Credentials](admin-providers.md) |
| Agents | Standing agents, their instructions, and their heartbeats | [Agents and heartbeats](admin-agents.md) |
| Team channels | Not shown in this build | [Agents and heartbeats](admin-agents.md#team-channels) |
| Sessions | Which conversation is open, and the durable conversation list | [General and Sessions](admin-general.md#sessions) |
| Memory Bank | Browse and edit the Palace | [Memory](memory.md#admin--memory-bank) |
| Tools & Sandbox | Registered tools, workspace, editor, Security, command runtimes, review commit attribution | [Tools and Security](admin-tools.md) |
| Secure browsing | Single sign-on and which sites secure tabs may open | [Secure browsing](admin-secure-browsing.md) |
| Integrations | Web search key, Palace tool faces, Palace profiles, route pools, Microsoft 365, MCP servers, Discord, skills directories | [Integrations](admin-integrations.md) |
| Credentials | The credential references behind your accounts | [Providers and Credentials](admin-providers.md#credentials) |
| Diagnostics | Recent problems, build and host, debug modules, storage and the settings file | [Diagnostics and Runs](admin-diagnostics.md) |
| Storage | When old jobs and conversations are archived, when archived ones are deleted, how much room each takes, and a Run now button | [Storage](admin-storage.md) |
| Usage & limits | Request, time and money ceilings, and published model prices | [Usage and limits](admin-limits.md) |
| Alerts & Ceilings | Which events reach you, and the state of each ceiling | [Usage and limits](admin-limits.md#alerts--ceilings) |
| Runs & worker controls | Holds, job runs, stop diagnostics <!-- docs-check: could not find a "Stop diagnostics" control in code (searched frontend/src/admin, frontend/src/dag, frontend/src/jobs and internal/; the name appears only in the Admin search index) -->, command jobs | [Diagnostics and Runs](admin-diagnostics.md#runs--worker-controls) |

Other entries in Admin open from elsewhere in Gormlin too (the setup wizard, the Usage view, the Board). Those are noted where they come up.

## The rail

- Click a section name to open it. The open section is highlighted.
- The rail also works from the keyboard. Tab moves into the rail once; the up and down arrow keys, Home and End move between sections; Enter or Space opens the focused one.
- **Providers** shows a number badge: how many provider accounts exist.
- **Diagnostics** shows a red badge with the number of problems you have not yet seen (for example `3`). Opening Diagnostics marks the problems it shows as seen.
- A small dot beside **General** or **Agents** means that section holds edits you have not saved.

## Search settings

The box at the top of the rail is labelled **Search settings**.

1. Type part of a setting's name, for example `Embedding`, `Brave`, `Homepage` or `Container`.
2. The rail narrows to the sections that contain it. A section matches if its own name contains your text, or if one of the settings, headings or labels listed for that section does. Matching ignores upper and lower case.
3. Click a section. It opens and scrolls to the first heading or label on that page whose text contains what you typed, and marks it.
4. If nothing on the page matches, a quiet message says `No setting named “...” is on this page.`

A screen reader hears how many sections match ("3 of 14 sections match"). Clear the box to see every section again.

Search finds names, not values: it will not find a model id or a path you typed into a field.

## How saving works in Admin

Most Admin panels edit a draft and then ask you to save. The same rules hold nearly everywhere:

- Nothing is applied until you press the panel's save button (**Save changes**, **Save pool**, **Save security settings** and so on). Choosing an option in a list or typing in a box only changes the draft.
- Every saved change becomes a new configuration revision. Some panels name the revision it landed as (for example `Directories saved at configuration revision 41.`); others just confirm the save. A change that was not applied is explained plainly, and your draft is kept so you can fix it.
- If the configuration changed under you (a hand edit of `gormlin.json`, or another Admin panel), a panel holding unsaved edits keeps them rather than replacing your work; **Discard** throws them away and shows the saved settings again.
- Changes take effect live, without restarting Gormlin, unless the field's help text says otherwise (for example **Database directory** applies at the next start).
- A few controls act on the spot rather than waiting for a save: the **Text size** fields, **Refresh** buttons, Enable/Disable/Reconnect on an MCP server, **Revoke** on a conversation grant, and **Forget** on a site permission. Most say what they did when they finish.

## Your settings files and the file notice

Gormlin keeps its settings in two plain-text files in the data root (where that is: [Install](install.md#where-your-data-lives)):

- `settings.json` is written by Gormlin whenever you save in Admin.
- `gormlin.json` is yours. Gormlin reads it and never writes it. A key in `gormlin.json` replaces the same key from `settings.json`.

Gormlin watches `gormlin.json`. When you edit and save it, the changes that can be applied are applied live, without a restart, and a notice appears at the top of the Gormlin window, whichever tab you are on:

| Notice title | What happened |
| --- | --- |
| Settings file applied | Every change in the file landed. This confirmation goes away by itself after a few seconds. |
| Settings file partly applied | Some keys landed and some did not. |
| Settings file not applied | Nothing in the file could be applied. |
| Settings file rejected | The file as a whole was refused. |
| Settings file unreadable | The file could not be read (for example a syntax error). |
| Settings file waiting | The file has been seen but its result is not known yet. |
| Settings file has ignored keys | The file is current but contains keys Gormlin does not use. |

When keys were skipped, the notice has a **N settings not applied** line you can open; it lists each key and the reason, and the path of the file. Notices other than a clean apply stay until you press **Dismiss** (the same notice does not come back after you dismiss it).

A key that changes where the data root is cannot be changed live from the file; it is reported as not applied.

The same last result is shown permanently under **Admin > Diagnostics > Storage and settings file > Settings file (gormlin.json)**. See [Diagnostics and Runs](admin-diagnostics.md#storage-and-settings-file).

Launch flags (see [Install](install.md#command-line-flags)) only seed the starting configuration. A later change in Admin or in `gormlin.json` wins; the flag is not applied again.

## See also

- [Providers and Credentials](admin-providers.md) to connect your first account.
- [Auto routing](auto-routing.md) for what route pools use to pick a model.
- [Troubleshooting](troubleshooting.md) when something in Admin does not behave.
