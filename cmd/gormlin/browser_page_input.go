package main

import (
	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

// observePageInput is the person's own click or key in a page an agent drives
// (gormlin_bugs:368). The page reacts to it at once, because the input is the
// person's and never Gormlin's; what this adds is the news to the agent: the
// driving operation is marked, exactly as a toolbar control marks it
// (browsercontrol_acted.go), so its next browser tool call is told
// operator_took_over with the control name "page click" or "page key" instead
// of acting on a page that moved under it. A newer click replaces an untaken
// mark (ownership.MarkOperatorActed).
//
// Only the tab the agent's operation last acted in counts (b.agentTabID, set
// where that action's target is resolved). The person reads their own tabs
// while an agent drives another, and a click there leaves the agent's page
// untouched: marking it would refuse every next action for no reason.
//
// It runs on the CEF package's notice goroutine, off the host thread, so it
// takes the tab list's lock for the two tab ids and nothing else.
func (b *browserWiring) observePageInput(in cef.PageInput) {
	if b.ownership == nil {
		return
	}
	b.mu.Lock()
	agentTabID := b.agentTabID
	tabID := ""
	if tab := b.tabs[in.Handle]; tab != nil {
		tabID = tab.ID
	}
	b.mu.Unlock()
	// No tab for the handle, no agent action resolved yet, or a click in a tab
	// the agent is not driving: nothing moved under the agent.
	if tabID == "" || agentTabID == "" || tabID != agentTabID {
		return
	}
	b.fileGateEpoch.Add(1)
	b.markOperatorBrowserAction("page_"+string(in.Kind), tabID)
}
