package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func closedTabStates(tabs []seam.BrowserTab) []browserTabState {
	result := make([]browserTabState, 0, len(tabs))
	for _, tab := range tabs {
		result = append(result, browserTabState{ID: tab.ID, URL: tab.URL, Title: tab.Title, Loading: tab.Loading, Pinned: tab.Pinned,
			frozenBasis: tab.RestoreBasis, closedAt: tab.ClosedAt, closeCause: tab.CloseCause})
	}
	return result
}

func (b *browserWiring) saveLibrary() error { return b.saveLibraryContext(context.Background()) }

func (b *browserWiring) saveLibraryContext(parent context.Context) error {
	if b.libraryStore == nil {
		b.log.Warn("browser session queue failed", "module", "browser", "receipt", true, "effect", "session_snapshot_not_accepted", "cause", "browser library store unavailable")
		return fmt.Errorf("browser library store unavailable")
	}
	// Serialize before capture, so an older capture cannot commit after a newer
	// close or navigation snapshot and undo the observed state.
	b.librarySaveMu.Lock()
	defer b.librarySaveMu.Unlock()
	if b.sessionSaveFenced() {
		return errBrowserSessionFenced
	}
	snapshot, keys := b.captureSession(b.configuredHomepage())
	snapshot, _ = b.startupRestartSnapshot(snapshot, keys)
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	_, sessionErr := b.libraryStore.QueueSession(ctx, snapshot)
	if sessionErr != nil {
		cause, _ := diag.RedactText(sessionErr.Error())
		if len(cause) > 512 {
			cause = cause[:512] + "..."
		}
		b.log.Warn("browser session queue failed", "module", "browser", "receipt", true,
			"effect", "session_snapshot_not_accepted", "cause", cause)
	}
	// Queue acceptance is not a durability receipt. The writer observer reports
	// current-intent success/failure, including timer writes after this returns.
	// A history storage failure must not undo an independently committed answer.
	historyErr := b.saveHistory(ctx, snapshot.History)
	return errors.Join(sessionErr, historyErr)
}
