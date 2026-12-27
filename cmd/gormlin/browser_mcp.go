package main

// browser_mcp.go covers worker startup.

// browser_mcp.go -- `gormlin --no-window --browser-mcp`: an MCP server on
// stdin and stdout offering `browser` on the invisible worker and, when wired,
// `generate_image` (browser_mcp_image.go).
// The caller is the parent process, so nothing listens and no credential is
// stored. Authority is fixed here and never read from a call's arguments.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/egress"
	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

// browserMCPWorker is what composition hands the run: the worker pool the
// connection's session leases its page from, the one object store that pool
// writes screenshots to, and the resolver that reads them back. A later
// composition keeps store the producer's own. image is the caller's trusted
// generate_image wiring; nil, as cefBrowserMCPWorker leaves it, refuses every call.
// profile is the trusted caller-to-profile binding (browser_mcp_profile.go),
// set only from the unit's --browser-mcp-profile; nil keeps the session in memory.
type browserMCPWorker struct {
	textRoot *os.Root
	workers  *headlessBrowsers
	store    *objects.Store
	resolver any
	image    *browserMCPImageWiring
	profile  *browserMCPProfileBinding
}

// browserMCPCompose builds the worker over a started host; a test passes a fake because *cef.Host needs the CEF library.
type browserMCPCompose func(host headlessHost, dataRoot string, log *slog.Logger) (browserMCPWorker, error)

// browserMCPServer answers one client. registry holds the browser member
// alone; missing replaces it when no host started, and then no call dispatches.
// store and resolver are the worker's. disconnect ends the client's session at
// the end of input; it is nil when no host started.
type browserMCPServer struct {
	// bound is set for a connection with a profile, which gets no page script.
	bound bool
	// notices is what the session has to tell the agent with its next reply on tab; nil has nothing.
	notices    func(tab string, good bool) []string
	registry   *tools.Registry
	missing    error
	store      *objects.Store
	resolver   any
	disconnect context.CancelFunc
	screenshot sync.Map // A worker retains its tab's slot even if its caller times out.
	image      *browserMCPImage
	// session is the connection's own session ID, the session half of every takeover target; "" refuses takeover.
	session string
	// Set takeover before mounting the browser so the registry and tool list agree.
	takeover *browserMCPTakeover
}

// runBrowserMCP is the --browser-mcp run: the windowless host around the stdio
// server and its one client's session. Only a started host reaches compose.
// The end of input disconnects the session while the server still answers what
// it has read. However the server ended (EOF, cancellation or an early error)
// the session is disconnected and its page's retirement awaited for
// browserMCPSettleTimeout; the host's one shutdown runs after that. retired is
// called only when no host is left running and no session is left unretired,
// so boot may remove dataRoot; a return alone confirms neither.
func runBrowserMCP(ctx context.Context, browser headlessBrowser, dataRoot string, in io.Reader, out io.Writer, log *slog.Logger, compose browserMCPCompose, retired func()) (err error) {
	started, err := startHeadlessHost(ctx, browser, dataRoot, log)
	if err != nil {
		if !started.unstopped {
			retired()
		}
		return err
	}
	sessionRetired := true
	defer func() {
		// Joined only on failure: boot compares a deadline exit with ==, which a joined error fails.
		stopErr := started.stop()
		if stopErr != nil {
			err = errors.Join(err, stopErr)
		} else if sessionRetired {
			retired()
		}
	}()
	server := &browserMCPServer{}
	if started.missing != nil {
		server.missing = started.missing
	} else {
		worker, composeErr := compose(started.host, dataRoot, log)
		if composeErr == nil && worker.profile != nil {
			composeErr = worker.profile.outside(dataRoot)
		}
		if composeErr != nil {
			return composeErr
		}
		connection, disconnect := context.WithCancel(ctx)
		session := worker.session(connection)
		defer func() {
			disconnect()
			wait, cancel := context.WithTimeout(context.WithoutCancel(ctx), browserMCPSettleTimeout)
			defer cancel()
			if waitErr := session.WaitRetired(wait); waitErr != nil {
				sessionRetired = false
				log.Warn("browser MCP session retirement not confirmed", "module", "browser", "receipt", true,
					"effect", "host_shutdown_proceeds_with_the_page_unretired", "cause", waitErr)
			}
		}()
		server.bound = worker.profile != nil && !worker.profile.pageScripts
		handler := session.Dispatch
		server.notices = func(tab string, good bool) []string {
			return append(session.notices(good), session.downloadNotices(tab)...)
		}
		if worker.profile != nil {
			view := newBrowserMCPTOTPView(session)
			handler, server.notices = view.dispatch, view.notices
		}
		server.mountBrowser(handler)
		server.store, server.resolver = worker.store, worker.resolver
		server.disconnect, server.image = disconnect, &browserMCPImage{wiring: worker.image, log: log}
		server.session = string(session.id)
	}
	log.Info("boot receipt", "module", "cli", "receipt", true, "stage", "browser-mcp", "transport", "stdio",
		"tools", browsertools.FamilyName, "browser_host", started.missing == nil)
	return server.serve(ctx, in, out)
}

// browserMCPEngine is the run's CEF start and worker composition; a test's re-executed boot replaces it, because cef.Start needs the CEF library.
var browserMCPEngine = func(gate Gate) (headlessBrowser, browserMCPCompose) {
	return cefHeadlessBrowser(gate), cefBrowserMCPWorker
}

// browserMCPServiceProfile binds the profile a service unit names; nil, on every platform but Linux, refuses the flag.
var browserMCPServiceProfile func(name string, textRoot *os.Root) (*browserMCPProfileBinding, error)

// browserMCPProcess takes the process over before CEF starts and returns the
// drain that kills and reaps every child left after the host's stop attempt;
// nil, on every platform but Linux, takes nothing over.
var browserMCPProcess func(log *slog.Logger) (drain func() error, err error)

// runOwnedBrowserMCP is boot's browser-MCP run: runBrowserMCP inside the
// process ownership. A failed takeover starts no CEF and confirms nothing. The
// drain runs on every return, and retired is called only when runBrowserMCP
// confirmed and the drain left no child; the run's own error is kept as it is
// unless the drain failed, and is then joined with that failure.
func runOwnedBrowserMCP(ctx context.Context, browser headlessBrowser, dataRoot string, in io.Reader, out io.Writer, log *slog.Logger, compose browserMCPCompose, retired func()) error {
	if browserMCPProcess == nil {
		return runBrowserMCP(ctx, browser, dataRoot, in, out, log, compose, retired)
	}
	drain, err := browserMCPProcess(log)
	if err != nil {
		return err
	}
	confirmed := false
	err = runBrowserMCP(ctx, browser, dataRoot, in, out, log, compose, func() { confirmed = true })
	if drainErr := drain(); drainErr != nil {
		return errors.Join(err, drainErr)
	}
	if confirmed {
		retired()
	}
	return err
}

// cefBrowserMCPWorker is the production worker: the pool on the started CEF host, behind this face's own egress wiring.
func cefBrowserMCPWorker(host headlessHost, dataRoot string, log *slog.Logger) (browserMCPWorker, error) {
	cefHost, ok := host.(*cef.Host)
	if !ok {
		return browserMCPWorker{}, fmt.Errorf("browser MCP: the started host is %T, not a CEF host", host)
	}
	store := &objects.Store{Root: filepath.Join(dataRoot, "objects")}
	return browserMCPWorker{workers: newHeadlessBrowsers(cefHost, browserMCPWiring(log), store, log),
		store: store, resolver: browserMCPResultAdapter{}}, nil
}

// browserMCPWiring is the worker's destination policy: deny_private for this
// face's agent, written out because a missing row means the default policy,
// which admits loopback and the LAN. No toolbar origin and no FullAccess are
// set, so checkAgentDestination has no bypass.
func browserMCPWiring(log *slog.Logger) *browserWiring {
	return &browserWiring{log: log, readSnaps: newBrowserReadSnapshots(log), egress: &egress.Guard{Log: log,
		Security: func() seam.SecurityConfig {
			return seam.SecurityConfig{Egress: []seam.AgentEgress{{Agent: browserMCPIdentity, Mode: seam.EgressDenyPrivate}}}
		}}}
}

// mountBrowser registers the actions advertised to this connection.
func (s *browserMCPServer) mountBrowser(worker tools.RichHandler) {
	s.registry = tools.NewRegistry()
	s.registry.MustMountFamily(tools.BrowserFamily, tools.Member{Def: browsertools.OnePageDefinition(s.takeover != nil, s.bound), Handler: worker})
}
