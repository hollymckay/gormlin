package main

import (
	"errors"
	"log/slog"
	"testing"
	"testing/synctest"

	"github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func testBootLog() (*slog.Logger, *lockedBuffer) {
	buf := &lockedBuffer{}
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})), buf
}

// Class 6: an operation without a site gate must fail startup but retain capacity until the pump exits.
func TestReplayGuardHeadlessSiteStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		native, pool := newFakeHeadlessPool(t)
		native.manual = true
		pool.page = func(c headlessCreation, o cef.AgentCreationObservation, id seam.OpaqueID) headlessPage {
			page := native.page(c, o, id)
			page.surface = &headlessSurface{operation: id, session: &cef.AgentSession{}}
			return page
		}
		pool.mu.Lock()
		lease, err := pool.reserveLocked("operation", t.Context().Done(), t.Context(), false, nil)
		pool.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		c := <-native.opened
		c.settle(nil)
		synctest.Wait()
		wantClosed(t, lease.ready, "worker setup")
		wantClosed(t, c.abandoned, "site refusal")
		if !errors.Is(lease.err, errSiteGateMissing) || lease.family != nil {
			t.Fatal("operation started without site rules")
		}
		c.retire()
		synctest.Wait()
		select {
		case <-lease.released:
			t.Error("capacity released before the pump exited")
		default:
		}
		c.exitPump()
		synctest.Wait()
		wantClosed(t, lease.released, "worker retirement")
	})
}
