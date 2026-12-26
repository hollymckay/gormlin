// Command gormlin is the packaged host binary. Its FIRST
// statement is the CEF subprocess gate (cefgate.go runCEFProcessGate):
// CEF renderer/gpu/utility children re-execute this same exe and exit inside
// the gate before anything else runs; a missing dist/cef engine is a typed
// ERR-BROWSER-ENGINE-MISSING receipt: the headless modes (--no-window,
// --dump-transcript) continue without a browser tool, and a windowed launch
// fails boot at stage cef-gate (exit 1, boot.go). It then parses the operational-mode
// flags, seeds the configuration authority from them (resolving each
// binding's dispatch model with a boot receipt naming binding/model/source —
// internal/config ResolveModels), opens the homes, and runs the window
// route (window.go): materialize the embedded frontend, construct the
// message authority — with the REAL provider registries
// (providers.go): the Anthropic subscription-messages adapter composed with
// its request and SSE codecs, the Codex adapter over the appserver transport
// bridge (codextransport.go), both credential resolvers, the host tool
// catalog driving the dispatch tool loop — the full families
// (toolwiring.go): clock plus the consolidated exec and fs tools on the
// rich-result seam behind the frozen permission-tier policy, the local-gui origin and
// the resolved workspace root (tools.workspace override, else the launch
// directory's enclosing git toplevel, else the launch directory, or ~/Gormlin
// when that is "/"; one boot receipt) stamped around every call, the exec runtime table resolving
// pwsh/cmd/bash/wsl from tools.exec.runtimes.<id> overrides then PATH probes
// with one boot receipt per runtime resolved or unresolved, and tool
// artifacts under <data-root>/artifacts mapped into the page as the
// gormlin-artifacts virtual host — and the
// host-owned outcome classifier (hostready.go) — then start the bridge lanes
// and the CEF Views shell, attach the bridge router, and post
// gormlin.host.ready.v1 to the page (reposted on navigation-completed). The
// same CEF host creates a Browser view alongside its shell
// view, initially hidden, and registers the browser tool family (navigate,
// read_page, click_selector, type_into_selector host-injected, screenshot,
// back/forward/reload) wired to the DOM measurement bridge and the artifact
// store, routes gormlin.stage.rect.v1 into SetBrowserBounds, posts
// gormlin.browser.state.v1 on engine lifecycle events, and tears the engine
// down (BeforeClose-waited cef_shutdown plus an orphan-subprocess check)
// after the shell window closes. The
// page is the assembled main shell (frontend/src/shell/Layout.tsx); the
// composer model chip shows the resolved vendor model from host.ready, and a
// send streams a real provider reply into the transcript.
//
// The default data root is Windows %LOCALAPPDATA%\Gormlin or ~/.gormlin on
// macOS/Linux. Before logs or the homes open, a standard launch copies the
// legacy run-script profile if present and preserves its source. An explicit
// --adopt-profile-from selects that source for any launch root; an initialized
// destination is preserved. Copy lineage lets interrupted path relocation
// finish automatically against the verified copied data root.
//
// `--no-window` boots the headless stages instead. `--dump-transcript`
// prints the standing main and exits. There is no synthetic DiagnosticView
// autorun path. `--autorun-stage browser` selects the Browser Stage on boot
// so its actual host-rect and attachment lifecycle can be observed.
// `--exit-after-seconds` bounds the run and closes the window;
// `--dump-goroutines-after-seconds N` (diagnostics only) writes every
// goroutine's stack to <data-root>/logs/goroutines-<unix>.txt N seconds
// after boot, the Windows stand-in for SIGQUIT when the process stops making
// progress (stacks.go). Its contract
// is the CLI rule — `--debug=<module,...>` accepts only registered
// names from seam.Registry, `--debug=all` is an explicit opt-in,
// `--debug-list` prints the valid names, an unknown name is rejected, and a
// bare `--debug` prints usage instead of enabling everything — and that
// launch flags seed the same configuration authority a later Admin, AI, or
// watched-file edit changes, rather than being silently re-applied. The same\n// holds for --log-level=<trace|debug|info|warn|error> (default warn): it\n// seeds the stored logging level and applies from the first boot line. It owns
// composition only: every decision belongs to the authority it wired, and no
// help or log output ever carries a secret. The Windows-only opt-in
// `--no-activation-registration` diagnostic flag skips only OS gormlin:
// protocol registration; the local single-instance listener and activation
// routing remain active.
//
// Debug module name: seam.ModuleCLI. Implements no seam interface; it
// constructs the implementations of all of them.
package main
