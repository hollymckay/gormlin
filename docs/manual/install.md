# Install and first run

Gormlin is built from source on your own machine. This page covers building it on Windows, macOS and Linux, where Gormlin keeps your data, what happens the first time it opens, and every command-line flag.

## Which version you have

Run `gormlin --version`. It prints one line and exits without opening a window:

```
gormlin version 0.9.677+30750bc7
```

The version has the form `MAJOR.MINOR.PATCH+<commit>`. MAJOR.MINOR come from the most recent `v*` tag in the source, PATCH is the number of commits since that tag, and the 8-digit commit is build metadata. A `.dirty` suffix after the commit means the source had uncommitted changes when it was built. The same string is in the window title ("Gormlin <version>") and in the build information Gormlin records in its logs.

## Build prerequisites

Every platform needs Go 1.26.x, Node.js with npm, and a C toolchain. The build scripts download the pinned browser runtime (CEF) and the frontend packages, so the first build needs network access.

| Platform | You need |
| --- | --- |
| Windows | PowerShell 5.1 or later, Go 1.26.x, Node.js/npm, a GCC toolchain on `PATH` (or set `GORMLIN_CC` to it) |
| macOS | An Apple Silicon (arm64) Mac, macOS 13.0 or newer, Go, Node.js/npm, and the Apple command-line tools. The script checks for `go npm node curl tar shasum ditto plutil rsync sips iconutil codesign` and stops at the first one missing. |
| Linux | x86-64 only. Go 1.26.x, Node.js/npm, `gcc`, `g++`, `pkg-config`, `curl`, `tar`, `sha1sum`, `sha256sum`, and the X11, Xext and GLib development packages |

The Go module asks for Go 1.26.11. With the default `GOTOOLCHAIN=auto`, an older 1.26 `go` downloads and switches to it.

## Windows

From the repository root, in PowerShell:

```powershell
powershell -NoProfile -File .\tools\build.ps1
```

The script runs `npm ci`, builds the frontend, fetches CEF and builds the host. The result is `dist\gormlin.exe`, with the browser runtime beside it in `dist\cef`. Keep the two together. Everything the build printed, each tool's own output and errors included, is kept in `build.log` beside the executable (`dist\build.log`); the script's last line names it, and the next build to the same place replaces it.

To build somewhere else, pass `-OutputPath`; its folder is created if it is missing, and `build.log` goes there too:

```powershell
powershell -NoProfile -File .\tools\build.ps1 -OutputPath C:\build\gormlin.exe
```

To start Gormlin, double-click `dist\gormlin.exe`, or pin it to Start or the taskbar and start it there. Only the Gormlin window opens: no console window and no second taskbar button. Clicking a Gormlin notification, or a link while Gormlin is your default browser, opens it the same way. Without `--data-root`, it opens the profile named by the [profile selector](#the-profile-selector), or else the standard data root.

From a terminal, `dist\gormlin.exe` prints its output and log lines in that terminal. It is a windowed program, so at an interactive Command Prompt or PowerShell prompt the prompt comes back at once and its lines appear after it. A batch file, `cmd /c` and Git Bash wait for it and get its exit code. In PowerShell, `> file`, `*> file` and `$x = & dist\gormlin.exe ...` capture nothing; send its output into a pipeline instead, for example `dist\gormlin.exe --version | Write-Output`, `... 2>&1 | Tee-Object run.log`, or use `Start-Process -Wait -NoNewWindow` with `-RedirectStandardOutput`. Those wait for it and set `$LASTEXITCODE` (or the process's exit code).

`run-gormlin.cmd` in the repository root starts `dist\gormlin.exe` from a terminal with the same data root a double-click opens (`--data-root` if you add it, then the profile selector, then the standard data root) and passes along anything you add on its command line. It waits for Gormlin to quit and returns its exit code. If `dist\gormlin.exe` is missing it prints `Gormlin build is missing: <path>` and stops.

## macOS

Gormlin on the Mac is built on the Mac. There is no prebuilt download.

If you are working from the source zip (named like `Gormlin-Mac-Source-<branch>-<commit>-<timestamp>.zip`):

1. Extract it on an Apple Silicon Mac running macOS 13.0 or newer.
2. Open Terminal and change into the extracted `Gormlin-Mac-Source` folder.
3. Run `sh tools/build-macos.sh`.

From a normal checkout, run `./tools/build-macos.sh` in the repository root. Either way the script builds the frontend and host and writes `dist/Gormlin.app`. It ends by printing `Launch with: open <path>`:

```sh
open dist/Gormlin.app
```

If `dist/Gormlin.app` already exists, the script keeps the old one as `dist/Gormlin.previous.<timestamp>.<pid>.app`. When you copy the app into Applications and Finder asks, choose Replace; keeping both leaves the old build at the path that launches.

### Gatekeeper's first launch

The app is ad-hoc signed for local use. It is not signed with a Developer ID and is not notarized. An app you built on the same Mac usually opens normally. An app that arrived by download, AirDrop or a copied zip carries a quarantine mark, and macOS will refuse it. On macOS 15 and later, Control-click then Open no longer offers a way around that. Use one of these:

- Try to open the app once. Then open System Settings, go to Privacy & Security, find the message about Gormlin and choose **Open Anyway** (it asks for an administrator password). Open the app again.
- Or remove the quarantine mark once in Terminal:

  ```sh
  xattr -dr com.apple.quarantine /Applications/Gormlin.app
  ```

### Keychain and the browser profile

Gormlin's built-in browser protects its cookies and saved logins with a key in your login Keychain. Gormlin keeps its own copy of that key and recreates the Keychain item itself each time it starts, so rebuilding the app should not make macOS ask for your login password again. Each data root has its own key.

If Keychain prompts appear anyway, or you want the browser profile not to touch the Keychain, launch with `--browser-mock-keychain`:

```sh
open dist/Gormlin.app --args --browser-mock-keychain
```

With that flag the browser profile uses Chromium's mock Keychain: a fixed key, which means the cookies and logins in that profile are effectively stored in plain text. Use it knowingly. The flag is refused on Windows and Linux. The startup log line `cef.host.start` records which store is in use.

## Linux

Run the script from the repository root on Linux x86-64 (WSL2 on Windows also works):

```sh
./tools/build-linux.sh
```

The script builds inside a disposable copy of the source under `~/.cache/gormlin-linux-build-<timestamp>-<suffix>`. When it finishes it prints `Built portable directory: <path> ...`. That directory holds the `gormlin` executable, its `cef` runtime and the licenses. Run `gormlin` from the directory it printed. It looks for a Go toolchain at `$GORMLIN_LINUX_GO`, then in `~/.cache/gormlin-linux-prep/toolchains/go1.26.0/bin/go`, then on your `PATH`; any `go1.26.x` is accepted.

The browser profile's password store on Linux is the desktop Secret Service (GNOME libsecret). If no Secret Service is running, Gormlin falls back to Chromium's basic store and records why in the `cef.host.start` log line.

A source tree that came from `git archive`, rather than a real git checkout, needs a `MAC-SOURCE-MANIFEST.txt` file at its root carrying the version; `build-linux.sh` refuses a missing or malformed one. `docs/BUILDING.md` in the source has the two commands that produce it.

## Where your data lives

Everything Gormlin keeps lives under one folder, the data root:

| System | Default data root |
| --- | --- |
| Windows | `%LOCALAPPDATA%\Gormlin` (falls back to `<your home>\AppData\Local\Gormlin`) |
| macOS and Linux | `~/.gormlin` |

On Windows, two folders lie outside it, both under `%LOCALAPPDATA%`: `gormlin-sandbox-cache` (build caches of sandboxed commands) and `gormlin-runtimes` (the PowerShell that Project commands use; see [Tools and Security](admin-tools.md#powershell-for-project-commands-windows)).

Gormlin creates it on first run. It is plain files you can read, copy and back up with Gormlin closed. These are the parts you will meet:

| Path under the data root | What it holds |
| --- | --- |
| `settings.json` | Your settings, written by Gormlin |
| `gormlin.json` | Your own overrides, written by you and never by Gormlin. A key inside a section of `gormlin.json` replaces the same key of `settings.json`. |
| `jobs/<kind>/<id>.json` and `jobs/<kind>/<id>.log` | One record and one output log per [job](work.md), in a folder per kind of job (`command`, `child`, `dag`, `goal`, ...) |
| `usage/<YYYY-MM>.jsonl` | The usage log, one file per month: one line per provider request with its account, model, tokens, estimated cost and outcome, why the provider ended the turn when it said (`stop_reason`), for Ollama on this computer where Ollama said the model ran (`destination`: `local` or `remote`), and the request's place in its chat (`generation`, `dispatch_ordinal`), which the context meter uses to order requests instead of the clock |
| `transcripts/` | Conversation history, appended as JSON Lines, one file per conversation |
| `logs/` | `gormlin.log.jsonl` (the diagnostic log), `cef.log` (the browser), `jobguard.log.jsonl` (job processes), and goroutine dumps when you ask for them. See [Troubleshooting](troubleshooting.md). |



### Choosing another data root

Start Gormlin with `--data-root <folder>` to use a different folder, for example a throwaway one for a trial:

```
gormlin --data-root D:\gormlin-trial
```

Gormlin decides the data root in this order: `--data-root`, then the profile selector file (below), then the default for your system.

### The profile selector

If you launch without `--data-root`, Gormlin looks for a file named `.gormlin-default-profile` in your home folder. If it exists, it must be a small regular file (4096 bytes or less) whose only content is the absolute path of an existing Gormlin data root folder. Gormlin then uses that folder as if you had passed `--data-root`. Nothing in that profile is changed or moved. If the file is empty, names a relative path, or names a folder that is missing, Gormlin does not start; it reports the problem with the stage name `profile-selector` and exits with code 1.

### Moving an existing profile

`--adopt-profile-from <folder>` copies an existing Gormlin data root into the launch data root, once:

```
gormlin --data-root D:\gormlin --adopt-profile-from C:\old\profile
```

The source is only read, never changed, so close the application that owns it first. If the destination already holds an initialized profile, Gormlin leaves it exactly as it is and starts with it. The source and destination folders may not overlap. If the source is not a folder, or the copy fails, Gormlin does not start. Nothing is searched for: a profile is copied only when you name it.

## Upgrading a Jobs profile

Older job files do not say which finished jobs still owe a result, a cancellation or other work. Before starting this build on an older profile, quit Gormlin, back up the entire profile and keep the previous binary. Run the **new** binary from a terminal:

```text
gormlin --prepare-job-recovery
```

Use `--data-root <folder>` with that command if you normally specify a profile. No other flags are needed. The command requires exclusive access. It sorts files left directly in `jobs/` and `jobs/archive/` by job kind. It also recovers jobs left in `.jobs-bulk`, `.archive-bulk` or an archive carried inside a kind folder, even if the old move plan is gone and new jobs have been saved. If two copies of a job conflict, it stops and keeps both. It then files older archives by month (except commands), reads retained jobs including archives to build indexes, and exits without opening a window, starting workers or delivering results.

A log, action history or stamp with no job file does not stop the upgrade. Preparation keeps these loose files in `jobs/.leftovers/` or `jobs/archive/.leftovers/` rather than guessing which kind owned them. Review them on the [Board under Archived jobs](work.md#archived-jobs).

An interrupted folder move can also carry temporary files from unfinished writes or other regular files such as `.DS_Store`. Preparation saves these outside Jobs, under their original paths in a new `jobs-preserved-<number>/` folder in the data root. The terminal reports the folder name. For example, `jobs/.archive-bulk/.abc.archived.123.tmp` stays at that same path inside the new folder. Gormlin does not use these files as jobs or stamps. A malformed job file still stops preparation.

Normal startup checks the indexes instead of searching for old files or resuming an upgrade. If Gormlin asks for preparation, run it even if you prepared the profile with an earlier build: that build could have missed jobs after a failed move. A fresh profile with no `jobs/` folder needs no preparation.

Wait for `prepared job recovery` and exit code 0 before starting normally. If preparation fails, correct the reported cause and run it again with Gormlin closed. Keep the pending marker, any folder move plan and the files it moved in place for the retry. Do not create an empty index: that can hide unfinished work. If you roll back, restore the matching profile backup with Gormlin closed; running an older writer can invalidate the new indexes.

## First run

On a fresh data root Gormlin opens a setup conversation. The left side explains that setup is **SKIPPABLE** and that it can be opened again from Admin; chat needs a provider connection and a model choice before it can send a message. Setup has these steps, with **Skip setup** at the bottom of every one. If you close Gormlin before setup is finished or skipped, the next start goes on with it, with the account you connected already chosen:

1. **Connect an AI service.** Under "Which AI service do you have?" pick one from the list; nothing is chosen or checked on screen before that: Claude subscription, Claude API, OpenAI Codex, OpenAI API, Gemini API, Ollama Cloud, Ollama, or one of the OpenAI-compatible hosts. A chip beside the list says how it is billed, for example "billed to your plan", "billed per token" or "no per-token cost". Subscription and API routes are separate choices with different billing, so pick the account you mean. If Gormlin finds an existing account for the route it offers to continue with it, or **Set up a different account**. For key-based routes, paste the key into the key field. For routes that need another program (Claude Code, Codex, Ollama), setup tells you what is missing, and for Claude Code and Codex shows exactly what an install would run before you approve it. If Ollama is not on this computer, this first page says **Ollama is not installed** and offers **Install Ollama** or **Not now**, whichever service you pick; step 3 is then already answered. **Sign in with ChatGPT** opens your browser and has no time limit. **Verify**, **Sign in** and **Check again** appear as needed. [Accounts](accounts.md) covers the routes in detail.
2. **Choose a starting model.** Under "Which model do you want to start with?" pick from the models the account offers (**Refresh models** re-reads the list), then press **Continue**. Routes with more than one execution mode also show an **Execution mode** choice (Chat or Native agent). Beside the agent's **Display name**, "What should Prime call you?" (with your agent's name in it) asks for the name your agents should use for you; it is optional, accepts letters in any script, spaces, apostrophes and hyphens, and can be changed later under [Admin > General](admin-general.md#you). A new profile also gets a memory database called `about`, where your agents keep their notes about you; it is listed under [Admin > Integrations, Palace bootstrap profiles](admin-integrations.md#palace-bootstrap-profiles) as the profile `setup`, and you can route the about role elsewhere there. A profile that already existed is left as it was.
3. **Finding by meaning.** "Should Gormlin also find things by meaning?" Gormlin's [memory](memory.md) finds notes by exact words; for finding them by meaning, setup uses the free program Ollama and an embedding model (`qwen3-embedding:0.6b` by default, about 640 MB). The page says what is missing and asks once: **Install Ollama**, **Download it** (Ollama answers, the model is missing) or **Start Ollama** (installed, not running), each beside **Not now**. Where Gormlin installs Ollama, Ollama then runs on this computer and does the search there. You can use Gormlin without it. **Exactly what happens** lists the steps before you agree. While it runs you can press **Stop**, or **Continue** and let it go on. When nothing is missing, or Gormlin cannot add it on this computer, the page is left out. The last page says in one line what you chose. You can do the same later in **Admin > General > Memory palace**, which also shows the server, the model and the setup history. On a Mac, Ollama goes into the Applications folder, or into the Applications folder inside your home folder when your account may not write to the first one; the page says which. An Ollama started by Gormlin runs while Gormlin is open. Whenever Gormlin starts and memory search or an Ollama account uses the Ollama on this computer, Gormlin starts it if nothing answers there; an Ollama that already runs is left alone. If it stops while Gormlin is open, press **Start Ollama** there. On Linux and Windows it uses the configured local HTTP address and port. If the configured endpoint needs HTTPS, a proxy path or an unsupported local address, start that endpoint separately. On macOS, start a custom-address server separately. If a setup was interrupted, Setup history in Admin lists it with **Mark as reviewed**, and a setup process that may still be running can be stopped there. A model listing is not a test of whether the model can produce embeddings.
4. **Page accessibility.** "Use automatic page accessibility?" saves a default for automatic page accessibility transforms and generated image alt text. Choose **Accept** or **Decline**.
5. **Open Gormlin.** Press **Open Gormlin** to go to Chat. The button waits until the chosen model is saved; if that fails, setup says so and offers **Try again**. If another preference save fails, a message with a **Retry** button appears at the top of the workspace; nothing retries by itself.

Finished steps in the rail are buttons: press **AI service** or **Primary agent** to go back and change that choice.

## Command-line flags

Flags go after the program name, for example `gormlin --data-root D:\trial`. `--version`, `--debug-list` and `--help` print and exit. Exit codes are 0 for success, 1 for a boot or shutdown failure (the cause is printed on stderr), and 2 for a command-line mistake. On Windows, see [Windows](#windows) for how a terminal shows this output and how PowerShell captures it.

### General

| Flag | Meaning |
| --- | --- |
| `--version` | Print `gormlin version <version>` and exit. Needs no window or browser. |
| `--default-browser <mode>` | `status`, `register`, `unregister` or `make-default`: report or change the operating-system browser registration, print what was observed as JSON and exit. |
| `--data-root <folder>` | Use this data root instead of the default or the profile selector. |
| `--remote-listen <host:port>` | Also serve the application to a browser at this HTTP address. The log line `remote listener serving` gives the URL it bound. |
| `--adopt-profile-from <folder>` | Copy an existing Gormlin profile into the launch data root; the source is preserved and an initialized destination is left alone. See [Moving an existing profile](#moving-an-existing-profile). |
| `--restart-running` | Ask the app already running on this profile to quit, then start this build once it has let go of the profile. Refused with `--no-window`, `--dump-transcript`, `--adopt-profile-from` or a notification or link argument, and refused when this build has no usable browser engine. |
| `--debug <modules>` | A comma-separated list of debug module names, or `all`. Written bare, with no value, it prints usage instead of turning anything on. Unknown names are rejected. Details in [Troubleshooting](troubleshooting.md). |
| `--log-level <level>` | `trace`, `debug`, `info`, `warn` or `error` (default `warn`). Seeds the logging Level setting like `--debug` seeds the module list; Admin, General, Logging changes it live. Anything else is refused with exit code 2. See [Troubleshooting](troubleshooting.md#log-level-and-debug-modules). |
| `--debug-list` | Print the valid debug module names and exit. See [Troubleshooting](troubleshooting.md). |
| `--net-log <file>` | Have the browser write Chromium's network log (no response bytes) for this session to the absolute file path you give. The folder must already exist; the path must be ASCII and at most 1023 bytes. A relative path is refused, and so is combining it with `--no-window` or `--dump-transcript`. Use it to check what the browser sends over the network. |
| `--browser-mock-keychain` | macOS only. Protect the browser profile with Chromium's mock Keychain instead of the real one (see [Keychain and the browser profile](#keychain-and-the-browser-profile)). Refused elsewhere. |
| `--codex-executable <path>` | An absolute path to the Codex program, offered as a hint when importing a legacy provider profile. It must be literal: no `{`, `}`, `%` or `$`, and no line breaks. |

### Headless and diagnostic

| Flag | Meaning |
| --- | --- |
| `--prepare-job-recovery` | [Prepare an older Jobs profile](#upgrading-a-jobs-profile) offline and exit. May be combined only with `--data-root`. |
| `--no-window` | Boot headless: run the start-up stages without opening the window. |
| `--no-activation-registration` | Windows diagnostics only. On a windowed launch, skip only registration of the OS `gormlin:` protocol handler. The local single-instance listener and routing for activations already delivered to this process remain active. This does not disable unrelated startup effects or network activity. A run with this flag cannot qualify normal Windows OS notification/link activation; qualify that separately with the default launch. |
| `--dump-transcript` | Print the standing main transcript as unredacted JSON and exit. Stored message bodies may contain secrets or sensitive information; review the output before sharing. It makes no configuration writes, so it cannot be combined with `--debug`, `--tool-face` or `--net-log`; it also cannot adopt a profile, so `--adopt-profile-from` is refused with it. |
| `--autorun-stage <name>` | Diagnostics only. Open the named Stage tab at boot. The only valid name is `browser`. |
| `--exit-after-seconds <n>` | Diagnostics only. Shut down `n` seconds after boot; `0` means immediately. Left unset, Gormlin runs until you quit. |
| `--dump-goroutines-after-seconds <n>` | Diagnostics only. Write every goroutine's stack to `<data-root>/logs/goroutines-<unix time>.txt` after `n` seconds; `0` means never. |
| `--cpu-profile-after-seconds <n>` | Diagnostics only. Start a CPU profile `<n>` seconds after start (`0` starts it when the log file opens, so the whole boot is in it; leave the flag out for none) and write it to `<data-root>/logs/cpu-<unix time>.pprof`; `--cpu-profile-seconds <m>` sets how long it runs (30 by default). Read it with `go tool pprof -top <the gormlin executable> <the file>`. It samples Go threads only: the browser engine's threads in the same process are not in it. On Windows a Go thread waiting inside a system call (a file open, a pipe read, `runtime.cgocall` at the top) is sampled as if it ran, so its seconds are thread time, waiting included; `process_cpu_s_since_start` in the runtime receipt is the processor time. |
| `--heap-profile-at-seconds <list>` | Diagnostics only. Write a heap profile at each of these seconds after start, comma-separated (for example `30,120,300`), to `<data-root>/logs/heap-<n>s-<unix time>.pprof`. Each one runs a garbage collection first, so `go tool pprof -sample_index=inuse_space -top <the file>` shows what is still held and by which call path; `-sample_index=alloc_space` shows everything allocated since start. Its receipt gives the heap before and after that collection. |
| `--test-decision-model-digest <sha256:...>` | Test and witness use only. Pin the 4B decision model (`jeffrpierce/gormlin-router:4b-q4_k_m`, the GPU build) to this manifest digest, written as `sha256:` followed by 64 lowercase hex digits, instead of the built-in one. |

<!-- recheck: cpu-decision -->
The decision model named in the last flag is the small local model used by [Auto routing](auto-routing.md).

### Palace tool face

The tool face lets another program call Gormlin's memory ("Palace") tools over a local network address. It is off unless you ask for it with `--tool-face`. Every other flag in this table needs `--tool-face` and is refused without it.

| Flag | Meaning |
| --- | --- |
| `--tool-face <host:port>` | Turn the tool face on at this address, for example `127.0.0.1:0` for any free port on this machine. The address it bound is reported at start-up. Needs `--tool-face-role`. Cannot be combined with `--dump-transcript`. |
| `--tool-face-role <agent id>` | The standing agent whose tools the face serves, for example `agent:prime:main`. The face lists and runs only that role's tools. It has no default, so it is required. |
| `--tool-face-families <list>` | A comma-separated list of tool families to expose. A family you do not name is neither listed nor callable. An unknown name is rejected with the valid names. |
| `--tool-face-label <text>` | A label that identifies this face in every dispatch and refusal. It defaults to the listen address. One short line, at most 128 bytes. |
| `--tool-face-hook` | Also serve the `UserPromptSubmit` hook endpoint (`POST /hook`). This exposes no tool family. |
| `--tool-face-allow-remote` | Allow the face to bind an address that is not on this machine. Without it only a loopback address such as `127.0.0.1` is accepted. |

A face started this way reads every database and is described by the flags alone. A face saved in Admin or in the settings files is used only when no `--tool-face` was given.

### Notification links

A command-line argument beginning `gormlin:` is a notification activation, passed by the operating system when you click a Gormlin notification. If Gormlin is already running on that data root, the link is handed to it, its window comes to the front without changing size, and the second process exits; otherwise this process opens it. You do not type these yourself. On Windows, supplying `--no-activation-registration` skips only this launch's OS protocol-handler registration; it leaves the local listener and routing intact, but cannot qualify normal Windows OS activation behavior. It is refused on other platforms.

### Flag syntax

Flags use Go's standard style: `--flag value` and `--flag=value` both work, and one or two leading dashes are accepted. `--help` prints the usage text and the list of flags with their defaults.
