package main

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/bridge"
	"github.com/jeffpierce/gormlin/internal/tools"
)

const keyboardActionTimeout = 10 * time.Second

// shellSearchAction opens the shell's search (Ctrl+K, Command+K on macOS). The
// page left the key unhandled before it reached the host (shim_keyboard.c).
const shellSearchAction = "open_search"

// chromeKeyAction maps the Chrome-on-Windows Ctrl chords (Ctrl+Tab, Ctrl+1..9,
// Ctrl+R, Ctrl+F, Ctrl+D, Ctrl+H, Ctrl+J, Ctrl+Shift+O, Ctrl+Shift+N) and the
// shell's own chords a page passes on (Ctrl+F6, Ctrl+K). The caller has already
// required the platform's primary modifier alone.
func chromeKeyAction(key int64, shift bool) (string, string, bool) {
	switch {
	case key == 0x75: // Ctrl+F6 / Ctrl+Shift+F6 leave the page as F6 / Shift+F6 do
		if shift {
			return "Ctrl+F6", "focus_zone_previous", true
		}
		return "Ctrl+F6", "focus_zone_next", true
	case key == 0x4b && !shift:
		return "K", shellSearchAction, true
	case key == 0x09: // Tab
		if shift {
			return "Tab", "prev_tab", true
		}
		return "Tab", "next_tab", true
	case key >= 0x31 && key <= 0x39 && !shift:
		if key == 0x39 {
			return "9", "select_last_tab", true
		}
		return string(rune(key)), fmt.Sprintf("select_tab_%d", key-0x30), true
	case key == 0x52: // R
		if shift {
			return "R", "reload_hard", true
		}
		return "R", "reload", true
	case key == 0x46 && !shift:
		return "F", "open_find", true
	case key == 0x44 && !shift:
		return "D", "bookmark_page", true
	case key == 0x48 && !shift:
		return "H", "open_history", true
	case key == 0x4a && !shift:
		return "J", "open_downloads", true
	case key == 0x4f && shift:
		return "O", "open_bookmarks", true
	case key == 0x4e && shift:
		return "N", "new_secure_tab", true
	}
	return "", "", false
}

// bareKeyAction maps the shortcuts that carry no Ctrl: Alt+Left/Right, F5 and
// Esc. They are Windows and Linux Chrome chords; macOS uses Command chords.
func bareKeyAction(key, modifiers int64) (string, string, bool) {
	if runtime.GOOS == "darwin" {
		return "", "", false
	}
	mods := modifiers & (cefShiftDown | cefControlDown | cefAltDown | cefCommandDown | cefAltGrDown)
	switch {
	case mods == cefAltDown && key == 0x25:
		return "Alt+Left", "go_back", true
	case mods == cefAltDown && key == 0x27:
		return "Alt+Right", "go_forward", true
	case key == 0x74 && (mods == 0 || mods == cefControlDown || mods == cefShiftDown):
		if mods == 0 {
			return "F5", "reload", true
		}
		return "F5", "reload_hard", true
	case key == 0x1b && mods == 0:
		return "Escape", "stop_loading", true
	}
	return "", "", false
}

// uiOnlyShortcut actions only ask the frontend to show a panel or the shell's
// search; they touch no page and need no input ownership.
func uiOnlyShortcut(action string) bool {
	return action == "open_history" || action == "open_downloads" || action == "open_bookmarks" ||
		action == shellSearchAction
}

// focusShellForField moves the keyboard from the page to the shell's view, so
// the search field or find bar the receipt opens can take it. Without that
// handoff the field would open while typed keys still reached the page, so the
// receipt is refused instead.
func (b *browserWiring) focusShellForField(ctx context.Context, action, tabID string) error {
	if b.focusAddress == nil {
		b.log.Warn("browser keyboard shell field refused", "module", "browser", "action", action, "tab_id", tabID,
			"cause", "native_focus_unavailable", "effect", "field_not_opened")
		return fmt.Errorf("native shell focus callback is not configured")
	}
	if err := b.focusAddress(ctx); err != nil {
		b.log.Warn("browser keyboard shell field refused", "module", "browser", "action", action, "tab_id", tabID,
			"cause", "native_focus_failed", "effect", "field_not_opened", "error", err.Error())
		return err
	}
	b.log.Debug("browser keyboard shell field", "module", "browser", "action", action, "tab_id", tabID,
		"decision", "shell_focused", "effect", "frontend_opens_field")
	return nil
}

func (b *browserWiring) activeTabLoading() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.loading
}

// runChromeShortcut performs a Chrome shortcut that is not a focus, tab-create,
// close, move or zoom action. open_history, open_downloads and open_bookmarks do
// nothing here: the published keyboard receipt is what asks the frontend to
// show the history trail, downloads panel or bookmarks list. The shell's search
// and the find bar also need the keyboard back in the shell first.
func (b *browserWiring) runChromeShortcut(ctx context.Context, action, tabID string, binding browserTargetBinding) error {
	if action == shellSearchAction || action == "open_find" {
		return b.focusShellForField(ctx, action, tabID)
	}
	if uiOnlyShortcut(action) {
		return nil
	}
	if action == "stop_loading" {
		result := b.stopSelectedBrowserLoad(ctx, bridge.BrowserControlEvent{Action: bridge.BrowserActionStop})
		if result.Outcome == "issued" || result.Outcome == "accepted" {
			return nil
		}
		return fmt.Errorf("stop loading was %s: %s", result.Outcome, result.ErrorCode)
	}
	// The person's shortcut is not fenced by input ownership (gormlin:189 #4).
	guarded := withBrowserTarget(ctx, binding)
	switch {
	case action == "next_tab":
		return b.switchTabBy(guarded, tabID, 1)
	case action == "prev_tab":
		return b.switchTabBy(guarded, tabID, -1)
	case action == "select_last_tab":
		return b.switchTabAt(guarded, -1)
	case strings.HasPrefix(action, "select_tab_"):
		var n int
		if _, err := fmt.Sscanf(action, "select_tab_%d", &n); err != nil {
			return err
		}
		return b.switchTabAt(guarded, n-1)
	case action == "bookmark_page": // as in Chrome, Ctrl/Cmd+D never removes a bookmark
		return b.addBookmarkContext(guarded, "page_key")
	case action == "view_source":
		return b.viewTabSource(guarded, binding.handle)
	}
	navAction := map[string]string{
		"reload": bridge.BrowserActionReload, "reload_hard": bridge.BrowserActionReloadHard,
		"go_back": bridge.BrowserActionBack, "go_forward": bridge.BrowserActionForward,
	}[action]
	if navAction == "" {
		return fmt.Errorf("unknown browser shortcut action %q", action)
	}
	r := b.issueNavigation(tools.WithOrigin(guarded, b.toolbarOrigin), navAction, "")
	if r.Outcome != "issued" {
		return fmt.Errorf("%s was %s: %s", navAction, r.Outcome, r.ErrorCode)
	}
	return nil
}

// switchTabBy activates the tab delta places from tabID, wrapping at the ends.
func (b *browserWiring) switchTabBy(ctx context.Context, tabID string, delta int) error {
	b.mu.Lock()
	ids := b.tabIDsInOrderLocked()
	b.mu.Unlock()
	at := -1
	for i, id := range ids {
		if id == tabID {
			at = i
		}
	}
	if at < 0 {
		return fmt.Errorf("browser tab not found")
	}
	if len(ids) < 2 {
		return nil
	}
	return b.switchTab(ctx, ids[((at+delta)%len(ids)+len(ids))%len(ids)])
}

// switchTabAt activates the tab at index; a negative index means the last tab.
// An index past the last tab is refused, as Chrome ignores Ctrl+N beyond the
// open tabs.
func (b *browserWiring) switchTabAt(ctx context.Context, index int) error {
	b.mu.Lock()
	ids := b.tabIDsInOrderLocked()
	b.mu.Unlock()
	if len(ids) == 0 {
		return fmt.Errorf("no browser tabs")
	}
	if index < 0 {
		index = len(ids) - 1
	}
	if index >= len(ids) {
		return fmt.Errorf("there is no tab %d: %d tabs are open", index+1, len(ids))
	}
	return b.switchTab(ctx, ids[index])
}

func (b *browserWiring) tabIDsInOrderLocked() []string {
	ids := make([]string, 0, len(b.tabOrder))
	for _, handle := range b.tabOrder {
		if tab := b.tabs[handle]; tab != nil {
			ids = append(ids, tab.ID)
		}
	}
	return ids
}
