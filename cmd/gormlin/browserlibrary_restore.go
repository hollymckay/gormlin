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
	deferred          bool
	hide, navigate    *cef.DispatchTicket
}
type browserTabRestoreState struct {
	mu                             sync.Mutex
	driving, initialized, complete bool
	onlyIfEmpty                    bool
	preserveCurrentAfterStay       bool
	activationMu                   sync.Mutex
	promptScope                    uint64
	agentClaim                     bool           // immutable after publication: a prepared agent switch created this state
	hideKey                        cef.BrowserKey // unresolved hide owed to this selection, under b.mu
	hideID                         string         // tab id of hideKey, under b.mu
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
			b.tabs[o.Handle] = &browserTabState{ID: row.saved.ID, Handle: o.Handle, Key: o.Key, URL: "about:blank", Title: "New tab", Pinned: row.saved.Pinned}
			row.deferred = false
			if !s.onlyIfEmpty {
				row.deferred = deferSavedTab(b.tabs[o.Handle], row.saved, s.activeID)
				b.retainStartupTab(row.saved.ID, row.key, row.deferred)
			}
			found := false
			for _, handle := range b.tabOrder {
				found = found || handle == o.Handle
			}
			if !found {
				b.tabOrder = append(b.tabOrder, o.Handle)
			}
			row.registered = true
			b.mu.Unlock()
			b.presentationMu.Unlock()
		}
		// Every startup row is hidden through the same guard: the hide lands only
		// on the exact browser this row registered, and only while no selection has
		// taken that tab. A person or agent presenting the eager saved-active row
		// between registration and a delayed or retried hide is the one benign
		// supersession; hiding it then would leave a tab the operator is watching
		// attached but invisible. Home and other restorers keep an unguarded hide.
		startupRow := row.deferred || s == &b.tabRestore
		hideErr := resumeRestoreDispatch(ctx, &row.hide, func() *cef.DispatchTicket {
			if !startupRow {
				return host.ShowBrowser(ctx, row.key, false)
			}
			return host.ShowBrowser(ctx, row.key, false, b.restoreStartupHideGuard(row.key))
		})
		switch {
		case hideErr == nil:
		case startupRow && errors.Is(hideErr, errRestoreSelectionSuperseded):
		default:
			return fmt.Errorf("restore tab %q hide: %w", row.saved.ID, hideErr)
		}
		if row.deferred {
			// A deferred row is hidden on about:blank alone: it never navigates,
			// never accepts its saved intent and never writes a receipt.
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
		if s != &b.tabRestore || !errors.Is(err, errRestoreSelectionSuperseded) {
			return err
		}
		// A newer ordinary selection claimed the startup tab while this cursor
		// was driving its presentation. That owner keeps the tab, its saved page
		// and any hide it owes; the cursor must not clear or resume it, and it
		// must still finish so the saved layout keeps being written. Geometry
		// supersession, cancellation and native failures stay failures.
		b.log.Info("browser startup restore yielded activation", "module", "browser", "receipt", true,
			"tab_id", s.activeID, "cause", "selection_superseded", "reason", err.Error(),
			"effect", "a newer selection keeps the tab; startup restore finishes")
	}
	s.mu.Lock()
	s.complete = true
	s.mu.Unlock()
	return nil
}

// restoreStartupHideGuard lets a startup row hide only the exact browser it
// registered while that browser is not the selected tab. errRestoreSelection-
// Superseded is the one benign answer: a person or agent took the tab, so the
// restore leaves it, and the page on screen, alone.
func (b *browserWiring) restoreStartupHideGuard(key cef.BrowserKey) func() error {
	return func() error {
		b.mu.Lock()
		defer b.mu.Unlock()
		tab := b.tabs[key.Handle()]
		if tab == nil || tab.Key != key {
			return fmt.Errorf("restore startup browser %s is no longer registered", key.String())
		}
		if b.activeHandle == key.Handle() {
			return errRestoreSelectionSuperseded
		}
		return nil
	}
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

func restoreDispatchRetryable(ticket *cef.DispatchTicket) bool {
	if ticket == nil {
		return false
	}
	o, _ := ticket.Observe()
	var presentation *cef.PresentationError
	var navigation *cef.NavigationNotStartedError
	return o.Settled && o.Error != nil && (!o.EffectStarted || errors.As(o.Error, &presentation) || errors.As(o.Error, &navigation))
}
