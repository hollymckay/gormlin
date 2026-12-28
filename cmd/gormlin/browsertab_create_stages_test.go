package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

// Start at publication, after native identity validation. BrowserKey is
// opaque outside cef, so the staged target and registered child share the
// zero key. None of these selections may dispatch a native effect.
func TestCreatedTabYieldsPresentation(t *testing.T) {
	var log bytes.Buffer
	a := &browserPopupAdoption{host: &cef.Host{}, tabID: "B", initialActive: 1, initialTabID: "A"}
	a.activation.host, a.activation.activeID = a.host, a.tabID
	a.activation.activation = &browserRestoreActivation{target: a.key, targetID: a.tabID}
	op := &browserTabCreation{ctx: context.Background(), adoption: a, opts: tabCreateOptions{cause: causeOSURLOpen}}
	newer := &browserTabRestoreState{activeID: a.tabID}
	child := &browserTabState{ID: a.tabID, Handle: a.key.Handle(), Key: a.key, selection: newer, adoption: a}
	b := &browserWiring{log: slog.New(slog.NewTextHandler(&log, nil)), activeHandle: 1, activeTabID: "A", attached: true,
		tabs: map[cef.Handle]*browserTabState{1: {ID: "A", Handle: 1}, child.Handle: child, 2: {ID: "C", Handle: 2}}}
	if !b.adoptionSelectionCurrent(a) {
		t.Fatal("returning to A should pass the creation precheck")
	}
	// Selecting B and then A leaves B's newer owner in place. Returning an
	// error here sends a successfully registered child to failPopupAdoption.
	if err := b.presentCreatedTab(op); err != nil {
		t.Fatalf("A -> B -> A failed creation: %v", err)
	}
	if b.activeTabID != "A" || child.selection != newer || a.activation.activation.claimed {
		t.Fatal("creation took the newer selection")
	}

	// A different active tab after the precheck must block publication even
	// if nobody has selected B yet.
	child.selection = nil
	b.activeHandle, b.activeTabID = 2, "C"
	if err := b.presentCreatedTab(op); err != nil {
		t.Fatalf("active tab changed before claim: %v", err)
	}
	if b.activeTabID != "C" || child.selection != nil || a.activation.activation.claimed {
		t.Fatal("creation published over C")
	}

	// A newer selection of B after claim produces a wrapped supersession
	// from deferred activation. Even though B is attached, it owns focus.
	log.Reset()
	a.activation.activation.claimed = true
	child.selection = newer
	b.activeHandle, b.activeTabID = child.Handle, child.ID
	if err := b.presentCreatedTab(op); err != nil {
		t.Fatalf("reselection after claim failed creation: %v", err)
	}
	if child.selection != newer || !strings.Contains(log.String(), "presentation yielded selection") || strings.Contains(log.String(), "visible_tab_created") {
		t.Fatalf("expected yield without reclaiming selection or focus: %s", log.String())
	}

	// The already-attached shortcut returns success, not a supersession.
	// It must not transfer focus on the newer selection's behalf either.
	a.activation.activation = nil
	log.Reset()
	if err := b.presentCreatedTab(op); err != nil || strings.Contains(log.String(), "visible_tab_created") {
		t.Fatalf("already attached under a newer owner: %v, %s", err, log.String())
	}
}

func TestCreatedTabPropagatesPresentationFailures(t *testing.T) {
	a := &browserPopupAdoption{host: &cef.Host{}, tabID: "B"}
	a.activation.activeID = a.tabID
	op := &browserTabCreation{ctx: context.Background(), adoption: a}
	child := &browserTabState{ID: a.tabID, Key: a.key, Handle: a.key.Handle()}
	b := &browserWiring{log: slog.New(slog.DiscardHandler), tabs: map[cef.Handle]*browserTabState{child.Handle: child}}
	for _, c := range []struct {
		failure error
		want    int
	}{
		{errRestoreGeometrySuperseded, adoptionPresentationLimit},
		{context.Canceled, 1},
		{errors.New(errRestoreSelectionSuperseded.Error()), 1},
	} {
		calls := 0
		a.activation.nativeGuard = func() error { calls++; return c.failure }
		if err := b.presentCreatedTab(op); err != c.failure || calls != c.want {
			t.Errorf("presentation = %v after %d attempts, want %v after %d", err, calls, c.failure, c.want)
		}
	}
	child.ID = "replacement"
	lost := fmt.Errorf("presentation: %w", errRestoreSelectionSuperseded)
	a.activation.nativeGuard = func() error { return lost }
	if err := b.presentCreatedTab(op); err != lost {
		t.Fatalf("replacement at same handle: got %v, want %v", err, lost)
	}
}
