package main

import (
	"context"
	"errors"
	"fmt"
	"sync"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/shell"
)

type browserRestoreTab struct {
	saved             seam.BrowserTab
	creation          *cef.CreationTicket
	key               cef.BrowserKey
	registered        bool
	closed, receipted bool
	// deferred: the saved page waits for its selection, latched at registration
	// (browser_restore_defer.go); every later attempt leaves it blank.
	deferred       bool
	hide, navigate *cef.DispatchTicket
}

type browserTabRestoreState struct {
	mu                             sync.Mutex
	driving, initialized, complete bool
	onlyIfEmpty                    bool
	preserveCurrentAfterStay       bool
	activationMu                   sync.Mutex
	promptScope                    uint64
	nativeGuard                    func() error
	host                           *cef.Host
	activeID                       string
	rows                           []browserRestoreTab
	activation                     *browserRestoreActivation
}

// Reentry resumes the same retained native stages. It never loops over saved
// tabs issuing a second browser after a canceled waiter lost its result.
func (b *browserWiring) restoreSavedTabs(ctx context.Context, host *cef.Host, saved []seam.BrowserTab, activeID string) error {
	b.tabRestore.preserveCurrentAfterStay = true // this one startup cursor owns the field
	return b.resumeSavedTabs(ctx, host, &b.tabRestore, saved, activeID)
}

func (b *browserWiring) resumeSavedTabs(ctx context.Context, host *cef.Host, s *browserTabRestoreState, saved []seam.BrowserTab, activeID string) error {
	ctx = b.ordinaryEffectContext(ctx)
	s.mu.Lock()
	if s.driving {
		s.mu.Unlock()
		return fmt.Errorf("saved browser restore already advancing")
	}
	if s.initialized {
		if s.host != host || s.activeID != activeID || len(s.rows) != len(saved) {
			s.mu.Unlock()
			return fmt.Errorf("saved browser restore owner/input changed")
		}
		for i := range saved {
			if s.rows[i].saved.ID != saved[i].ID || s.rows[i].saved.URL != saved[i].URL {
				s.mu.Unlock()
				return fmt.Errorf("saved browser restore input changed")
			}
		}
	} else {
		s.initialized, s.host, s.activeID = true, host, activeID
		for _, tab := range saved {
			s.rows = append(s.rows, browserRestoreTab{saved: tab})
		}
	}
	if s.complete {
		s.mu.Unlock()
		return nil
	}
	s.driving = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.driving = false; s.mu.Unlock() }()
	for i := range s.rows {
		row := &s.rows[i]
		if row.closed {
			continue
		}
		if s.onlyIfEmpty {
			b.mu.Lock()
			occupied := false
			for _, handle := range b.tabOrder {
				if !row.key.Valid() || b.tabs[handle] == nil || b.tabs[handle].Key != row.key {
					occupied = true
				}
			}
			b.mu.Unlock()
			if occupied {
				if row.registered {
					_, _ = b.requestTabClosePurpose(context.Background(), host, row.key.Handle(), row.saved.ID, false, tabCloseSupersededHome)
				}
				return nil
			}
			if b.sessionSaveFenced() || b.browserWindowTearingDown() {
				return fmt.Errorf("Home restore retained during host closing")
			}
		}
		if row.saved.ID == "" {
			return fmt.Errorf("saved browser tab has no id")
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if row.creation != nil {
			o, _ := row.creation.Observe()
			if (row.registered && host.BrowserClosed(row.key)) || (o.Closed && o.Error == nil) {
				row.closed = true
				continue // an actually closed page is not resurrected by Start retry
			}
			if (o.Error != nil && !o.EffectStarted && !o.Created) || (o.Terminal && o.Error != nil && (!o.Created || o.Closed)) {
				// This invocation is the explicit retry; the previous effect is
				// proven absent/closed, not inferred from its wait deadline.
				row.creation, row.hide, row.navigate = nil, nil, nil
				row.registered = false
				row.receipted = false
				row.key = cef.BrowserKey{}
			}
		}
		if row.creation == nil {
			b.mu.Lock()
			if err := b.admitOrdinaryMutationLocked(ctx); err != nil {
				b.mu.Unlock()
				return err
			}
			rect := b.stageRect
			b.mu.Unlock()
			renderer, source, err := b.resolveRendererRect(ctx, host, rect)
			if err == nil {
				b.rememberRendererRect(renderer, source)
			}
			if err != nil {
				return err
			}
			row.creation = host.CreateBrowserTicket(ctx, "about:blank", renderer)
		}
		o, err := awaitRestoreCreation(ctx, row.creation)
		if err != nil {
			return fmt.Errorf("restore tab %q creation: %w", row.saved.ID, err)
		}
		if !o.Created || o.Closed || !o.Key.Valid() {
			return fmt.Errorf("restore tab %q has no confirmed live browser", row.saved.ID)
		}
		row.key = o.Key
		if !row.registered {
			b.presentationMu.Lock()
			b.mu.Lock()
			if s.onlyIfEmpty && len(b.tabOrder) > 0 {
				b.mu.Unlock()
				b.presentationMu.Unlock()
				host.CloseBrowser(context.Background(), o.Key, cef.CloseVisible)
				row.closed = true
				return nil
			}
			if existing := b.tabByIDLocked(row.saved.ID); existing != nil && existing.Key != row.key {
				b.mu.Unlock()
				b.presentationMu.Unlock()
				return fmt.Errorf("restored tab identity is already bound to another browser")
			}
			restored := &browserTabState{ID: row.saved.ID, Handle: o.Handle, Key: o.Key, URL: "about:blank", Title: "New tab", Pinned: row.saved.Pinned}
			b.tabs[o.Handle] = restored
			found := false
			for _, handle := range b.tabOrder {
				found = found || handle == o.Handle
			}
			if !found {
				b.tabOrder = append(b.tabOrder, o.Handle)
			}
			row.registered = true
			if !s.onlyIfEmpty {
				// The row is reachable from here, so its saved page waits for its
				// selection, and the startup snapshot learns the same latch before
				// the row is published.
				row.deferred = deferSavedTab(restored, row.saved, s.activeID)
				b.retainStartupTab(row.saved.ID, row.key, row.deferred)
			}
			b.mu.Unlock()
			b.presentationMu.Unlock()
		}
		// A hide is refused when this exact browser is no longer the row's, or is
		// the selected one: the page the operator is looking at stays shown.
		hideGuard := func() error {
			b.mu.Lock()
			defer b.mu.Unlock()
			tab := b.tabs[o.Handle]
			if tab == nil || tab.Key != row.key || b.activeHandle == o.Handle {
				return errRestoreSelectionSuperseded
			}
			return nil
		}
		if err := resumeRestoreDispatch(ctx, &row.hide, func() *cef.DispatchTicket {
			return host.ShowBrowser(ctx, row.key, false, hideGuard)
		}); err != nil {
			if !errors.Is(err, errRestoreSelectionSuperseded) || !b.restoredKeySelected(row.key) {
				return fmt.Errorf("restore tab %q hide: %w", row.saved.ID, err)
			}
		}
		if row.deferred {
			// Nothing navigates, accepts or receipts a page that was left for
			// its selection, on this attempt or a retry of it.
			continue
		}
		navigationErr := resumeRestoreDispatch(ctx, &row.navigate, func() *cef.DispatchTicket {
			return host.NavigateBrowser(ctx, row.key, row.saved.URL, b.initialTabNavigationGuard(row.key))
		})
		if navigationErr != nil && !errors.Is(navigationErr, errInitialTabIntentSuperseded) {
			return fmt.Errorf("restore tab %q navigation: %w", row.saved.ID, navigationErr)
		}
		if navigationErr == nil {
			b.acceptInitialTabNavigation(row.key, row.saved.URL)
		}
		if !s.onlyIfEmpty {
			b.acceptStartupNavigation(row.saved.ID, row.key)
		}
		if !row.receipted {
			b.log.Info("browser tab restore issued", "module", "browser", "receipt", true, "tab_id", row.saved.ID,
				"browser_key", row.key.String(), "navigation_url", shell.RedactNavigationURL(row.saved.URL), "completion", "not_confirmed")
			row.receipted = true
		}
	}
	b.mu.Lock()
	b.pinnedFirstLocked()
	b.mu.Unlock()
	if err := b.restoreSavedActivation(ctx, s); err != nil {
		return err
	}
	s.mu.Lock()
	s.complete = true
	s.mu.Unlock()
	return nil
}

func awaitRestoreCreation(ctx context.Context, ticket *cef.CreationTicket) (cef.CreationObservation, error) {
	for {
		o, changed := ticket.Observe()
		if o.Created || o.Closed || o.Terminal || (o.Error != nil && !o.EffectStarted) {
			return o, o.Error
		}
		select {
		case <-ctx.Done():
			return o, ctx.Err()
		case <-changed:
		}
	}
}

func resumeRestoreDispatch(ctx context.Context, ticket **cef.DispatchTicket, create func() *cef.DispatchTicket) error {
	if restoreDispatchRetryable(*ticket) {
		*ticket = nil
	}
	if *ticket == nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		*ticket = create()
	}
	_, err := (*ticket).Wait(ctx)
	return err
}

// restoredKeySelected reports whether key is still the selected tab's exact
// native identity, so a refused hide left a page the operator is looking at
// alone rather than swallowing a real dispatch failure.
func (b *browserWiring) restoredKeySelected(key cef.BrowserKey) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	tab := b.tabs[b.activeHandle]
	return tab != nil && tab.Key == key
}

func restoreDispatchRetryable(ticket *cef.DispatchTicket) bool {
	if ticket == nil {
		return false
	}
	o, _ := ticket.Observe()
	var presentation *cef.PresentationError
	var navigation *cef.NavigationNotStartedError
	return o.Settled && o.Error != nil && (!o.EffectStarted || errors.As(o.Error, &presentation) || errors.As(o.Error, &navigation))
}
