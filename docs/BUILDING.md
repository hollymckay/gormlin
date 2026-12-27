# Build Gormlin

These commands build the current source checkout. They do not publish a release
or qualify the resulting application on a user's machine. Build from the
repository root and use the platform's native build script.

## Windows

Use PowerShell 5.1 or later with Go 1.26.x, Node.js/npm, and a GCC C toolchain
available on `PATH` (or set `GORMLIN_CC`). The script fetches the pinned CEF
runtime and builds the frontend and Go host:

```powershell
powershell -NoProfile -File .\tools\build.ps1
```

The default output is `dist\gormlin.exe`; the matching CEF runtime is staged
beside it under `dist\cef`, and the complete build output (every step and each
tool's output and errors) is kept in `build.log` beside the executable. The
executable is a windowed program: started from Explorer, Start or the taskbar it
opens only its window, and started from a terminal it prints there. To select
another executable path:

```powershell
powershell -NoProfile -File .\tools\build.ps1 -OutputPath C:\build\gormlin.exe
```

The build refuses to run `npm ci` when `frontend\node_modules` is a junction or
symbolic link to a place outside the checkout, or to a target the OS cannot
open (a dangling link, for one), because `npm ci` would delete the target's
contents. Inside or outside is decided by the final path Windows itself
resolves for the checkout and for the link, compared exactly (case-sensitive). To build with such a shared module
cache on purpose, pass `-LinkedNodeModules`: `npm ci` is skipped and the linked
modules are used as they are. A `frontend` directory linked outside the
checkout is refused even with that switch, since `npm run build` writes into
it. `build-macos.sh` and `build-linux.sh` do the same, with
`GORMLIN_LINKED_NODE_MODULES=1` as the opt-in.

The output path must have a parent directory. A Windows package can be assembled
after building with `tools/release/package-windows.ps1`; it requires the built
executable, CEF directory, and CEF license notices.

## macOS

The checked-in script targets Apple Silicon (arm64), Go, Node.js/npm, and the
Apple command-line packaging tools. It fetches the pinned CEF framework, builds
the frontend and host, and creates `dist/Gormlin.app`:

```sh
./tools/build-macos.sh
open dist/Gormlin.app
```

The app and nested CEF code are ad-hoc signed for local development. This is not
a Developer ID signature and the script does not notarize the app.

The script stamps the build into the bundle. `CFBundleVersion` is the UTC build
time as `YYYY.MMDD.HHMM` (for example `2026.1021.1434`), so About Gormlin and macOS
crash reports show `0.9.677 (2026.1021.1434)` and, when several copies share the
bundle id, LaunchServices compares a number and prefers the newer build. Apple
requires this key to be period-separated integers. `CFBundleShortVersionString`
is MAJOR.MINOR.PATCH from the build version (`0.9.677+30750bc7` gives
`0.9.677`). The full identity, the same one `gormlin --version`, the window
title and the About Gormlin credits show, is the build version (see
"Build version" below) and is in the `GormlinBuildIdentity` key and in the About
Gormlin credits:

```sh
plutil -extract GormlinBuildIdentity raw /Applications/Gormlin.app/Contents/Info.plist
```

### Opening a build copied from another Mac

A build that arrives by download, AirDrop or a copied ZIP carries the quarantine
attribute, and Gatekeeper refuses an app that is not notarized. On macOS 15 and
later, Control-click (right-click) > Open no longer offers a bypass. Use either:

- Try to open the app once, then go to System Settings > Privacy & Security, find
  the message about Gormlin and choose Open Anyway (an administrator password is
  required), then open it again; or
- remove the quarantine attribute once, in Terminal:

  ```sh
  xattr -dr com.apple.quarantine /Applications/Gormlin.app
  ```

When replacing an older copy in Applications, choose Replace when Finder asks;
keeping both leaves the old build at the path that launches.

## Linux

The portable build script targets Linux x86-64. It needs Go 1.26.x, Node.js/npm,
`gcc`, `g++`, `pkg-config`, and the X11, Xext, and GLib development packages.
It fetches the pinned CEF build and prints the generated portable directory:

```sh
./tools/build-linux.sh
```

The output directory contains the `gormlin` executable and its `cef` runtime.
Use the printed path to run that build. The script uses Linux `flock` from
util-linux to protect concurrent builds. It removes the disposable source
snapshot on success and the entire temporary workspace on failure. Each
successful build keeps its package and the previous package, skips running
executables, and clears abandoned workspaces from interrupted builds. This
applies only to directories marked by the build script. Copy packages you
want to keep outside the cache. Native Linux packaging and signatures are
not produced by this script.

A source tree that came from `git archive` (or any folder whose own git history
is not the project's) must carry the version from the real repository, because
the build never derives it from a snapshot repo. Package it with one command
sequence from the real checkout (a clean tree; the archive holds `HEAD`):

```sh
go run ./tools/buildversion -manifest > "$TMP/MAC-SOURCE-MANIFEST.txt"
git archive --add-file="$TMP/MAC-SOURCE-MANIFEST.txt" -o gormlin-src.tar HEAD
```

`build-linux.sh` reads `MAC-SOURCE-MANIFEST.txt` at the extracted root and
refuses a missing or malformed `source_version`.

## Build version

Every build reports one string, `MAJOR.MINOR.PATCH+<commit>`, for example
`0.9.677+30750bc7`. MAJOR.MINOR come from the most recent reachable `v*` tag,
PATCH is the number of commits since that tag (0 on the tag itself), the
8-digit commit hash is semver build metadata, and `.dirty` follows it when the
tree has uncommitted changes. It is computed in one place,
`go run ./tools/buildversion`, which fails with a clear message when git or a
`v<major>.<minor>` tag is missing. `tools/build.ps1`, `tools/build-linux.sh`,
`tools/build-macos.sh` and `tools/package-macos-source.ps1` use it; the Mac
build has no git, so it reads `source_version` from the manifest the packaging
side wrote. No patch tags are made; the next tag is `v1.0.0`.

## Source and profile notes

The Go module declares Go 1.26.11 (the 1.26.11 patch release carries 12 security fixes, among them CVE-2026-97054 in net/http and CVE-2026-97033 through CVE-2026-97043 in cgo and the linker; 1.26.10 carried the eMudhra fix, CVE-2026-111943); with the default `GOTOOLCHAIN=auto`, an older 1.26 `go` downloads and switches to it. Windows and macOS builds run `npm ci` and
`npm run build` for the frontend as part of their scripts; the Linux script does
the same in a disposable source snapshot. Network access is needed when the
pinned CEF files or npm dependencies are not already available.

The default data root is `%LOCALAPPDATA%\Gormlin` on Windows and `~/.gormlin`
on macOS/Linux; a bare launch uses the folder named in
`~/.gormlin-default-profile` instead when that file exists. `run-gormlin.cmd`
starts `dist\gormlin.exe` from a terminal with that same data root and passes
its arguments along; it copies no profile by itself. To copy a profile, launch
the executable with both `--adopt-profile-from SOURCE` and
`--data-root DESTINATION`; the source is preserved and an initialized
destination is not overwritten. Keep the source application closed while
adopting a profile. See [provider setup](howto/provider-setup.md) for first-run behavior.

## Measuring the browser's own network traffic (`--net-log`)

Ship rule: the bundled Chromium makes no request of its own to Google, Chromium
or any vendor service. Only requests a page, the operator or an agent started
may leave the machine. `--net-log=<absolute file>` lets anyone check that on
the real app. It passes Chromium's `--log-net-log=<file>` (default capture mode,
no response bytes) to CEF for that session only, and the `cef.host.start`
receipt names the file in its `net_log` field. A relative path is refused:
`--net-log must be an absolute file path (for example --net-log=C:\logs\net.json)`
(`/tmp/net.json` on macOS and Linux). The file's folder must already exist,
and the path must be ASCII and at most 1023 bytes. `--no-window` and
`--dump-transcript` refuse it, because they never start the browser.

Recipe, on any OS:

1. Launch on a throwaway data root so no profile is reused:
   `gormlin --data-root <empty dir> --net-log=<abs dir>/net.json`
2. Leave it idle on the home page for 10 minutes. Do not browse.
3. Quit from the menu, so Chromium closes the NetLog cleanly.
4. `node tools/cef/netlog_hosts.mjs <abs dir>/net.json <empty dir>`

The report lists every URL request, DNS lookup and socket connect with counts,
then the folders Chromium created under the root. The expected result is no
host except the loopback-only `gormlin-blocked://none` component-updater stub
(it fails before any DNS or socket) and `wpad:80` lookups (system proxy
auto-detect, answered by the local resolver). Anything else is a regression;
`node tools/cef/netlog_hosts.mjs <file> --trace <url substring>` prints the
events of one request. The switch list that produces this result is
`internal/browser/cef/shim_callhome_switches.c`, named in the receipt's
`process_switches` field.

On macOS one more source is closed at build time. Chromium's RLZ reads Google
Chrome's brand file (`/Library/Google/Google Chrome Brand.plist` or the `~`
copy). A managed Chrome's brand there made RLZ ping
`clients1.google.com/tools/pso/ping` about 90 s after boot and write Chrome's
store under `~/Library/Application Support/Google/RLZ`. `tools/build-macos.sh`
runs `tools/cefnobrand`, which replaces both paths in the copied framework with
a same-length path that does not exist, so the brand is empty and RLZ stays off.
The build fails if the framework does not hold exactly those two paths.
Check: `cef.log` has no `RLZ ping` line, and `RlzStore.plist`'s modification
time does not change during the run.
