package main

import (
	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// routeChromeEvent handles the keyboard, download, find-in-page and page
// activation events and reports whether it consumed the event.
func (b *browserWiring) routeChromeEvent(ev cef.Event) bool {
	switch ev.Kind {
	case cef.EventKeyboard:
		b.routeKeyboardShortcut(ev)
	case cef.EventFavicon:
		b.observeFavicon(ev)
	case cef.EventDownload:
		b.observeDownload(ev)
	case cef.EventDownloadUnfollowed:
		b.followDownloadFile(ev)
	case cef.EventDownloadPopup:
		b.settleBlankPopup(ev.Handle, ev.DownloadPopup, causeDownloadPopup) // its row in the Downloads list says the rest
	case cef.EventDownloadRefused:
		// The existing browser chrome mode notice is visible on every tab,
		// including when a refused pending download has no tab handle yet.
		b.postSecureNotice(ev.DownloadRefusalCode, ev.Download.Failure, ev.Handle)
	case cef.EventFindResult:
		b.observeFindResult(ev)
	case cef.EventPageActivated:
		b.observePageActivation(ev)
	case cef.EventKeyboardReturn:
		b.observeKeyboardReturn(ev)
	default:
		return b.routePageAccessEvent(ev)
	}
	return true
}

// addChromeState adds the downloads list and find state to the posted browser state.
func (b *browserWiring) addChromeState(state *seam.BrowserStateEvent) {
	state.Downloads = b.chrome.downloadsCopy()
	state.Find = b.chrome.findCopy()
	state.PageRules = b.pageRules()
	page := b.publishPageTextLocked()
	state.PagePermissions, state.Popups, state.JSDialogs, state.SecureTextSeq = page.prompts, page.popups, page.dialogs, page.seq
}
