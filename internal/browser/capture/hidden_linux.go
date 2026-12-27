//go:build linux

package capture

import (
	"context"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/composite"
	"github.com/jezek/xgb/damage"
	"github.com/jezek/xgb/xproto"
)

// CaptureHidden reads a hidden page's window while it is mapped left of the
// shell's edge. Its pixels are in the backing pixmap a HiddenHold keeps.
func CaptureHidden(ctx context.Context, window, _ uintptr, ownerPID uint32, _ MainDispatch) (Result, error) {
	return Capture(ctx, window, ownerPID)
}

// HiddenHold gives a hidden page's window a backing pixmap from before it is
// mapped until Close, and hears of each frame drawn into it. Without the pixmap
// X drops everything drawn into a window that is clipped away.
type HiddenHold struct {
	conn   *xgb.Conn
	frames chan struct{}
}

func HoldHidden(window uintptr) (*HiddenHold, error) {
	conn, err := xgb.NewConn()
	if err != nil {
		return nil, x11Error("capture_unavailable", "x11_connection")
	}
	hold := &HiddenHold{conn: conn, frames: make(chan struct{}, 1)}
	fail := func(stage string) (*HiddenHold, error) {
		conn.Close()
		return nil, x11Error("capture_unavailable", stage)
	}
	if composite.Init(conn) != nil || damage.Init(conn) != nil {
		return fail("xcomposite_or_xdamage_extension")
	}
	if _, err = composite.QueryVersion(conn, 0, 4).Reply(); err != nil {
		return fail("xcomposite_version")
	}
	if _, err = damage.QueryVersion(conn, 1, 1).Reply(); err != nil {
		return fail("xdamage_version")
	}
	if composite.RedirectWindowChecked(conn, xproto.Window(window), composite.RedirectAutomatic).Check() != nil {
		return fail("xcomposite_redirect")
	}
	id, err := damage.NewDamageId(conn)
	if err != nil || damage.CreateChecked(conn, id, xproto.Drawable(window), damage.ReportLevelRawRectangles).Check() != nil {
		return fail("xdamage_create")
	}
	go func() {
		for {
			event, eventErr := conn.WaitForEvent()
			if event == nil && eventErr == nil {
				return // closed
			}
			if _, drawn := event.(damage.NotifyEvent); drawn {
				select {
				case hold.frames <- struct{}{}:
				default:
				}
			}
		}
	}()
	return hold, nil
}

// Settle waits until the page has drawn and then draws nothing for 100 ms, or
// for 500 ms on a page that keeps moving, whose frames are current by then.
func (h *HiddenHold) Settle(ctx context.Context) error {
	select {
	case <-h.frames:
	case <-ctx.Done():
		return linuxContextError(ctx, "hidden_page_not_drawn")
	}
	moving := time.NewTimer(500 * time.Millisecond)
	defer moving.Stop()
	for {
		select {
		case <-h.frames:
		case <-time.After(100 * time.Millisecond):
			return nil
		case <-moving.C:
			return nil
		case <-ctx.Done():
			return linuxContextError(ctx, "hidden_page_settle")
		}
	}
}

func (h *HiddenHold) Close() { h.conn.Close() }
