//go:build windows || darwin || linux

package cef

// agent_downloads_exports_test.go covers download export callbacks.

import (
	"context"
	"strings"
	"testing"
)

// Class 3, 4 and 6: what CEF's C side hands over reaches only the sink of its own page, bounded and as text, and a page with none is refused.
func TestAgentDownloadExports(t *testing.T) {
	const epoch = 1 << 62
	h := &Host{}
	nativeHosts.Store(uint64(epoch), h)
	defer nativeHosts.Delete(uint64(epoch))
	c := &downloadCase{t: t}
	table := h.agentDownloadTable()
	table.later = func(func()) {} // the zero Host has no queue
	table.allow(BrowserKey{epoch: epoch, token: 1, handle: 1}, c)
	long, broken := utf16Units(strings.Repeat("a", 5000)), []uint16{0xd800, 'a'}
	if goCefAgentDownloadBefore(epoch+1, 1, 1, 1, u16ptr(long), 5000, nil, 0, 4, 0, nil) != 0 ||
		goCefAgentDownloadBefore(epoch, 2, 1, 1, u16ptr(long), 5000, nil, 0, 4, 0, nil) != 0 || len(c.begun) != 0 {
		t.Fatal("an unknown host or a page without a sink was not refused")
	}
	if goCefAgentDownloadBefore(epoch, 1, 1, 1, u16ptr(long), 5000, nil, 0, 4, 0, nil) != 1 ||
		goCefAgentDownloadBefore(epoch, 1, 1, 2, u16ptr(broken), 2, nil, 0, 4, 0, nil) != 1 {
		t.Fatal("a download of a page with a sink was not held")
	}
	if len(c.asked[0]) != 1024 || c.asked[1] != "\ufffda" {
		t.Fatalf("the names are %d bytes and %q", len(c.asked[0]), c.asked[1])
	}
	goCefAgentDownloadUpdate(epoch, 2, 1, 1, 0, 0, 0, nil, 0, 1, 4, nil)
	goCefAgentDownloadUpdate(epoch, 1, 1, 1, 0, 0, 0, nil, 0, 1, 4, nil)
	if c.begun[0].updates != 1 {
		t.Fatalf("%d updates reached the store", c.begun[0].updates)
	}
	goCefAgentDownloadClosed(epoch, 1, 1)
	c.ends(0, false)
	c.ends(1, false)
	if goCefAgentDownloadBefore(epoch, 1, 1, 3, nil, 0, nil, 0, 4, 0, nil) != 0 || len(c.begun) != 2 {
		t.Fatal("a closed page kept its sink")
	}

	// Only a page with a store takes downloads; a sink without one is asked, so it says why, and a failed call changes nothing.
	page, folders := BrowserKey{epoch: epoch, token: 3, handle: 1}, ""
	set := func(_ Handle, dir string) bool { folders += dir; return dir != "/refused" }
	other := &downloadCase{t: t}
	if goCefAgentDownloadAllowed(epoch, 3, 1) != 0 {
		t.Fatal("a page without a sink takes downloads")
	}
	if err := table.register(page, c, "/store", set); err != nil || folders != "/store" || goCefAgentDownloadAllowed(epoch, 3, 1) != 1 || len(c.asked) != 2 {
		t.Fatalf("a page with a store: %v, folder %q, asked %d", err, folders, len(c.asked))
	}
	if table.register(page, other, "/refused", set) == nil || goCefAgentDownloadAllowed(epoch, 3, 1) != 1 ||
		goCefAgentDownloadBefore(epoch, 3, 1, 4, nil, 0, nil, 0, 4, 0, nil) != 1 || len(other.asked) != 0 {
		t.Fatal("a failed second call changed the page's sink")
	}
	folders = ""
	if err := table.register(page, other, "", set); err != nil || folders != "" || goCefAgentDownloadAllowed(epoch, 3, 1) != 0 || len(other.asked) != 1 {
		t.Fatalf("a page without a store: %v, folder %q, asked %d", err, folders, len(other.asked))
	}
	goCefAgentDownloadClosed(epoch, 3, 1)

	// web_fetch and the user's window have no sink and no folder preference.
	type downloader interface {
		AllowDownloads(context.Context, AgentDownloadSink, string) error
	}
	_, agent := any(&AgentCreationTicket{}).(downloader)
	_, fetch := any(&WindowlessCreationTicket{}).(downloader)
	_, window := any(&CreationTicket{}).(downloader)
	if !agent || fetch || window {
		t.Fatalf("takes downloads: agent %v, web_fetch %v, window %v", agent, fetch, window)
	}
}
