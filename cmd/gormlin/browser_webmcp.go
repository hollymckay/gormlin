package main

// browser_webmcp.go -- the WebMCP join: the host service (internal/webmcp)
// composed onto the Browser. The cef host is its page port and sink, the
// browser wiring is its tab owner and its mutation admission, and the data
// root's settings.json and the Palace are its durable homes.
//
// ORDER: startWebMCP runs inside Start after the ownership authority exists and
// before any tool family is registered, any saved tab is restored or the
// homepage is loaded. So the first page's hello reaches the service, and
// b.webmcp is written before any reader (tool calls, fan-out, the bridge) runs.

import (
	"context"
	"errors"
	"fmt"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
	webmcptools "github.com/jeffpierce/gormlin/internal/tools/webmcp"
	"github.com/jeffpierce/gormlin/internal/webmcp"
)

// causeWebMCPInteractionOpen is the admission refusal cause while a page on the
// target tab waits for the operator (options.requestUserInteraction).
const causeWebMCPInteractionOpen = "webmcp_user_interaction_open"

// startWebMCP builds the host service over the attached CEF host, makes it the
// page sink and registers the webmcp agent family. b.webmcpConfig carries the
// durable homes (window_normal_browser.go); this fills the two ports only the
// started browser has.
func (b *browserWiring) startWebMCP(ctx context.Context, reg *tools.Registry, host *cef.Host) error {
	if b.webmcp == nil {
		cfg := b.webmcpConfig
		cfg.Pages = webmcpPagePort{host: host}
		cfg.Tabs = browserWebMCPTabs{b: b}
		svc, err := webmcp.New(ctx, cfg)
		b.webmcp = svc
		if err != nil {
			return fmt.Errorf("browser wiring: webmcp host service: %w", err)
		}
	}
	svc := b.webmcp
	pages := &browsertools.Family{Document: b.adapter.boundDocument}
	if err := webmcptools.Register(reg, &webmcptools.Family{Host: svc, AgentsMayAct: b.agentsMayActInBrowser, BeginAction: b.beginWebMCPAgentAction,
		CheckPage: pages.CheckShownPage}); err != nil {
		return fmt.Errorf("browser wiring: %w", err)
	}
	host.SetWebMCPSink(secureWebMCPSink{WebMCPPageSink: svc, b: b})
	b.log.Info("webmcp wiring ready", "module", string(seam.ModuleBrowserWebMCP), "receipt", true,
		"stage", "browser-wiring", "tool", webmcptools.FamilyName)
	return nil
}

// webmcpOperator is the bridge's operator surface. It is nil when the browser
// engine is missing or browser wiring failed before the service existed; the
// bridge then answers ERR-ROUTE-UNAVAILABLE and the chrome says so.
func (b *browserWiring) webmcpOperator() seam.WebMCPOperator {
	if b.webmcp == nil {
		return nil
	}
	return b.webmcp
}

// webmcpTabClosed tells the service a tab is gone, so its registry entry and
// snapshot slot are freed and a pending call fails with tab_closed. The
// state-only tab probes build a browserWiring with no service.
func (b *browserWiring) webmcpTabClosed(handle cef.Handle) {
	if b.webmcp == nil {
		return
	}
	b.webmcp.TabClosed(int32(handle))
}

// admitWebMCPInteraction refuses a browser mutation on a tab whose page is
// waiting for the operator, so the agent cannot click through the page's own
// confirmation while the operator is looking at it.
func (b *browserWiring) admitWebMCPInteraction(handle cef.Handle, action string, operationID seam.OpaqueID, toolCallID string) error {
	if !b.webmcp.InteractionOpen(int32(handle)) {
		return nil
	}
	b.log.Info("browser ownership admission", "module", "browser", "receipt", true, "operation_id", operationID,
		"tool_call_id", toolCallID, "action", action, "admitted", false, "native_handle", handle,
		"cause", causeWebMCPInteractionOpen)
	return errors.New("cause=" + causeWebMCPInteractionOpen +
		": a page on this tab is waiting for the operator in the Browser; try again after they answer it")
}

// webmcpPagePort is the adapter: the service speaks int32 handles, cef its
// own Handle type.
type webmcpPagePort struct{ host *cef.Host }

func (p webmcpPagePort) Post(ctx context.Context, handle int32, target seam.BrowserReadContext, callID, body string) error {
	if err := webmcp.CheckSelectedTab(ctx); err != nil {
		return &seam.WebMCPPostError{Code: "private_agent_access_changed", Handle: handle, CallID: callID, Delivery: seam.WebMCPDeliveryNotStarted}
	}
	return p.host.WebMCPPost(ctx, cef.Handle(handle), target, callID, body)
}

// beginWebMCPAgentAction binds list or call to the operator's active tab. A run
// with an invisible browser of its own (headless_pool.go) is refused before
// anything of that tab is read.
func (b *browserWiring) beginWebMCPAgentAction(ctx context.Context, action string) (context.Context, func() error, error) {
	if execution := tools.ExecutionContextFrom(ctx); usesHeadlessBrowser(execution) {
		b.log.Info("webmcp action refused", "module", string(seam.ModuleBrowserWebMCP), "receipt", true, "action", action,
			"operation_id", execution.OperationID, "tool_call_id", execution.ToolCallID, "cause", "run_uses_invisible_browser")
		return ctx, nil, &webmcptools.Error{Code: browsertools.CodeUnknown, Action: "webmcp_" + action,
			Message: "this run browses in an invisible browser of its own; webmcp_list and webmcp_call are unavailable there"}
	}
	b.mu.Lock()
	handle := b.activeHandle
	secure := b.tabs[handle] != nil && b.tabs[handle].Secure
	check, err := b.privateReadLocked(ctx, "browser.webmcp_"+action, b.tabs[handle])
	if err == nil {
		err = pendingSavedPage(b.tabs[handle])
	}
	ctx = withBrowserTarget(ctx, browserTargetBinding{handle: handle, targetID: b.targetID, generation: b.generation})
	b.mu.Unlock()
	if err == nil && !secure && handle != 0 && action == "call" {
		if err = b.awaitSiteCommit(ctx, "webmcp_call"); err == nil {
			err = b.driveSiteTab(ctx, handle, "webmcp_call") // the page's tool acts for the agent
		}
	}
	return webmcp.WithSelectedTab(ctx, int32(handle), check), check, err
}

// browserWebMCPTabs is the tab owner's view for the service: the browser
// wiring's own last native observation of each tab, never the page's word.
type browserWebMCPTabs struct{ b *browserWiring }

func (t browserWebMCPTabs) Active() (webmcp.ActiveTab, bool) {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	return t.tabLocked(t.b.activeHandle)
}

func (t browserWebMCPTabs) Lookup(handle int32) (webmcp.ActiveTab, bool) {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	return t.tabLocked(cef.Handle(handle))
}

func (t browserWebMCPTabs) tabLocked(handle cef.Handle) (webmcp.ActiveTab, bool) {
	tab := t.b.tabs[handle]
	if handle == 0 || tab == nil || tab.Secure || tab.Private && !tab.AgentReadable {
		return webmcp.ActiveTab{}, false
	}
	return webmcp.ActiveTab{Handle: int32(handle), TabID: tab.ID, URL: tab.URL, Title: tab.agentTitle(), Private: tab.Private}, true
}

// agentsMayActInBrowser is the browser ownership policy a WebMCP call obeys
// without taking the input lease: agents may act while an agent holds the
// browser or agents may acquire it; not while the operator holds it.
func (b *browserWiring) agentsMayActInBrowser() (bool, string) {
	s := b.ownership.Snapshot()
	return s.State == "agent" || s.AutoAcquire, s.Cause
}
