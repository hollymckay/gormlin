package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/neterr"
)

const causeExtensionWindow = "extension_window"

func (b *browserWiring) openExtensionWindow(ctx context.Context, host *cef.Host, address string, private bool) (replacement cef.ExtensionWindowReplacement, err error) {
	b.mu.Lock()
	available := b.adapter != nil && b.adapter.host == host && (private || (b.attached && b.stageVisible)) &&
		!b.workClosing && !b.shuttingDown
	b.mu.Unlock()
	if !available {
		return replacement, cef.ErrExtensionShellUnavailable
	}

	target := address
	if target == "" && private {
		target = privateBrowserHomeURL
	} else if target == "" {
		target = b.newTabURL(address, causeExtensionWindow, true)
	}
	tabID, err := b.createTabWith(ctx, target, false, tabCreateOptions{
		cause: causeExtensionWindow, private: private,
	})
	replacement.TabID = tabID
	if !private && tabID != "" {
		op := b.extensionReplacementCreation(tabID, err)
		replacement.Rollback = func(ctx context.Context, cause error) error {
			return b.rollbackExtensionReplacement(ctx, op, cause)
		}
	}
	if err != nil {
		return replacement, err
	}
	// Wait for the address fan-out to observe the replacement document.
	// Native navigation acceptance alone can still lead to a load error.
	poll := time.NewTicker(40 * time.Millisecond)
	defer poll.Stop()
	for {
		b.mu.Lock()
		tab := b.tabByIDLocked(tabID)
		activeTabID := b.activeTabID
		committed, unselected, failed := b.extensionReplacementCommitLocked(tab, target)
		var owner *browserPopupAdoption
		if tab != nil {
			owner = tab.adoption
		}
		b.mu.Unlock()
		if failed == nil && committed && owner != nil && b.popupAdoptionLive(owner) {
			replacement.Unselected = unselected
			if replacement.Unselected {
				b.log.Info("browser extension replacement accepted unselected", "module", "browser", "receipt", true,
					"tab_id", tabID, "browser_key", owner.key.String(), "active_tab_id", activeTabID,
					"private", private, "effect", "tab_retained_in_strip")
			}
			return replacement, nil
		}
		if failed == nil {
			select {
			case <-ctx.Done():
				failed = ctx.Err()
			case <-poll.C:
				continue
			}
		}
		if private && owner != nil {
			b.failPopupAdoption(owner, failed)
		}
		return replacement, failed
	}
}

// The creation driver settled presentation before this check. The selected
// sibling's stage can still be settling while this replacement commits.
func (b *browserWiring) extensionReplacementCommitLocked(tab *browserTabState, target string) (committed, unselected bool, err error) {
	if tab != nil && tab.loadErrorCode != 0 {
		return false, false, fmt.Errorf("%w: replacement load failed: %s", cef.ErrExtensionTabNotShown, neterr.Text(int(tab.loadErrorCode)))
	}
	if tab == nil || tab.creation == nil || !tab.creation.navigationAccepted ||
		b.workClosing || b.shuttingDown || tab.LoadError != "" || tab.initialReplayCanceled {
		return false, false, cef.ErrExtensionTabNotShown
	}
	committed = (tab.initialReplayObserved || target == "about:blank") && extensionTargetCommitted(tab.URL, target)
	return committed, b.activeTabID != tab.ID, nil
}

func (b *browserWiring) extensionReplacementCreation(tabID string, err error) *browserTabCreation {
	var pending *tabCreationPendingError
	if errors.As(err, &pending) {
		return pending.operation
	}
	var settled *tabCreationResultError
	if errors.As(err, &settled) {
		return settled.operation
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if tab := b.tabByIDLocked(tabID); tab != nil {
		return tab.creation
	}
	return nil
}

func (b *browserWiring) rollbackExtensionReplacement(ctx context.Context, op *browserTabCreation, cause error) error {
	if op == nil {
		return nil // creation completed and its tab is already gone
	}
	select {
	case <-op.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	if !op.registered {
		return nil
	}
	req, err := op.cleanup, op.cleanupErr
	if op.err == nil {
		req, err = b.failPopupAdoption(op.adoption, cause)
	}
	if err != nil || req == nil {
		return err
	}
	select {
	case <-req.closed:
		return nil
	case <-req.declined:
		return cef.ErrCloseDeclined
	case <-req.failed:
		return req.failure
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (b *browserWiring) postPrivateExtensionWindowOutcome(failed bool) {
	b.mu.Lock()
	b.privateExtensionNotice = ""
	if failed {
		b.privateExtensionNotice = "Could not open the extension’s private tab. Try again."
	}
	b.mu.Unlock()
	b.postState()
}

func extensionTargetCommitted(observed, target string) bool {
	if observed == target {
		return true
	}
	// A configured Home can omit the origin's slash, which Chromium inserts
	// on commit. Comparing a path with and without its slash would also allow
	// redirects to a different document, so only normalize origin paths.
	u, err := url.Parse(target)
	if err != nil || u.Host == "" || u.Path != "" {
		return false
	}
	u.Path = "/"
	return observed == u.String()
}
