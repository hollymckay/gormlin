package main

import (
	"context"
	"errors"
	"fmt"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/shell"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

// A canceled waiter never creates a second initial navigation. Only a settled
// operation whose effect never ran, or whose native refusal proves navigation
// was not accepted, can be replaced on the next startup attempt.
func (b *browserWiring) navigateStartupBrowser(ctx context.Context, homepage string) error {
	state := &b.startupState
	if state.host.BrowserClosed(state.key) {
		// A quit/Stay may acknowledge this tab closed while another survives.
		// The original target is gone; never recreate it from the saved snapshot.
		// Any existing ticket stays retained here and in the native host census.
		b.log.Info("browser initial navigation skipped", "module", "browser", "receipt", true,
			"browser_key", state.key.String(), "cause", "initial_tab_already_retired")
		return nil
	}
	if state.initialDeferred {
		// The initial saved tab was registered deferred: it holds the saved URL as
		// intent only and waits for an explicit activation. Dispatching a startup
		// navigation here would accept a load the user never asked for, so skip it
		// and record the cause instead of a navigation receipt.
		b.log.Info("browser initial navigation skipped", "module", "browser", "receipt", true,
			"browser_key", state.key.String(), "cause", "initial_tab_deferred")
		return nil
	}
	saved := state.saved
	navigationURL := homepage
	if len(saved.Tabs) > 0 {
		navigationURL = saved.Tabs[0].URL
	}
	if navigationURL == "" {
		return nil
	}
	if state.navigation == nil {
		state.navigation = state.host.NavigateBrowser(ctx, state.key, navigationURL, b.initialTabNavigationGuard(state.key))
	}
	observed, err := state.navigation.Wait(ctx)
	if err != nil {
		if errors.Is(err, errInitialTabIntentSuperseded) {
			b.log.Info("browser initial navigation superseded", "module", "browser", "receipt", true, "browser_key", state.key.String())
			return nil
		}
		var notStarted *cef.NavigationNotStartedError
		if observed.Settled && (!observed.EffectStarted || errors.As(observed.Error, &notStarted)) {
			state.navigation = nil
		}
		return fmt.Errorf("browser wiring: homepage navigation: %w", err)
	}
	b.mu.Lock()
	initial := b.tabs[state.handle]
	id := ""
	if initial != nil && initial.Key == state.key {
		id = initial.ID
	}
	b.mu.Unlock()
	if id != "" {
		b.acceptInitialTabNavigation(state.key, navigationURL)
		b.acceptStartupNavigation(id, state.key)
	}
	attrs := []any{"module", string(seam.ModuleBrowser), "receipt", true,
		"configured_homepage", shell.RedactNavigationURL(homepage),
		"navigation_url", shell.RedactNavigationURL(navigationURL), "restored", len(saved.Tabs) > 0}
	if len(saved.Tabs) > 0 {
		attrs = append(attrs, restoreBasisAttrs(saved.Tabs[0])...)
	}
	b.log.Info("browser initial navigation issued", attrs...)
	return nil
}

func (b *browserWiring) finishStartupBrowser(ctx, lifetime context.Context) error {
	if err := b.ensureStartupPresentation(ctx); err != nil {
		return err
	}
	b.finishStartupRestart()
	b.libraryStore.BeginTabPersistence() // saved tabs are restored; the layout may now follow the live list
	b.startSessionPersistence(lifetime)
	b.mu.Lock()
	stageVisible := b.stageVisible
	b.mu.Unlock()
	// Restore shell focus only after every saved CEF tab has been created and
	// hidden; restoring tabs can take focus from the shell view.
	if !stageVisible {
		if err := b.sh.FocusInitialCEFShell(ctx); err != nil {
			b.log.Warn("browser initial shell focus unavailable", "effect", "page_view_may_hold_focus", "module", string(seam.ModuleBrowser),
				"receipt", true, "reason", err.Error())
		}
	} else {
		b.log.Info("browser initial shell focus skipped", "module", string(seam.ModuleBrowser),
			"receipt", true, "reason", "browser_surface_already_visible")
	}
	b.log.Info("browser wiring ready", "module", string(seam.ModuleBrowser), "receipt", true,
		"stage", "browser-wiring", "engine_missing", false, "tool", browsertools.FamilyName)
	b.postState()
	b.saveLibrary()
	return nil
}
