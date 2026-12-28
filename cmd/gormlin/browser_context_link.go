package main

import (
	"context"
	"net/url"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// openContextLinkTab opens the page menu's "Open link in new tab" target, and
// that of a click with Ctrl, Cmd or the middle button.
// Only an http or https link with a host is opened.
func (b *browserWiring) openContextLinkTab(ev cef.Event) {
	parsed, err := url.Parse(ev.LinkURL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		b.log.Info("browser context menu tab refused", "module", string(seam.ModuleBrowser),
			"receipt", true, "handle", ev.Handle, "item", causeContextMenuLink,
			"reason", "unsupported_link_url", "url", tabLogURL(b.tabPrivate(ev.Handle), b.tabSecure(ev.Handle), ev.LinkURL))
		return
	}
	b.openPageMenuTab(ev.Handle, ev.LinkURL, causeContextMenuLink, ev.LinkURL, ev.LinkBackground, ev.LinkReferrer)
}

// openPageMenuTab opens target in a new tab for a page menu item chosen in the
// tab at handle; item names the menu item (a visibility cause) and logTarget is
// what receipts may show of target. The tab must still be the active one, but
// for a link: it can be clicked in a small window while another tab shows. The
// person's choice acts even while an agent drives (gormlin:189 #4): the driving
// operation is marked so its next browser call re-reads. A CEF menu callback
// only reports the choice: creating a tab may wait on the host queue, so it
// must not hold the engine callback or event fanout. A tab opened from a secure tab is a secure tab.
func (b *browserWiring) openPageMenuTab(handle cef.Handle, target, item, logTarget string, background bool, referrer int) {
	b.mu.Lock()
	opener := b.tabs[handle]
	link := item == causeContextMenuLink
	// Handle 0: a link's own window (Shift+click) while no ordinary tab is open. The new tab is an ordinary one.
	active := (b.activeHandle == handle || link) && (opener != nil || link && handle == 0) && !b.shuttingDown
	sourceTabID := b.activeTabID
	opts := tabOptionsFromOpener(opener, item)
	// The page asked for it, not an operation: an agent's turn that ends meanwhile does not take the tab back.
	opts.openerHandle, opts.background, opts.pageOwner, opts.linkReferrer = handle, background, true, referrer
	b.mu.Unlock()
	if !active {
		b.log.Info("browser context menu tab refused", "module", string(seam.ModuleBrowser),
			"receipt", true, "handle", handle, "item", item, "reason", "stale_tab")
		return
	}
	logTarget = tabLogURL(opts.private, opts.secure, logTarget)
	work, finish, err := b.beginOrdinaryWork(context.Background())
	if err != nil {
		b.log.Info("browser context menu tab refused", "module", string(seam.ModuleBrowser),
			"receipt", true, "handle", handle, "item", item, "reason", "browser_closing", "error", err)
		return
	}
	marked := seam.OpaqueID("")
	if b.ownership != nil {
		b.fileGateEpoch.Add(1)
		marked = b.ownership.MarkOperatorActed(item, sourceTabID)
	}
	b.startBrowserSettlement(func() {
		defer finish()
		ctx, cancel := context.WithTimeout(work, 20*time.Second)
		defer cancel()
		tabID, err := b.createTabWith(ctx, target, false, opts)
		if err != nil {
			b.log.Warn("browser context menu tab failed", "effect", "page_menu_item_not_opened_in_a_new_tab",
				"module", string(seam.ModuleBrowser), "receipt", true, "handle", handle, "item", item,
				"secure", opts.secure, "url", logTarget, "marked_operation_id", marked, "error", err)
			return
		}
		b.log.Info("browser context menu tab opened", "module", string(seam.ModuleBrowser),
			"receipt", true, "source_handle", handle, "item", item, "tab_id", tabID, "secure", opts.secure,
			"url", logTarget, "agent_driving", marked != "", "marked_operation_id", marked)
	})
}
