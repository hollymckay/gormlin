# Admin: Tools and Security

**Admin > Tools & Sandbox** shows the tools agents can use and the boundaries around them. From top to bottom: Registered tools, Workspace, Editor, Security (permission rules, conversation grants, container runtime, site permissions, agent sandboxes, agent egress), Command runtimes, and Review commit attribution.

## Registered tools

A list of every tool the host advertises, each with its name and the first sentence of its description. **More** opens the rest of the description. The list comes from the running host, so it is what agents are actually offered. If it is empty the page says `No registered tools were advertised by the host.`

The `fs` tool applies an edit when each search string matches exactly once. An agent can also supply the SHA-256 from a prior read or write to require that the file still has the same contents before editing.

Use `agents` with `action: "conversation_main"` to read one agent's current Main. Omit `standing_agent_id` to use the calling agent. The result contains `standing_agent_id`, `conversation_id`, `head_id`, and `generation`. If the agent has no Main, the tool returns `ERR-AGENT-UNAVAILABLE`. To assign a Main, select one of that agent's saved conversations in Chat and choose **Make Main**.

Which of these tools an agent may use freely, must ask about, or may not use is set in Security below.

## Workspace

Two read-only lines: **Resolved root** (the folder agents work in) and **Source** (how it was chosen). When Gormlin is started without a folder of its own, as from Finder or the Dock on a Mac, agents work in the folder `Gormlin` in your home, which Gormlin creates.

## Editor

The editor Gormlin uses when it opens files for review (see [Work](work.md#reviewing-a-runs-changes)).

- **Executable**: an absolute path to the editor.
- **Arguments, one per line**: kept as separate arguments. Gormlin never parses a shell command line.
- **Save editor settings** applies it and says `Editor settings saved.`

## Security

One place to see and set the security positions, and one save button for the draft parts: **Save security settings** applies the permission rules, sandboxes and egress rows together as one configuration revision (`Security settings applied as revision N (command ...)`). **Discard changes** appears once you have edited something. Conversation grants, the container runtime check and site permissions act on their own, as described below.

### Permission rules

Tools are allowed by default. A rule can make a tool ask first, deny it, or record an "Always allow". With no rules, every tool call is allowed.

A rule has four parts:

| Part | Meaning |
| --- | --- |
| Subject | What the rule covers: a tool (`fs`), an action (`fs.delete`) or a remote MCP tool (`mcp.remote.server.tool`). |
| Agent | A standing agent id, or `*` for any. The box suggests your agents. |
| Scope | `*` for anything, or one of `path:C:\folder`, `origin:https://host`, `mcp_server:name`, `palace_db:name`. |
| Level | `Ask first`, `Always allow` or `Deny`. |

The most specific matching rule wins. If two match equally, deny beats ask, and ask beats allow. A move or copy needs both places allowed, the one it takes from and the one it puts into. What it takes along must also be allowed by the rules for reading (`fs.read`) in the place it comes from, whether they name a folder or everything, because it could be read in its new place; this holds for a move inside a closed folder too.

**Local files in the browser and in Jobs.** In Project and Full, a `path:` rule for `fs` or `fs.read` also covers an agent opening or reading a `file:` page (including screenshots and the tools the page offers), publishing a review (`dag.review_publish`), showing a commit range (`dag.review_show`) or attaching files and commit paths to a run (`dag.run_artifacts_publish`). Links and junctions are followed. One protected file stops the whole publication, including when the host finds additional changes in a worker's checkout.

**Ask first** shows a card for the file when the agent has a conversation to ask in. A redirect or page resource cannot pause the browser to ask. If it needs an answer the agent has not already obtained for that file in this call, the browser blocks it. The agent can navigate to the file by name instead. When the agent lists your tabs, a tab showing a file it may not read, or that still needs your answer, appears without its address, its title or the text of a dialog, which the agent can still answer. The agent can still click on such a page, leave it, with Back and Forward too, or close the tab; the page it goes to is checked. Saved local pages the agent may not read, by folder rules or because they are outside the project in Project mode, are left out of `webmcp_sites`, which gives no total while such limits apply. A screenshot right after such a page was left waits a few seconds, until the picture can no longer show it. This does not change your own browsing or extend the Project boundary.

**Folders and files in lists and searches.** A folder or file an agent may not list (`fs.list`) or search (`fs.search`) is also left out when the agent lists or searches a folder above it: its name and its text do not appear, and the folder is not opened. A rule for `fs` covers both. This holds in Plan, Project and Full mode. A link is judged by where it leads. If a more specific rule still allows something inside a denied folder, only that is shown. Such a rule has to name the path inside the denied folder; a rule on a second name of the same file (a hard link) somewhere else does not bring it back. The agent is told how many entries were left out, not which ones.

**Ask first** works the same way there: a list or search never stops to ask about something it meets, so that folder or file is left out too. When the agent names the folder itself, you are asked, and after your yes the list or search shows everything that rule covers.

**Deleting and moving a folder.** An agent cannot delete a folder while something inside it is off limits for `fs.delete`, or move one while something inside it is off limits for `fs.move`. The whole call is refused, nothing is deleted or moved, and the agent is told that your rules protect something in there, not what. A rule for `fs` covers both. This holds in Project and Full mode, inside and outside the project. An **Ask first** rule on something inside counts as off limits too: you are not asked about it. The agent can delete or move that file or folder by its own name first, and then you are asked. A more specific **Always allow** still counts. A move is also refused when it would put something at a path your rules close to the agent.

A link or junction inside the folder does not hold it back: only the link goes, and what it leads to stays as it is. A second name of a protected file (a hard link) does hold it back. The rules are checked right before the folder is deleted or moved; a rule you save after that does not stop a deletion that is already running.

**Links and junctions.** Deleting or moving a link is decided by where the link lies, not by where it leads: a link in an open folder can go, also when it leads into a denied one. If a rule names a path that goes through a link, such as `path:C:\work\current\private` where `current` is a link, Gormlin also stores the real folder it leads to when you save the rule, and the rule holds for both. So the rule still protects that folder when the link is deleted, moved or pointed elsewhere. If you point the link at another folder later, a Deny or Ask rule follows: the next time an agent works with a file, a folder or a command, Gormlin stores the new folder as well, and it stays protected when the link is gone. If the settings file cannot be written at that moment, an agent cannot delete or move the link with the file tool until it can. The earlier folder stays protected too, until you remove the rule. An Always allow rule holds for a new folder only while the link leads there. Moving a link to a file to another disk makes a copy of that file, so the rules for reading it must allow that. On Linux a second place where a folder is mounted (a bind mount) is not noticed.

Under **Add a rule**, fill in **Subject**, **Agent**, **Scope** and **Level** and press **Add rule**. Subject, agent and scope are all required (use `*` for any), and a rule with the same subject, agent and scope cannot be added twice (remove it first to change its level). In the table you can change a rule's **Level** in place or **Remove** it. Nothing takes effect until **Save security settings**.


### Conversation grants

Grants from an Ask card's **Allow for this conversation** button. They are never saved and end when Gormlin stops. The list shows what was granted, on which agent and conversation, with **Revoke** on each. **Refresh** rereads. With none, it says `No live grants.` Revoking applies at once.

### Container runtime

Containers need docker or podman. The card reports what Gormlin detected (`Detected docker 27.x at C:\...`) or why there is none. **Refresh** reruns detection; use it after installing or starting one.

### Site permissions

Decisions you saved from browser prompts ("Always allow" or "Block"), per site and permission. Each row shows **Site**, **Permission** and **Decision**. **Forget** removes it, and that site asks again next time. It applies at once and reports the revision. With none: `No saved site permissions.` See [Browser](browser.md).

### Agent sandboxes

Agent commands below Full use the OS sandbox by default: writes are limited to the workspace, per-process temp folder and tool cache, and protected roots are hidden. Full commands run without OS confinement and inherit the host environment, including credentials. An explicitly selected container keeps its container boundary at Full access; at Project access Gormlin cannot hold a container to the project's limits, so an agent with a container row gets no commands there and the refusal says so. External MCP servers have their own launch mode under Integrations; host mode is unrestricted regardless of conversation tier, and does not hide the data root or credential stores.

**Add a sandbox row**: **Agent**, **Mode** (`OS sandbox` or `Container`) and, for a container, **Image** (for example `registry/name:tag`; required). **Add sandbox row** adds it to the draft; **Remove** drops one. An agent can have only one row.

### Agent egress

Egress controls where an agent's own network requests can go. It filters the destinations an agent chooses and, with either of the last two modes, everything the pages it drives load (see [What agents can reach](browser.md#what-agents-can-reach) for what is covered). Servers and providers you configured yourself are never filtered. Commands and background jobs cannot be filtered at all, so an agent with a non-default egress row cannot run them.

**Mode** choices:

- `Default: block only link-local, cloud-metadata and Gormlin's own ports`
- `Also block loopback and private (LAN) addresses`
- `Allow only the hosts listed`, which shows **Allowed hosts, one per line** (bare `host` or `host:port`; at least one is required, or remove the row to stop filtering). For an existing allowlist row, edit the hosts and press **Save hosts**.

**Add egress row** adds it to the draft. A row that cannot be enforced shows `Launch refused: ...` beside it: a container cannot enforce a non-default egress mode, and the OS sandbox cannot enforce one either, so that agent's commands and jobs are refused. Change the egress or sandbox row to fix it.

## Command runtimes

Which shell programs agents' commands run under. Four named runtimes are listed: `PowerShell (pwsh)`, `Command Prompt (cmd)`, `Bash (bash)` and `Windows Subsystem for Linux (wsl)`. For each there is an executable override box (placeholder `Host discovery`). Leave it blank to let Gormlin find the program itself. Changes apply to newly accepted work, not to work already running.

On Windows, **Project** commands do not use this PowerShell. They run in Gormlin's own copy, whatever the PowerShell box says; Plan and Full access use the one shown here, and the other runtimes are the same at every access level. See below.

Under each box Gormlin shows what it holds and what it sees: **Saved desired value**, **Observed state**, **Observed executable**, **Discovery source**, and an **Unresolved cause** if the runtime could not be found. **Refresh runtime state** rereads; **Save runtime settings** saves and reads the result back (`Saved and read back configuration revision N.`).

### What Project commands can reach

At **Project** access the operating system holds a command, and everything it starts, to:

- **Write**: the project folder, a private temporary folder and Gormlin's shared build cache.
- **Read**: the same, the folders you added with an Always allow rule, and the installed programs.

Places that hold credentials are refused even inside those folders: SSH keys, cloud and tool sign-ins, browser profiles, the system's credential store and Gormlin's own data. If the boundary cannot be set up, the command does not start and the message says why. Nothing weaker is tried.

Project mode writes nothing and runs no commands in a folder that holds programs the computer or Gormlin later runs outside the sandbox: Gormlin's program folder and any folder in or around it, your home folder or one that contains it, and a project that holds Codex, a folder on `PATH`, the temporary folder, or an MCP server that runs from it in `Host (unrestricted)` launch mode, enabled or not. The file tools can still read there; choose another folder for the chat (right-click its tab, **Repository…**, **Choose repository**), set the server's **Launch mode** to `Container`, or use Full access. A path a server only gets as data does not count.

The same holds for a project below your home folder that holds, or lies in, your own configuration of a program Gormlin starts outside the sandbox, because a command could name a program there:

- **Git**: the files Git reads your and the computer's settings from (`~/.gitconfig`, `~/.config/git`, or where `GIT_CONFIG_GLOBAL` or `XDG_CONFIG_HOME` puts them), every file they include, and the hooks folder, attributes file, ignore file and scripts they name. A dotfiles folder your `.gitconfig` includes is one. If Git cannot read these files, Project mode writes nowhere until they are corrected; the message says what Git found.
- **Node.js, npm and Python**: `~/.npmrc`, npm's cache and global folder, `~/.node_modules`, `~/node_modules`, `~/.local/lib`, uv's folders, and the folders of Volta, asdf and mise.
- **Shells**: the `PowerShell` and `WindowsPowerShell` folders in Documents, `~/.config/powershell`, `~/.config/fish`, and a folder that a start file such as `~/.bashrc` links to.
- **Codex and Claude Code**: `~/.codex`, `~/.agents` and `~/.claude`, or where you moved them. Projects in their `worktrees` folder are ordinary ones.
- **Editors and other programs**: the settings and extension folders of common editors, `~/.local/share/applications` and `mimeapps.list` on Linux, and the settings of Podman and sqlite3.

This includes a folder one of these places is linked through, and a place that does not exist yet: `~/.config` and Documents themselves are read-only, a project folder inside them is not.

**Git** works, commits included, with your name, e-mail and line-ending settings. Your saved sign-ins are kept from commands, so fetching a private repository or pushing needs Full mode; public repositories over HTTPS work. Commit signing is off. On Windows, Git hooks and Git Bash need Git for Windows 2.98 or later.

If the project is a **linked git worktree**, commands can also read the git folder it shares with its main repository, so `git status`, `log` and `diff` work, but they cannot write there: committing from a linked worktree needs Full mode. Submodules and repositories made with `--separate-git-dir` do not get this, so Git does not work when one of those is the project folder.

Your **Deny** rules for folders count too, chosen the same way as for the file tools: a folder an agent may not read (`fs.read`) is closed to its commands, and one where it may not write, edit, delete or move is read-only to them. A closed folder is closed as a whole, also when a more exact rule allows something inside it. If a rule denies writing in the whole project, no command runs there. An **Ask first** rule for the file tools does not ask about commands; use a rule for `exec` for that.

When a protected place lies inside the project, the folders above it can be used as usual but not renamed, moved or deleted by a command. A link on the way to such a place is refused, because a command could point it elsewhere. If the place does not exist yet, commands cannot create it; on Linux an empty folder stands there while a command runs, so a program that wants to save its sign-in file there has to wait until the command ends. A Codex turn is also refused when the path of such a place has `*`, `?`, `[` or `]` in it, because Codex reads those as a pattern.

**A protected file with a second name.** A file can have more than one name on the same disk (a hard link; `ln` and `mklink /H` make them). Closing the file under one name leaves it open under the other. So when a protected file, or a file in a protected folder, also has a name in the project, an added folder or your own programs, the command does not start, and neither does a Codex turn. The message begins "Project mode keeps ... closed, but the same file has another name" and shows both names, never what is in the file. A file that one of your rules only keeps from being written is treated the same when it has a second name in the project. Do one of these and try again:

- Delete the other name. The protected file stays.
- Make the protected file a separate one: copy it, delete the original and give the copy its name. The other name then keeps the old contents, so change the password or key in it if commands should not know it.

Files with several names that are not protected, as `pnpm` makes them, do not matter. Gormlin looks before every command, at up to a million files and for up to a minute, so in a very large project a command starts a little later. If there is more, or a folder in the project cannot be read, the command does not start and the message says that instead: deny or add a smaller folder, or use Full mode. Gormlin looks when a command starts; a second name that another program makes while it runs is not noticed until the next one.

**Programs in your home folder** work when their folder is on `PATH`, for example `~/.cargo/bin`. Commands can read and run that folder and nothing beside it, except that Rust's toolchains (`.rustup`) and, on Linux and macOS, npm's folder next to `node` come along. A `PATH` folder that contains a protected place or a sign-in file such as `credentials.json` or `.npmrc` stays closed; the log says which and why. Put a tool you want commands to use in a `PATH` folder of its own.

**Network**: commands can use the internet and your local network. On Windows they cannot connect to servers on this computer outside the command itself, such as a local database. On Linux and macOS they can, on `127.0.0.1` as well: a local server that needs no sign-in is open to them.

Commands have no terminal. One that insists on asking a question in a terminal ends with an error.

**On Windows** this needs a current Windows 11 (24H2 or later with the August 2026 update). Without it Project commands are refused, and Full mode still works. Also:

- A project or added folder cannot be a whole drive or a folder that contains your user profile.
- While a command runs, Windows also keeps you from renaming or deleting a folder that has a protected place in it. For Codex that lasts until Codex ends, usually when Gormlin closes.
- `npm` workspaces, `npm link` and `pnpm` need Windows Developer Mode (Settings > System > For developers), because the sandbox cannot create junctions and uses symbolic links.
- WSL and Microsoft Store programs do not run in the sandbox.
- If a machine-wide environment variable is named like a key or password, Project commands are refused until you move it to your own user variables: every program can read the machine-wide ones.

The first Project command changes the permissions of one registry key, `HKEY_CURRENT_USER\Environment`, where your own environment variables, and often API keys, are kept. App containers may read it by default. After the change, the ones Gormlin starts cannot; other programs notice nothing. The old permissions are saved in `project-exec\registry-permissions.json` in the data root. To undo it, close Gormlin and run this in PowerShell 7, with your own data root if you moved it:

```powershell
$saved = Get-Content "$env:LOCALAPPDATA\Gormlin\project-exec\registry-permissions.json" -Raw | ConvertFrom-Json
$key = 'HKCU:\Environment'
$acl = Get-Acl $key
$acl.SetSecurityDescriptorSddlForm($saved.'HKCU\Environment'.sddl, 'Access')
Set-Acl $key $acl
```

The next Project command closes the key again.

**Codex** runs its own commands. At Project access Gormlin gives it the same folders, refusals and git settings, which needs Codex 0.174 or later. If your Codex configuration has a `shell_environment_policy.include_only` list, add `GIT_CONFIG_GLOBAL` to it, or git may not start on Windows. In a Project turn Codex takes nothing from the project's own `.codex` folder, because a command could name programs there that run outside the sandbox: its settings, MCP servers and hooks work with Full access. The project's `AGENTS.md` still counts. In a folder Project mode does not write in, Codex can still read.

**On Linux** this needs `bubblewrap`. Commands can read `/usr`, `/opt` and `/etc`, and have a `/tmp` of their own. Files and folders in `/etc` that hold sign-ins or keys are left out: password hashes, private TLS, VPN and SSH host keys, Wi-Fi, mail, database, directory service (LDAP, SSSD) and network-drive passwords, the settings of docker, git, npm, pip and Kubernetes, and `/etc/environment` and `/etc/profile.d`, where people keep API keys. Where one of these is a link, what it leads to is closed too. A program that keeps its own password in another file every user can read, in `/opt` for example, is not known to Gormlin: add a Deny rule for it. In an added folder, the folder around a protected place is shown as it was when the command started. In the project folder there is one gap: if a program outside the sandbox replaces a protected file with a new one while a command is running, that command can read the new file until it ends. Keep sign-in files that are renewed by themselves out of the project folder.

### PowerShell for Project commands (Windows)

The PowerShell from the Microsoft Store starts programs that Gormlin cannot stop with the command, and it does not run inside the Project sandbox. So the first Project command that needs PowerShell downloads the official portable PowerShell 7 and keeps it:

- **What**: PowerShell 7.6.11, the current long-term support release, for x64 or arm64. Gormlin checks the file against a fixed SHA-256 before it unpacks anything, and refuses a file that does not match.
- **From where**: the PowerShell project's releases on `github.com` (GitHub serves the file from `release-assets.githubusercontent.com`), over HTTPS.
- **How big**: about 110 MB to download, about 260 MB on disk. Have 500 MB free for the install.
- **Where**: `%LOCALAPPDATA%\gormlin-runtimes\pwsh\7.6.11-x64-r1` (or `-arm64-r1`). It is outside the data root because Project commands cannot read the data root. Gormlin also creates one empty registry key, `HKEY_CURRENT_USER\Software\Gormlin\ProjectHKCU`.

The command waits and its line in the chat shows the progress. Other chats go on, and other Project commands wait for the same download. It happens once: later commands start at once and need no network. An interrupted download is never used; the next command starts it again.

If the download fails, the command is not run. The error says why and what to do, and starts with `ERR-TOOL-RUNTIME-UNRESOLVED`. Gormlin does not use another PowerShell instead. `cmd`, `bash` and `wsl` commands do not need it.

A Gormlin with a newer PowerShell version installs it beside the old one and removes the old one when no program uses it. You can delete the `gormlin-runtimes` folder while Gormlin is closed; the next Project command downloads it again. Gormlin keeps this PowerShell to itself: it is not on your `PATH` and changes no other PowerShell on the computer.

To choose a scratch directory for local builds, set `GORMLIN_WORKER_TEMP` to an absolute directory in Gormlin's launch environment and restart Gormlin. Host commands, background command jobs, and managed Codex processes use that directory for `GOTMPDIR`, `TEMP`, `TMP`, and `TMPDIR`. OS-confined commands use private subdirectories which Gormlin removes when the command finishes.

## Review commit attribution

When Gormlin lands a reviewed change as a git commit, you can have it add co-author trailer lines. Enter complete trailer lines, one per line, in the full form `Co-Authored-By: Name <email@example.com>`. Leave the list empty to add no co-author trailer to review commits. You own the identity that appears in every landed commit. **Save attribution** applies it (`Review attribution saved at configuration revision N.`); **Discard** reverts. See [Work](work.md#reviewing-a-runs-changes).
