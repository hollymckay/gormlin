package main

import (
	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

// observePageInput is the person's own click or key in a page while an agent
// drives the browser. The page reacts to it at once, because the input is the
// person's and never Gormlin's; what this adds is the news to the agent: the
// driving operation is marked, exactly as a toolbar control marks it
// (browsercontrol_acted.go), so its next browser tool call is told
// operator_took_over with the control name "page click" or "page key" instead
// of acting on a page that moved under it. A newer click replaces an untaken
// mark (ownership.MarkOperatorActed).
//
// Every tab counts: a person can only click in the page that is showing, and
// that is the page the agent's next action goes to.
//
// It runs on the CEF package's notice goroutine, off the host thread, so it
// takes the tab list's lock for the tab id and nothing else.
func (b *browserWiring) observePageInput(in cef.PageInput) {
	if b.ownership == nil {
		return
	}
	b.mu.Lock()
	tab := b.tabs[in.Handle]
	b.mu.Unlock()
	if tab == nil {
		return
	}
	b.fileGateEpoch.Add(1)
	b.markOperatorBrowserAction("page_"+string(in.Kind), tab.ID)
}
