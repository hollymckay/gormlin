package main

import (
	"context"
	"errors"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// focusShownTab gives the keyboard to the tab that shows now: to its find bar
// when it has a search, which then shows again, else to its page. A failure is
// logged where it happens.
func (b *browserWiring) focusShownTab(ctx context.Context, host *cef.Host, handle cef.Handle, tabID, reason string, visible bool) {
	b.mu.Lock()
	tab := b.tabs[handle]
	searching := tab != nil && tab.find != nil
	b.mu.Unlock()
	if searching {
		_ = b.focusShellForField(ctx, "open_find", tabID)
		return
	}
	_ = b.focusNativeTab(ctx, host, handle, tabID, reason, visible)
}

// focusNativeTab transfers keyboard ownership only to a visible child while
// the operator owns input. The current ownership revision is checked again on
// the native thread immediately before the focus effect.
func (b *browserWiring) focusNativeTab(ctx context.Context, host *cef.Host, handle cef.Handle, tabID, reason string, visible bool) error {
	owner := b.ownerSnapshot()
	b.mu.Lock()
	targetID, generation := b.targetID, b.generation
	tab := b.tabs[handle]
	key := cef.BrowserKey{}
	if tab != nil && tab.ID == tabID {
		key = tab.Key
	}
	b.mu.Unlock()
	args := []any{"module", string(seam.ModuleBrowser), "receipt", true,
		"focus_attempt", false, "reason", reason, "handle", handle, "tab_id", tabID,
		"target_id", targetID, "generation", generation, "owner_state", owner.State,
		"owner_revision", owner.Revision, "visible", visible, "confirmed", false}
	if !visible || owner.State != "human" || b.ownership == nil {
		skip := "input_not_human"
		if !visible {
			skip = "stage_not_visible"
		} else if b.ownership == nil {
			skip = "ownership_unavailable"
		}
		args = append(args, "outcome", "skipped", "skip_reason", skip)
		b.log.Info("browser native focus skipped", args...)
		return nil
	}
	args[5] = true
	guarded := cef.WithAdditionalInputGuard(ctx, b.ownership.HumanGuard(owner.Revision))
	scope, promptScoped := ctx.Value(browserSelectionScopeKey{}).(browserSelectionScope)
	if promptScoped && scope.guard != nil {
		guarded = cef.WithAdditionalInputGuard(guarded, scope.guard)
	}
	guarded = cef.WithAdditionalInputGuard(guarded, func() error {
		b.mu.Lock()
		defer b.mu.Unlock()
		if !promptScoped || scope.guard == nil {
			if err := b.admitOrdinaryMutationLocked(ctx); err != nil {
				return err
			}
		}
		tab := b.tabs[handle]
		if !key.Valid() || tab == nil || tab.Key != key || tab.ID != tabID || b.activeHandle != handle ||
			b.targetID != targetID || b.generation != generation || !b.attached || !b.stageVisible {
			return errors.New("browser focus selection changed")
		}
		b.pageKeyboardAt = time.Now()
		return nil
	})
	focusCtx, cancel := context.WithTimeout(guarded, 10*time.Second)
	defer cancel()
	_, err := host.FocusBrowser(focusCtx, key).Wait(focusCtx)
	if err != nil {
		args = append(args, "outcome", "rejected", "error", err.Error())
		b.log.Warn("browser native focus attempt", append(args, "effect", "address_bar_focus_not_moved_to_the_page_view")...)
		return err
	}
	args = append(args, "outcome", "requested")
	b.log.Info("browser native focus attempt", args...)
	return nil
}
