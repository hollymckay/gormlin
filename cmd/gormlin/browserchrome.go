package main

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/jeffpierce/gormlin/internal/bridge"
	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	// Only finished history is bounded. Every unfinished download retains its
	// identity and operator control path until its terminal observation.
	maxFinishedBrowserDownloads = 100
	// downloadProgressPostEvery spaces state posts for unchanged-state progress.
	downloadProgressPostEvery = 250 * time.Millisecond
)

// browserChromeState is the browser chrome's in-process state: this run's
// downloads and the active tab's find result. It ends with the process.
type browserChromeState struct {
	downloads    []bridge.BrowserDownload // oldest first
	lastProgress time.Time
	find         *bridge.BrowserFind
	// zoomSeenHandle is the active tab whose zoom was last read for the chrome.
	zoomSeenHandle cef.Handle
}

func (c *browserChromeState) downloadsCopy() []bridge.BrowserDownload {
	out := make([]bridge.BrowserDownload, len(c.downloads))
	for i, d := range c.downloads {
		out[len(c.downloads)-1-i] = d // newest first
	}
	return out
}

func (c *browserChromeState) findCopy() *bridge.BrowserFind {
	if c.find == nil {
		return nil
	}
	f := *c.find
	return &f
}

func (b *browserWiring) populateChromeLocked(result *bridge.BrowserControlResult) {
	result.Downloads = b.chrome.downloadsCopy()
	result.Find = b.chrome.findCopy()
	result.PagePermissionRules = b.pageRules()
	page := b.publishPageTextLocked()
	result.PagePermissions, result.Popups, result.JSDialogs, result.SecureTextSeq = page.prompts, page.popups, page.dialogs, page.seq
}

func downloadDisplayName(d cef.DownloadInfo) string {
	if d.Path != "" {
		return filepath.Base(d.Path)
	}
	return d.Name
}

func downloadUnfinished(state seam.BrowserDownloadState) bool {
	// failed is finished: nothing was saved and nothing more will happen.
	return state == "in_progress" || state == "awaiting_save_as"
}

// observeDownload folds one CEF download event into the this-run list.
func (b *browserWiring) observeDownload(ev cef.Event) {
	d := ev.Download
	b.mu.Lock()
	knownDownload := false
	for _, item := range b.chrome.downloads {
		if item.ID == d.ID {
			knownDownload = true
			break
		}
	}
	// Handle 0 is a link's own window (Shift+click) with no ordinary tab open. Private and Secure downloads never get here:
	// shim_download.c refuses them by the profile they run in.
	if ev.Handle != 0 && b.tabs[ev.Handle] == nil && !knownDownload {
		b.mu.Unlock()
		b.log.Debug("browser download from a non-tab handle ignored", "module", string(seam.ModuleBrowser),
			"handle", ev.Handle, "download_id", d.ID, "state", d.State)
		return
	}
	entry := bridge.BrowserDownload{ID: d.ID, Name: downloadDisplayName(d), Path: d.Path, State: seam.BrowserDownloadState(d.State),
		ReceivedBytes: d.ReceivedBytes, TotalBytes: d.TotalBytes, Cancellable: d.Cancellable, Paused: d.Paused, InterruptReason: d.InterruptReason,
		Failure: d.Failure}
	if tab := b.tabs[ev.Handle]; tab != nil && tab.Private {
		entry.Name, entry.Path = "Private download", ""
	}
	var previousState seam.BrowserDownloadState
	previousPaused, known := false, false
	for i := range b.chrome.downloads {
		if b.chrome.downloads[i].ID == d.ID {
			previousState, previousPaused, known = b.chrome.downloads[i].State, b.chrome.downloads[i].Paused, true
			if entry.Name == "" {
				entry.Name = b.chrome.downloads[i].Name
			}
			if previousState == seam.BrowserDownloadFailed {
				// The refusal is the outcome; the cancel that follows it is not news.
				entry = b.chrome.downloads[i]
			}
			b.chrome.downloads[i] = entry
			break
		}
	}
	if !known {
		b.chrome.downloads = append(b.chrome.downloads, entry)
	}
	b.trimFinishedDownloadsLocked()
	if !downloadUnfinished(entry.State) {
		browserDownloadNames.Release(d.ID) // the file name is the download's own now, or free again
	}
	changed := !known || string(previousState) != string(entry.State) || previousPaused != entry.Paused
	quiet := !changed && time.Since(b.chrome.lastProgress) < downloadProgressPostEvery
	if !quiet {
		b.chrome.lastProgress = time.Now()
	}
	b.mu.Unlock()
	if changed {
		b.log.Info("browser download state", "module", string(seam.ModuleBrowser), "download_id", d.ID, "tab_handle", ev.Handle,
			"from", previousState, "to", entry.State, "paused", entry.Paused, "received_bytes", d.ReceivedBytes, "total_bytes", d.TotalBytes,
			"cancellable", d.Cancellable, "interrupt_reason", d.InterruptReason, "path", d.Path, "failure", d.Failure)
	}
	if !quiet {
		b.postState()
	}
}

func (b *browserWiring) trimFinishedDownloadsLocked() {
	finished := 0
	for _, d := range b.chrome.downloads {
		if !downloadUnfinished(d.State) {
			finished++
		}
	}
	remove := finished - maxFinishedBrowserDownloads
	if remove <= 0 {
		return
	}
	kept := b.chrome.downloads[:0]
	for _, d := range b.chrome.downloads {
		if remove > 0 && !downloadUnfinished(d.State) {
			remove--
			continue
		}
		kept = append(kept, d)
	}
	clear(b.chrome.downloads[len(kept):])
	b.chrome.downloads = kept
}

func (b *browserWiring) downloadByID(id uint32) (bridge.BrowserDownload, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, d := range b.chrome.downloads {
		if d.ID == id {
			return d, true
		}
	}
	return bridge.BrowserDownload{}, false
}

// controlChrome runs the downloads, find and close-others actions. The first
// result is the error_code the reply carries on failure.
func (b *browserWiring) controlChrome(ctx context.Context, cmd bridge.BrowserControlEvent) (string, error) {
	switch cmd.Action {
	case bridge.BrowserActionCloseOtherTabs:
		return "tab_close_others_failed", b.closeOtherTabs(ctx, cmd.TabID)
	case bridge.BrowserActionFind:
		forward, next := cmd.Forward == nil || *cmd.Forward, cmd.FindNext != nil && *cmd.FindNext
		return "find_failed", b.findInPage(ctx, cmd.Query, forward, next)
	case bridge.BrowserActionStopFind:
		return "find_failed", b.stopFind(ctx)
	case bridge.BrowserActionDownloadClear:
		b.clearFinishedDownloads()
		return "", nil
	case bridge.BrowserActionPageZoomIn, bridge.BrowserActionPageZoomOut, bridge.BrowserActionPageZoomReset:
		b.mu.Lock()
		handle := b.activeHandle
		b.mu.Unlock()
		return "page_zoom_failed", b.applyPageZoom(ctx, handle, string(cmd.Action), string(seam.NewOpaqueID()), "browser_chrome")
	}
	id := *cmd.DownloadID
	d, ok := b.downloadByID(id)
	if !ok {
		return "download_unknown", fmt.Errorf("download %d is not in this run's list", id)
	}
	switch cmd.Action {
	case bridge.BrowserActionDownloadCancel:
		if err := b.adapter.host.CancelDownload(id); err != nil {
			b.log.Warn("browser download cancel refused", "effect", "download_keeps_running", "module", string(seam.ModuleBrowser), "download_id", id, "state", d.State, "error", err)
			return "download_cancel_failed", err
		}
		b.log.Info("browser download cancel requested", "module", string(seam.ModuleBrowser), "download_id", id)
		return "", nil
	case bridge.BrowserActionDownloadPause, bridge.BrowserActionDownloadResume:
		pause := cmd.Action == bridge.BrowserActionDownloadPause
		if d.State != "in_progress" || d.Paused == pause {
			return "download_not_pausable", fmt.Errorf("download %d is %s (paused=%t) and cannot be %s", id, d.State, d.Paused, map[bool]string{true: "paused", false: "resumed"}[pause])
		}
		host := b.adapter.host
		var err error
		if pause {
			err = host.PauseDownload(id)
		} else {
			err = host.ResumeDownload(id)
		}
		if err != nil {
			b.log.Warn("browser download pause/resume refused", "effect", "download_state_unchanged", "module", string(seam.ModuleBrowser), "download_id", id, "pause", pause, "error", err)
			return "download_pause_failed", err
		}
		b.log.Info("browser download pause/resume requested", "module", string(seam.ModuleBrowser), "download_id", id, "pause", pause)
		return "", nil
	case bridge.BrowserActionDownloadOpen, bridge.BrowserActionDownloadShow:
		if d.State != "complete" || d.Path == "" {
			return "download_not_ready", fmt.Errorf("download %d is %s and has no saved file to use", id, d.State)
		}
		reveal := cmd.Action == bridge.BrowserActionDownloadShow
		if err := openDownloadedFile(d.Path, reveal); err != nil {
			b.log.Warn("browser download file action failed", "effect", "downloaded_file_not_opened", "module", string(seam.ModuleBrowser), "download_id", id, "reveal", reveal, "error", err)
			return "download_file_action_failed", err
		}
		b.log.Info("browser download file action issued", "module", string(seam.ModuleBrowser), "download_id", id, "reveal", reveal)
		return "", nil
	}
	return "unknown_action", fmt.Errorf("unknown chrome action %q", cmd.Action)
}

func (b *browserWiring) clearFinishedDownloads() {
	b.mu.Lock()
	kept := b.chrome.downloads[:0]
	for _, d := range b.chrome.downloads {
		if downloadUnfinished(d.State) {
			kept = append(kept, d)
		}
	}
	cleared := len(b.chrome.downloads) - len(kept)
	clear(b.chrome.downloads[len(kept):])
	b.chrome.downloads = kept
	b.mu.Unlock()
	b.log.Info("browser downloads list cleared", "module", string(seam.ModuleBrowser), "cleared", cleared, "kept", len(kept))
	b.postState()
}

// closeOtherTabs activates keepID, then asks every other tab that is not pinned
// to close, without waiting for any: a page may ask the person first (Leave this
// page?), and its tab is shown for that (browsertab_close_prompt.go). Pinned
// tabs stay. The open tab count bounds the loop.
func (b *browserWiring) closeOtherTabs(ctx context.Context, keepID string) error {
	if err := b.switchTab(ctx, keepID); err != nil {
		return err
	}
	b.mu.Lock()
	var victims []string
	for _, handle := range b.tabOrder {
		if tab := b.tabs[handle]; tab != nil && tab.ID != keepID && !tab.Pinned {
			victims = append(victims, tab.ID)
		}
	}
	b.mu.Unlock()
	requested := 0
	for _, id := range victims {
		if _, err := b.closeTab(ctx, id); err != nil {
			b.log.Warn("browser close-others stopped", "effect", "remaining_tabs_left_open", "module", string(seam.ModuleBrowser), "keep_tab_id", keepID,
				"requested", requested, "of", len(victims), "failed_tab_id", id, "error", err)
			return err
		}
		requested++
	}
	b.log.Info("browser close-others requested", "module", string(seam.ModuleBrowser), "receipt", true, "keep_tab_id", keepID,
		"requested", requested, "next", "each_tab_closes_when_its_page_agrees")
	return nil
}

// pinnedFirstLocked keeps pinned tabs ahead of the rest, preserving order
// within each group. tabOrder is the saved order, so pin position persists.
func (b *browserWiring) pinnedFirstLocked() {
	ordered := make([]cef.Handle, 0, len(b.tabOrder))
	for _, handle := range b.tabOrder {
		if tab := b.tabs[handle]; tab != nil && tab.Pinned {
			ordered = append(ordered, handle)
		}
	}
	for _, handle := range b.tabOrder {
		if tab := b.tabs[handle]; tab == nil || !tab.Pinned {
			ordered = append(ordered, handle)
		}
	}
	b.tabOrder = ordered
}
