# CEF pin

`pin.json` is the single checked-in source for the selected CEF/Chromium/API
versions, the official per-platform minimal archives, their hashes and sizes,
and the exact CEF LICENSE/CREDITS bytes used by packaging. Fetchers, builds and
package manifests consume it. Compile SDKs are staged side by side in the
platform user cache under the exact artifact name; changing the pin never
overwrites or deletes an older SDK. Build wrappers pass the selected SDK
include directory and an archive-SHA-256 compile-cache salt.

An SDK fetch verifies the archive SHA-1, SHA-256 and byte count (so a corrupted
or swapped download is never built), then the extracted artifact marker,
`CEF_API_VERSION_LAST` and the notice hashes, before promoting the SDK into its
artifact-keyed cache.

## Keeping up with Chromium

```sh
node tools/cef/pin.mjs check            # exit 0 up to date, 10 update available
node tools/cef/pin.mjs update 156.0.15  # rewrites pin.json, then commit it
```

`check` reads the official CEF build index and prints the newest build on the
pinned Chromium line and the newest stable build, each with its three platform
artifacts. `update <cef_version>` downloads the three minimal archives, checks
them against the index SHA-1 and size, computes SHA-256, extracts the
LICENSE/CREDITS hashes, and rewrites `pin.json` (API version is the CEF major
times 100). Then fetch the SDKs, build every platform, and commit. There is no
review or qualification ceremony: staying on the newest stable CEF is the
security posture.

`.github/workflows/cef-update.yml` runs this daily and opens a PR with
per-platform build results.

- On each pin change, check Chromium's `extensions/browser/api/management/management_api_constants.h` (`kUninstallCanceledError`) against the exact Cancel reply in `internal/browser/cef/extension_uninstall_test.go`.

## A correction that goes with the next CEF

CEF 158.0.7 finds text but never scrolls to it (CEF issue #4372, repaired by
upstream commit 32b9e355, which no 158 build has). Every build runs
`tools/ceffindscroll` on the copy of the engine it ships, after the archive was
checked against its pin; the SDK in the cache stays as published. It changes one
argument of one call and stops the build when the engine does not hold that call
exactly once, or when `pin.json` names another CEF. The update to a CEF with that
commit removes the command and its three calls.

## Trusted input

The host-injected click/key path must produce `isTrusted === true` events on a
real document. That is an integration test, not a gate:

```sh
GORMLIN_CEF_INPUT_PROBE=1 go test -tags ceftrustedinput -run TestHostInjectedInputIsTrusted -count=1 -v ./internal/browser/cef/
```

It needs a real CEF runtime beside the test binary and a display.

## Other commands

```sh
node tools/cef/pin.mjs report
node tools/cef/pin.mjs sdk-cache-path windows-x64
node tools/cef/pin.mjs verify-sdk windows-x64 "<path printed above>"
node tools/cef/pin.mjs verify-archive windows-x64 /path/to/cef-archive.tar.bz2
```

### Windows packaged sandbox

Windows builds use the pinned SDK's GUI `Release/bootstrap.exe` under the
selected executable name. The adjacent same-stem DLL is the native client.
It runs Chromium children with the existing C renderer handlers and the
borrowed CEF sandbox context without mapping the Go runtime. The browser
and non-CEF command modes load the Go c-shared host at
`cef/gormlin-go.dll`; the native client pins its final SHA-256 before loading.
The host still forwards the original sandbox pointer, and returns its exit
code to the bootstrap. The executable name, top-level launch files, and
relaunch target stay the same. Keep `chrome_elf.dll` and the complete
`cef/` directory beside the executable and native client DLL.

The SDK bootstrap requires the executable, native client and adjacent
`chrome_elf.dll` to be all unsigned or to have matching valid signers. CI
exercises an unsigned ZIP. A signed release must finalize the Go host
(including its signature) before calculating the pinned hash and building the
native client, then stamp the launcher and sign the launch trio before final
ZIP verification. Changing the Go DLL after pinning makes launch fail closed.
This build does not fetch or use signing credentials. Do not ship CI ZIPs.

The pinned-Go Windows CI job packages and extracts the real build, opens
Gormlin Home in a fresh profile, then reads the renderer token from outside
the process. It needs a normal broker and at least one Low/Untrusted renderer
with a restricted token or AppContainer, and rejects any observed renderer
that does not meet that threshold or maps the privileged Go host. GPU and
utility tokens are checked against the same threshold, except a utility
explicitly assigned `service-sandbox-type=none`:
Chromium chooses utility sandboxes by service and not all services use the
renderer policy. This check does not certify each utility role. The existing
standalone trusted-input executable remains an input-semantics test and uses
its test-only bootstrap opt-out; it is not sandbox evidence.

Upstream: [CEF Windows sandbox setup](https://chromiumembedded.github.io/cef/sandbox_setup),
[pinned bootstrap source](https://github.com/chromiumembedded/cef/blob/8900448/libcef_dll/bootstrap/bootstrap_win.cc),
[resource utility](https://github.com/chromiumembedded/cef/blob/1052985ac244bba8c98b0b779cedfe33c992429e/tools/embed_resource.py).
