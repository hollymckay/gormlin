package main

import (
	"context"
	"fmt"
	"net/url"
	"runtime"
	"strings"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/browser/origin"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// View page source and Search the web open a new Gormlin tab, as Chrome opens
// them in a new tab: from the page menu (shim_context_menu.c) and, for View
// page source, the keyboard. A secure tab's source or search opens in a secure
// tab, so nothing from it reaches a normal tab's history.

// viewSourceKeyAction maps Chrome's View page source chord: Ctrl+U on Windows
// and Linux, Command+Option+U on macOS. The shim reports it only after the page
// left the key unhandled (shim_keyboard.c), so a web editor's Ctrl+U still
// underlines.
func viewSourceKeyAction(key, modifiers int64) (string, string, bool) {
	chord := cefControlDown
	if runtime.GOOS == "darwin" {
		chord = cefCommandDown | cefAltDown
	}
	mods := modifiers & (cefShiftDown | cefControlDown | cefAltDown | cefCommandDown | cefAltGrDown)
	if key != 0x55 || mods != chord {
		return "", "", false
	}
	return "U", "view_source", true
}

// viewSourceTarget is the view-source: address of a page, or why it has none.
func viewSourceTarget(page string) (string, string) {
	parsed, err := url.Parse(page)
	switch {
	case page == "" || err != nil || parsed.Scheme == "":
		return "", "page_address_unavailable"
	case strings.EqualFold(parsed.Scheme, "view-source"):
		return "", "page_is_already_source"
	}
	return "view-source:" + page, ""
}

// searchSelectionURL is the configured search engine's address for the
// selected text, or why there is none. Runs of white space become one space,
// as in the menu label, and the text is escaped as the address bar's search
// escapes it.
func searchSelectionURL(prefix, selection string) (string, string) {
	query := strings.Join(strings.Fields(selection), " ")
	switch {
	case query == "":
		return "", "selection_empty"
	case prefix == "":
		return "", "search_engine_unavailable"
	}
	return prefix + strings.ReplaceAll(url.QueryEscape(query), "+", "%20"), ""
}

// openContextMenuItemTab handles the page menu's View page source and Search
// the web items. The selected text is never logged; a search receipt shows
// the engine's origin only.
func (b *browserWiring) openContextMenuItemTab(ev cef.Event) {
	if ev.Kind == cef.EventContextViewSource {
		target, refused := viewSourceTarget(ev.ContextTarget)
		if refused != "" {
			b.log.Info("browser context menu tab refused", "module", string(seam.ModuleBrowser),
				"receipt", true, "handle", ev.Handle, "item", causeViewSource, "reason", refused)
			return
		}
		b.openPageMenuTab(ev.Handle, target, causeViewSource, ev.ContextTarget, false, 0)
		return
	}
	prefix := ""
	if b.searchPrefix != nil {
		prefix = b.searchPrefix()
	}
	target, refused := searchSelectionURL(prefix, ev.ContextTarget)
	if refused == "search_engine_unavailable" {
		b.log.Warn("browser context menu tab refused", "effect", "selection_not_searched",
			"module", string(seam.ModuleBrowser), "receipt", true, "handle", ev.Handle,
			"item", causeSearchSelection, "reason", refused)
		return
	}
	if refused != "" {
		b.log.Info("browser context menu tab refused", "module", string(seam.ModuleBrowser),
			"receipt", true, "handle", ev.Handle, "item", causeSearchSelection, "reason", refused)
		return
	}
	b.openPageMenuTab(ev.Handle, target, causeSearchSelection, origin.Of(prefix), false, 0)
}

// viewTabSource opens the source of the tab at handle in a new tab, for the
// keyboard's View page source.
func (b *browserWiring) viewTabSource(ctx context.Context, handle cef.Handle) error {
	page := ""
	b.mu.Lock()
	opener := b.tabs[handle]
	if opener != nil {
		page = opener.URL
	}
	opts := tabOptionsFromOpener(opener, causeViewSource)
	b.mu.Unlock()
	target, refused := viewSourceTarget(page)
	if refused != "" {
		b.log.Info("browser view source refused", "module", string(seam.ModuleBrowser),
			"receipt", true, "handle", handle, "reason", refused)
		return fmt.Errorf("view page source: %s", refused)
	}
	tabID, err := b.createTabWith(ctx, target, false, opts)
	if err != nil {
		b.log.Warn("browser view source tab failed", "effect", "page_source_not_opened",
			"module", string(seam.ModuleBrowser), "receipt", true, "handle", handle,
			"secure", opts.secure, "url", tabLogURL(opts.private, opts.secure, page), "error", err)
		return err
	}
	b.log.Info("browser view source tab opened", "module", string(seam.ModuleBrowser),
		"receipt", true, "source_handle", handle, "tab_id", tabID, "secure", opts.secure,
		"url", tabLogURL(opts.private, opts.secure, page))
	return nil
}
