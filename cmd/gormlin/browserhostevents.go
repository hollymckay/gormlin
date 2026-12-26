package main

import (
	"strconv"

	"github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/neterr"
	"github.com/jeffpierce/gormlin/internal/seam"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

// netErrAborted is Chromium's ERR_ABORTED: a navigation cancelled by Stop or
// replaced by a newer one, which leaves the committed page in place.
const netErrAborted = neterr.Aborted

func (b *browserWiring) forwardToolHostEvent(ev cef.Event, private bool) {
	event := browsertools.HostEvent{Kind: hostEventKind(ev.Kind)}
	if !private {
		switch ev.Kind {
		case cef.EventTitle:
			event.Data = ev.Title
		case cef.EventAddress:
			event.Data = ev.Address
		case cef.EventLoadError:
			event.Data = ev.LoadError.URL
		}
	}
	select {
	case b.adapter.events <- event:
	default:
		b.log.Debug("browser host event dropped (no waiter)", "module", string(seam.ModuleBrowser), "kind", event.Kind)
	}
}

func hostEventKind(k cef.EventKind) string {
	switch k {
	case cef.EventTitle:
		return browsertools.HostEventTitle
	case cef.EventAddress:
		return browsertools.HostEventAddress
	case cef.EventCreated:
		return browsertools.HostEventCreated
	case cef.EventBeforeClose:
		return browsertools.HostEventBeforeClose
	case cef.EventLoadEnd:
		return browsertools.HostEventLoadEnd
	case cef.EventLoadError:
		return browsertools.HostEventLoadError
	case cef.EventLoadStart:
		return browsertools.HostEventLoadStart
	default:
		return "EVENT_" + strconv.Itoa(int(k))
	}
}
