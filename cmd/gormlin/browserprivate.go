package main

import (
	"context"
	"errors"
	"strings"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

const privateBrowserHomeURL = "gormlin://home/private/"

var errPrivateAccessValueRequired = errors.New("private agent access value is required")

func privateHomeAddress(url string) bool {
	address, _, _ := strings.Cut(url, "#")
	return address == privateBrowserHomeURL
}

func tabLogURL(private, secure bool, url string) string {
	if private {
		return ""
	}
	return secureLogURL(secure, url)
}

func (b *browserWiring) tabPrivate(handle cef.Handle) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.tabs[handle] != nil && b.tabs[handle].Private
}

func (b *browserWiring) refusePrivateStore(feature string, tab *browserTabState) bool {
	if tab == nil || !tab.Private {
		return false
	}
	b.log.Warn("browser private tab save refused", "module", "browser", "receipt", true,
		"feature", feature, "tab_id", tab.ID, "cause", "private_tab")
	return true
}

type privateTabOpener struct {
	tab     *browserTabState
	allowed bool // captured under b.mu before asynchronously creating the tab
}

// Caller holds b.mu. Only unrelated Private tabs sample the Admin default.
func (b *browserWiring) initializeCreatedPrivateTabLocked(tab *browserTabState, inherited *privateTabOpener) {
	if inherited == nil {
		b.initializePrivateTabLocked(tab)
		return
	}
	// A delayed creation must not read a replacement at the same coordinate
	// or gain read access if it was Off when the operator opened the tab.
	opener := inherited.tab
	if b.tabs[opener.Handle] != opener {
		opener = nil
	}
	b.inheritPrivateTabAccessLocked(tab, opener, inherited.allowed, "tab_opener")
}

// Caller holds b.mu. Missing opener identity is fail-closed against the Admin
// default; the operator can still change the resulting Private tab's switch.
func (b *browserWiring) inheritPrivateTabAccessLocked(tab, opener *browserTabState, allow bool, source string) string {
	allowed, openerID, cause := false, "", "private_opener_unavailable"
	if opener != nil && opener.Private {
		allowed, openerID, cause = allow && opener.AgentReadable, opener.ID, ""
	}
	tab.Private, tab.AgentReadable = true, allowed
	if !allowed {
		b.signalPrivateAccessLocked(tab.ID)
	}
	args := []any{"module", "browser", "receipt", true, "tab_id", tab.ID,
		"opener_tab_id", openerID, "from", "unset", "to", allowed, "source", source}
	if cause != "" {
		args = append(args, "cause", cause)
	}
	b.log.Info("browser private tab agent access changed", args...)
	return openerID
}

// Caller holds b.mu.
func (b *browserWiring) initializePrivateTabLocked(tab *browserTabState) {
	allowed, revision := true, seam.ConfigRevision{}
	if b.privateAgentsDefault != nil {
		allowed, revision = b.privateAgentsDefault()
	}
	tab.Private, tab.AgentReadable = true, allowed
	if !allowed {
		b.signalPrivateAccessLocked(tab.ID)
	}
	b.log.Info("browser private tab agent access changed", "module", "browser", "receipt", true,
		"tab_id", tab.ID, "from", "unset", "to", allowed, "source", "admin_default", "config_revision", revision)
}

func (b *browserWiring) signalPrivateAccessLocked(tabID string) {
	b.privateAccessRevision++
	b.privateAccessChangedTab = tabID
}

// This operator-only route accepts the toggle from the matching private Home.
func (b *browserWiring) setPrivateAgentAccess(tabID string, allowed bool) error {
	b.mu.Lock()
	tab := b.activeTabLocked()
	if tab == nil || tab.ID != tabID || !tab.Private || !privateHomeAddress(tab.URL) {
		b.mu.Unlock()
		return errors.New("private Home changed before the agent access switch")
	}
	previous := tab.AgentReadable
	if previous != allowed {
		tab.AgentReadable = allowed
		tab.agentAccessRevision++
		b.signalPrivateAccessLocked(tab.ID)
	}
	b.mu.Unlock()
	if previous != allowed {
		if !allowed {
			b.webmcpTabClosed(tab.Handle)
		}
		b.log.Info("browser private tab agent access changed", "module", "browser", "receipt", true,
			"tab_id", tabID, "from", previous, "to", allowed, "source", "tab_home")
		b.postState()
	}
	return nil
}

func (b *browserWiring) privateAgentRefusal(ctx context.Context, tool, tabID, cause string) error {
	b.logPrivateAgentRefusal(ctx, tool, tabID, cause)
	return browsertools.PrivateRefusal(tool, cause == "private_agent_access_changed")
}

func (b *browserWiring) logPrivateAgentRefusal(ctx context.Context, tool, tabID, cause string) {
	execution := tools.ExecutionContextFrom(ctx)
	b.log.Warn("browser private tab agent read refused", "module", "browser", "receipt", true, "tool", tool,
		"tab_id", tabID, "cause", cause, "code", browsertools.CodePrivateTabAgentRefused, "operation_id", execution.OperationID, "tool_call_id", execution.ToolCallID)
}

// The tab pointer and revision survive close and detect an off/on cycle.
// Caller holds b.mu.
func (b *browserWiring) privateReadLocked(ctx context.Context, tool string, tab *browserTabState) (func() error, error) {
	if tab == nil || !tab.Private {
		return nil, nil
	}
	id, revision := tab.ID, tab.agentAccessRevision
	if !tab.AgentReadable {
		return nil, b.privateAgentRefusal(ctx, tool, id, "private_agent_access_off")
	}
	return func() error {
		b.mu.Lock()
		changed := tab.agentAccessRevision != revision
		b.mu.Unlock()
		if changed {
			return b.privateAgentRefusal(ctx, tool, id, "private_agent_access_changed")
		}
		return nil
	}, nil
}

func (b *browserWiring) beginPrivateRead(ctx context.Context, tool string, handle cef.Handle) (func() error, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	tab := b.tabs[handle]
	check, err := b.privateReadLocked(ctx, tool, tab)
	if err == nil {
		// An adapter read sees the same document a tool read would.
		err = pendingSavedPage(tab)
	}
	return check, err
}

// pendingSavedPage refuses an agent action on a tab whose saved navigation has
// not committed yet: its native page still shows the blank document it was
// restored as, so a read or an input would describe or move a page the person
// never saw. Selecting the tab and waiting for its address retires it.
func pendingSavedPage(tab *browserTabState) error {
	if tab == nil || tab.deferred == nil {
		return nil
	}
	return errors.New("Saved page has not committed yet; select the tab and wait for its address.")
}

// savedPagePendingAction reports whether a tool action needs the document the
// tab shows. The actions awaitSiteCommit lets through, plus reload, drive the
// tab or its next navigation instead of the page a pending restore replaced.
func savedPagePendingAction(action string) bool {
	switch action {
	case "navigate", "home", "back", "forward", "stop", "reload", "reload_hard",
		"list_tabs", "new_tab", "switch_tab", "close_tab", "handle_dialog":
		return false
	}
	return true
}

// Projected tab lists are read under b.mu. Invalidate an in-flight list if
// any private access changes before its final result is returned.
func (b *browserWiring) privateStripCheckLocked(ctx context.Context, tool string) func() error {
	version := b.privateAccessRevision
	return func() error {
		b.mu.Lock()
		changed, tabID := b.privateAccessRevision != version, b.privateAccessChangedTab
		b.mu.Unlock()
		if changed {
			return b.privateAgentRefusal(ctx, tool, tabID, "private_agent_access_changed")
		}
		return nil
	}
}

func (b *browserWiring) beginBrowserAgentAction(ctx context.Context, action, tabID string) (context.Context, func() error, error) {
	if err := b.awaitSiteCommit(ctx, action); err != nil {
		return ctx, nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	tool := "browser." + action
	if action == "list_tabs" {
		for _, tab := range b.tabs {
			if tab.Private && !tab.AgentReadable {
				b.logPrivateAgentRefusal(ctx, tool, tab.ID, "private_agent_access_off")
			}
		}
		return ctx, b.privateStripCheckLocked(ctx, tool), nil
	}
	if action == "new_tab" {
		return ctx, nil, nil
	}
	tab := b.activeTabLocked()
	named := tabID != "" && (action == "switch_tab" || action == "close_tab" || action == "handle_dialog")
	if named {
		tab = b.tabByIDLocked(tabID)
	}
	check, err := b.privateReadLocked(ctx, tool, tab)
	if err == nil && savedPagePendingAction(action) {
		err = pendingSavedPage(tab)
	}
	if err == nil && !named {
		ctx = withBrowserTarget(ctx, browserTargetBinding{handle: b.activeHandle, targetID: b.targetID, generation: b.generation})
		if tab != nil && tab.Private {
			ctx = browsertools.WithPrivateReadMetadata(ctx)
		}
	}
	return ctx, check, err
}
