package main

import (
	"context"
	"errors"
	"fmt"
	"sync"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

type browserPopupAdoption struct {
	mu                            sync.Mutex
	host                          *cef.Host
	key                           cef.BrowserKey
	tabID                         string
	background, secure            bool
	privateExtension              bool
	initialActive                 cef.Handle
	initialTabID                  string
	hide                          *cef.DispatchTicket
	activation                    browserTabRestoreState
	initialPreparation            *browserClosePreparation
	startedClosing, keepAfterStay bool
	err                           error
}

// Presentation waits never hold presentationMu. A canceled waiter rejoins the
// same effect, rather than deleting its live tab or issuing a replacement.
func (b *browserWiring) presentAdoptedTab(work context.Context, a *browserPopupAdoption) {
	ctx, cancel := context.WithTimeout(work, popupTabTimeout)
	defer cancel()
	if err := b.inheritPageOwner(ctx, a.key.Handle(), a.tabID, causePagePopupTab); err != nil {
		b.failPopupAdoption(a, err)
		return
	}
	b.mu.Lock()
	tab := b.tabs[a.key.Handle()]
	live := tab != nil && tab.Key == a.key && tab.ID == a.tabID
	visible := b.stageVisible
	b.mu.Unlock()
	if !live {
		return
	}
	if a.background || !visible {
		a.hide = a.host.ShowBrowser(ctx, a.key, false)
		_, err := a.hide.Wait(ctx)
		if ctx.Err() != nil {
			_, err = a.hide.Wait(context.Background())
		}
		if err != nil {
			b.failPopupAdoption(a, err)
			return
		}
	}
	if !a.background && b.adoptionSelectionCurrent(a) {
		err := b.presentPopupActivation(ctx, a)
		// No fresh epoch after timeout/cancellation. Existing tickets stay
		// retained on the tab for factual settlement or explicit Retry.
		if err != nil {
			b.failPopupAdoption(a, err)
			return
		}
	}
	b.mu.Lock()
	activated := b.activeHandle == a.key.Handle() && b.attached
	visible = b.stageVisible
	b.mu.Unlock()
	if activated {
		_ = b.focusNativeTab(ctx, a.host, a.key.Handle(), a.tabID, "page_tab_adopted", visible)
	}
	b.log.Info("browser popup tab adoption presentation settled", "module", "browser", "receipt", true,
		"tab_id", a.tabID, "browser_key", a.key.String(), "activated", activated)
	b.saveLibrary()
	b.postState()
}

func (b *browserWiring) adoptionSelectionCurrent(a *browserPopupAdoption) bool {
	if b.sessionSaveFenced() || b.browserWindowTearingDown() {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.activeHandle == a.initialActive && b.activeTabID == a.initialTabID
}

func (b *browserWiring) failPopupAdoption(a *browserPopupAdoption, err error) (*tabCloseRequest, error) {
	a.mu.Lock()
	a.err = err
	keep := a.keepAfterStay
	a.mu.Unlock()
	if a.host.BrowserClosed(a.key) {
		b.finishTabCloseKey(a.key, "popup_adoption_actual_close")
		return nil, nil
	}
	b.persistence.mu.Lock()
	preparation := b.persistence.preparation
	interrupted := preparation != a.initialPreparation || (preparation != nil && !preparation.declined)
	b.persistence.mu.Unlock()
	b.mu.Lock()
	tab := b.tabs[a.key.Handle()]
	live := tab != nil && tab.ID == a.tabID && tab.Key == a.key
	if live && tab.initialReplayCanceled {
		keep = true
	}
	keep = keep || b.workClosing || b.shuttingDown
	if live {
		tab.LoadError = "Popup presentation failed. The page remains open until its close is confirmed."
	}
	b.mu.Unlock()
	var req *tabCloseRequest
	var closeErr error
	effect := "tab_projection_gone"
	if live {
		effect = "tab_retained_in_strip"
	}
	if live && !a.startedClosing && !interrupted && !keep && !b.browserWindowTearingDown() {
		var presentation *cef.PresentationError
		var dispatch *cef.DispatchError
		ownerChanged := errors.As(err, &dispatch) && (dispatch.Code == "input_owner_rejected" || dispatch.Code == "native_input_owner_unavailable")
		if a.privateExtension || (!errors.As(err, &presentation) && !ownerChanged) {
			req, closeErr = b.requestTabClosePurpose(context.Background(), a.host, a.key.Handle(), a.tabID, false, tabCloseAdoptionFailure)
			if closeErr != nil {
				b.log.Warn("browser popup tab cleanup request failed", "module", "browser", "receipt", true,
					"tab_id", a.tabID, "browser_key", a.key.String(), "error", closeErr)
			} else {
				effect = "tab_retained_until_matching_native_close"
			}
		}
	}
	b.log.Warn("browser popup tab adoption pending cleanup", "module", "browser", "receipt", true,
		"tab_id", a.tabID, "browser_key", a.key.String(), "error", err, "effect", effect)
	b.postState()
	if req == nil && closeErr == nil && live {
		closeErr = fmt.Errorf("replacement tab %s retained during adoption cleanup", a.tabID)
	}
	return req, closeErr
}

func (b *browserWiring) keepAdoptedAfterStay(key cef.BrowserKey) {
	b.mu.Lock()
	tab := b.tabs[key.Handle()]
	var a *browserPopupAdoption
	if tab != nil && tab.Key == key {
		a = tab.adoption
	}
	b.mu.Unlock()
	if a != nil {
		a.mu.Lock()
		a.keepAfterStay = true
		a.mu.Unlock()
	}
}
