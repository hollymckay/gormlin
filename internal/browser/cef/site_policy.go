//go:build windows || darwin || linux

package cef

/*
#include "shim.h"
#include "shim_site_policy.h"
*/
import "C"

import (
	"context"
	"errors"
	"runtime/cgo"
	"sync"
	"sync/atomic"
	"unsafe"
)

// SiteHop is where in a page's life a URL was checked.
type SiteHop string

const (
	SiteHopNavigation SiteHop = "navigation"
	SiteHopFrame      SiteHop = "frame"
	SiteHopRedirect   SiteHop = "redirect"
	SiteHopResource   SiteHop = "resource"
	SiteHopPopup      SiteHop = "popup"
	SiteHopCommit     SiteHop = "commit"
	SiteHopWorker     SiteHop = "worker"
	// SiteHopWebSocket is a connection of an invisible browser, checked by the
	// host's own listener (cmd/gormlin/browser_site_private.go).
	SiteHopWebSocket SiteHop = "websocket"
	// SiteHopConnection is a connection of a visible tab's profile that the
	// address check refused (cmd/gormlin/browser_site_relay.go).
	SiteHopConnection SiteHop = "connection"
)

var siteHops = map[C.int]SiteHop{
	C.SHIM_SITE_NAVIGATION: SiteHopNavigation, C.SHIM_SITE_FRAME: SiteHopFrame,
	C.SHIM_SITE_REDIRECT: SiteHopRedirect, C.SHIM_SITE_RESOURCE: SiteHopResource,
	C.SHIM_SITE_POPUP: SiteHopPopup, C.SHIM_SITE_COMMIT: SiteHopCommit,
	C.SHIM_SITE_WORKER: SiteHopWorker,
}

type SiteVerdict int

const (
	SiteAllow   SiteVerdict = C.SHIM_SITE_ALLOW
	SiteDeny    SiteVerdict = C.SHIM_SITE_DENY
	SitePending SiteVerdict = C.SHIM_SITE_PENDING
)

// SiteRequest is one URL a CEF thread asks about. BrowserID is 0 for a worker
// request of a profile shared by tabs; Known is false for a browser the
// lifecycle census never published. Ticket is nil on the UI thread, which
// cannot hold a request: SitePending is only an answer when it is set.
type SiteRequest struct {
	BrowserID      int
	Known          bool
	PrivateProfile bool // the worker belongs to the private profile
	Hop            SiteHop
	URL, Initiator string
	Ticket         *SiteTicket
}

// SiteGate decides requests of agent-driven browsers. Its methods run on CEF's
// UI and IO threads: they answer from memory, without DNS, lock waits or calls
// into the Host. Opened and Closed follow the browser census; opener is the
// page that opened a popup, else 0.
type SiteGate interface {
	Check(SiteRequest) SiteVerdict
	Opened(browserID, openerID int)
	Closed(browserID int)
	// Stop refuses every held request. The host calls it after the last browser
	// closed and before CEF shuts down.
	Stop()
}

// The gate and the browser census are package state, like secureGate, so a CEF
// thread reads them without the Host's locks. CEF never reuses a browser ID.
var (
	siteGate    atomic.Pointer[SiteGate]
	siteTargets sync.Map // int browser ID -> BrowserKey
)

func (h *Host) SetSiteGate(gate SiteGate) {
	siteGate.Store(&gate)
	h.log.Info("cef.site_gate_set", "module", moduleBrowser, "receipt", true)
}

// SetSiteDriving turns the native hooks on while any agent drives a browser.
func SetSiteDriving(driving bool) {
	active := C.int(0)
	if driving {
		active = 1
	}
	C.shim_site_set_active(active)
}

// SiteBrowserID finds the live CEF browser ID behind key. A popup's handle is
// assigned after creation, so the host-qualified token identifies it.
func SiteBrowserID(key BrowserKey) (id int, ok bool) {
	siteTargets.Range(func(k, v any) bool {
		if live := v.(BrowserKey); live.epoch == key.epoch && live.token == key.token {
			id, ok = k.(int), true
		}
		return !ok
	})
	return id, ok
}

// trackSiteTarget mirrors the lifecycle census for the site gate. UI thread.
func trackSiteTarget(key BrowserKey, browserID, openerID, state int) {
	if browserID <= 0 || state != 1 && state != 2 {
		return
	}
	gate := siteGate.Load()
	if state == 2 {
		siteTargets.Delete(browserID)
		if gate != nil {
			(*gate).Closed(browserID)
		}
		return
	}
	_, seen := siteTargets.Swap(browserID, key)
	if !seen && gate != nil {
		(*gate).Opened(browserID, max(openerID, 0))
	}
}

//export goCefSiteCheck
func goCefSiteCheck(browserID, privateScope, hop C.int, raw *C.ushort, length C.int, initiator *C.ushort, initiatorLen C.int, callback unsafe.Pointer) C.int {
	gate := siteGate.Load()
	if gate == nil || siteURLIsInline(raw, length) {
		return C.SHIM_SITE_ALLOW
	}
	request := SiteRequest{BrowserID: int(browserID), PrivateProfile: privateScope != 0, Hop: siteHops[hop],
		URL: decodeUTF16(raw, length), Initiator: decodeUTF16(initiator, initiatorLen)}
	_, request.Known = siteTargets.Load(request.BrowserID)
	if callback != nil {
		request.Ticket = &SiteTicket{callback: callback}
	}
	return C.int((*gate).Check(request))
}

// siteURLIsInline skips data: URLs, which carry their whole body and never
// reach the network.
func siteURLIsInline(raw *C.ushort, length C.int) bool {
	return length >= 5 && decodeUTF16(raw, 5) == "data:"
}

// SiteTicket is one request CEF holds until Settle. Settle works once, from any
// goroutine.
type SiteTicket struct {
	callback unsafe.Pointer
	settled  atomic.Bool
}

func (t *SiteTicket) Settle(allow bool) {
	if t == nil || t.callback == nil || !t.settled.CompareAndSwap(false, true) {
		return
	}
	decision := C.int(0)
	if allow {
		decision = 1
	}
	C.shim_site_decide(t.callback, decision)
}

// drainSiteGate reports whether CEF may shut down: no held request is left.
func drainSiteGate() bool {
	if gate := siteGate.Load(); gate != nil {
		(*gate).Stop()
	}
	return C.shim_site_callbacks() == 0
}

// FrameURLs reads the address of every frame in the tab, for the origins its
// workers may act for.
func (h *Host) FrameURLs(ctx context.Context, key BrowserKey) ([]string, error) {
	var urls []string
	err := h.DoContentContext(ctx, func() error {
		// A replaced or retired handle would answer for whichever browser CEF
		// put at that ID, so the frame origins are refused before they are read.
		if err := h.browserGuard(key)(); err != nil {
			h.log.Info("cef.frame_urls.refused", "module", moduleBrowser, "receipt", true,
				"handle", int(key.handle), "cause", err)
			return err
		}
		collect := func(url string) { urls = append(urls, url) }
		token := cgo.NewHandle(collect)
		defer token.Delete()
		if C.shim_site_frame_origins(C.int(key.handle), C.ulonglong(token)) == 0 {
			return errors.New("cef: the tab's frames could not be read")
		}
		return nil
	})
	return urls, err
}

//export goCefSiteFrameOrigin
func goCefSiteFrameOrigin(token C.ulonglong, raw *C.ushort, length C.int) {
	if !siteURLIsInline(raw, length) {
		cgo.Handle(token).Value().(func(string))(decodeUTF16(raw, length))
	}
}
