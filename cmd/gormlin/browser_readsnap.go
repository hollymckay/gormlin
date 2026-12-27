package main

// browser_readsnap.go -- the read snapshot store behind read_page and
// read_accessibility_tree: its construction, the owner (the tab's target) a
// snapshot and its cursors belong to, the whole-page extraction ports, and the
// invalidation hooks. A tab's snapshots go stale on main-frame document commit
// (navigated), tab close and renderer gone (closed). Same-document changes (an
// SPA route, a chat still streaming) keep them: that is what makes paging
// consistent while the page changes.

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/browser/dom"
	"github.com/jeffpierce/gormlin/internal/browser/readsnap"
)

// newBrowserReadSnapshots is the one store both browser paths share, so the
// 64 MiB total bounds every tab and every headless worker together.
func newBrowserReadSnapshots(log *slog.Logger) *readsnap.Store {
	return readsnap.New(readsnap.Options{Logger: log})
}

// readSnapshots is the shared store for a headless lease (nil without wiring:
// the family then uses its process default).
func (p *headlessBrowsers) readSnapshots() *readsnap.Store {
	if p.wiring == nil {
		return nil
	}
	return p.wiring.readSnaps
}

func visibleSnapshotOwner(handle cef.Handle) string { return fmt.Sprintf("tab:%d", handle) }

// readSnapshotInvalidation is the decision: which native event ends a tab's
// snapshots, and why. "" keeps them.
func readSnapshotInvalidation(ev cef.Event) (readsnap.StaleReason, string) {
	switch ev.Kind {
	case cef.EventBeforeClose:
		return readsnap.ReasonClosed, "tab_closed"
	case cef.EventRenderGone:
		return readsnap.ReasonClosed, "renderer_gone"
	case cef.EventNativeNavigation:
		n := ev.Native
		if n != nil && n.Flags&cef.NativeFlagMainFrame != 0 &&
			(n.Phase == cef.NativeDocumentCommit || n.Phase == cef.NativeDocumentCreated) {
			return readsnap.ReasonNavigated, "main_frame_" + string(n.Phase)
		}
	}
	return "", ""
}

// invalidateReadSnapshots runs on the fanout goroutine for every host event.
func (b *browserWiring) invalidateReadSnapshots(ev cef.Event) {
	if b.readSnaps == nil || ev.Handle <= 0 {
		return
	}
	reason, cause := readSnapshotInvalidation(ev)
	if reason == "" {
		return
	}
	owner := visibleSnapshotOwner(ev.Handle)
	if n := b.readSnaps.Invalidate(owner, reason); n > 0 {
		b.log.Debug("browser read snapshots dropped for tab", "module", "browser", "component", "readsnap",
			"owner", owner, "reason", string(reason), "cause", cause, "snapshots", n)
	}
}

// invalidateReadSnapshots is the headless page's hook, called from its pump.
func (s *headlessSurface) invalidateReadSnapshots(kind cef.EventKind) {
	if s.readSnaps == nil {
		return
	}
	var reason readsnap.StaleReason
	switch kind {
	case cef.EventFetchLoadEnd, cef.EventFetchLoadError:
		reason = readsnap.ReasonNavigated
	case cef.EventFetchRenderGone, cef.EventFetchClosed:
		reason = readsnap.ReasonClosed
	default:
		return
	}
	if n := s.readSnaps.Invalidate(s.targetID, reason); n > 0 {
		s.log.Debug("browser read snapshots dropped for headless page", "module", "browser", "component", "readsnap",
			"owner", s.targetID, "operation_id", s.operation, "reason", string(reason), "cause", kind.String(), "snapshots", n)
	}
}

// quietNativeReads marks an extraction's evaluations (the walk and every chunk
// pull) so their per-evaluation receipts log at DEBUG, here and in the cef
// bridge (cef.read.reserved / dispatched / reply); the read's one INFO is the
// tool's. Failures keep their level.
func quietNativeReads(ctx context.Context) context.Context {
	return cef.WithQuietReadReceipts(ctx)
}

func nativeReadLogLevel(ctx context.Context, err error) slog.Level {
	if cef.QuietReadReceipts(ctx) && err == nil {
		return slog.LevelDebug
	}
	return slog.LevelInfo
}

// SnapshotOwner names the tab a cursor must belong to, without a page read.
func (d cefDOM) SnapshotOwner(ctx context.Context) (string, error) {
	handle := d.hostAdapter.currentHandle(ctx)
	if handle <= 0 {
		return "", &dom.NativeReadError{Code: "unavailable"}
	}
	return visibleSnapshotOwner(handle), nil
}

// ExtractPage walks the active tab once, pinned to that tab, and refuses the
// result if the tab or its document changed during the walk.
func (d cefDOM) ExtractPage(ctx context.Context, req dom.ExtractRequest) (string, dom.Extraction, error) {
	scope, err := d.currentAuditScope()
	if err != nil {
		return "", dom.Extraction{}, err
	}
	if binding, ok := browserTargetFromContext(ctx); ok && binding.handle != scope.handle {
		return "", dom.Extraction{}, &dom.NativeReadError{Code: "stale_context"}
	}
	readCtx := withBrowserTarget(quietNativeReads(ctx), browserTargetBinding{handle: scope.handle,
		targetID: scope.targetID, generation: scope.generation})
	page, err := dom.NativeExtract(readCtx, d.hostAdapter.nativeRead, req, nil, dom.FilledOrigins{})
	if err != nil {
		return "", dom.Extraction{}, err
	}
	if !d.auditScopeUnchanged(scope) {
		return "", dom.Extraction{}, &dom.NativeReadError{Code: "stale_context"}
	}
	if d.wiring != nil && !d.wiring.tabPrivate(scope.handle) {
		d.wiring.observeSourceRead(ctx, page.URL)
	}
	return visibleSnapshotOwner(scope.handle), page, nil
}

func (d headlessDOM) SnapshotOwner(context.Context) (string, error) { return d.surface.targetID, nil }

func (d headlessDOM) ExtractPage(ctx context.Context, req dom.ExtractRequest) (string, dom.Extraction, error) {
	before := d.surface.observation().DocumentRevision
	d.surface.fields.RLock()
	defer d.surface.fields.RUnlock()
	page, err := dom.NativeExtract(quietNativeReads(ctx), d.surface.nativeRead, req, nil, d.surface.origins)
	if err == nil && d.surface.observation().DocumentRevision != before {
		return "", dom.Extraction{}, &dom.NativeReadError{Code: "stale_context"}
	}
	return d.surface.targetID, page, err
}
