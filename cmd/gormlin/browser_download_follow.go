package main

import (
	"os"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	followDownloadEvery = time.Second
	// followDownloadGone: looks in a row that find the file closed, or not
	// there, before the download counts as over. Chromium closes and opens it
	// again while it moves it into place.
	followDownloadGone = 3
	// interruptUnfinished is Gormlin's own reason, after CEF's last (50); its
	// words are in browserDownloadsState.ts.
	interruptUnfinished = 60
)

// followDownloadFile keeps a download's row true after its page closed itself
// (window.close()). The download goes on, but CEF reports it only while the
// browser it came from lives (libcef download_manager_delegate_impl.cc,
// OnBrowserDestroyed). Chromium writes it in this process, into the path
// Gormlin gave it, and holds the file open until the download is over: that
// says when it ends, and the size against the announced size says how.
func (b *browserWiring) followDownloadFile(ev cef.Event) {
	id := ev.Download.ID
	path := browserDownloadNames.Path(id)
	b.log.Info("browser download followed on the disk", "module", string(seam.ModuleBrowser), "receipt", true,
		"download_id", id, "cause", "its_page_closed", "path_known", path != "", "open", path != "" && cef.FileOpenHere(path))
	if path == "" {
		return // a Save As dialog's file: the row says what CEF said last
	}
	retired := b.browserRetirementSignal()
	b.mu.Lock()
	if b.chrome.followed == nil {
		b.chrome.followed = map[uint32]bool{}
	}
	b.chrome.followed[id] = false
	b.mu.Unlock()
	go func() {
		tick := time.NewTicker(followDownloadEvery)
		defer tick.Stop()
		over := 0
		for {
			select {
			case <-retired:
				return
			case <-tick.C:
			}
			d, listed := b.downloadByID(id)
			if !listed || !downloadUnfinished(d.State) {
				return
			}
			next := cef.DownloadInfo{ID: id, Name: d.Name, Path: path, ReceivedBytes: d.ReceivedBytes, TotalBytes: d.TotalBytes,
				State: string(seam.BrowserDownloadInProgress), Cancellable: true, Paused: d.Paused}
			if file, err := os.Stat(path); err == nil && file.Size() > next.ReceivedBytes {
				next.ReceivedBytes = file.Size()
			}
			if cef.FileOpenHere(path) {
				over = 0
			} else {
				over++
			}
			if over >= followDownloadGone {
				next.Cancellable, next.Paused = false, false
				next.State, next.InterruptReason = b.followedDownloadEnd(id, path, d.TotalBytes)
			}
			b.observeDownload(cef.Event{Handle: ev.Handle, Download: next})
		}
	}()
}

// followedDownloadEnd reads how a download ended whose file is closed. A size
// the server did not announce cannot be checked: the file then counts as whole.
func (b *browserWiring) followedDownloadEnd(id uint32, path string, total int64) (string, int) {
	b.mu.Lock()
	cancelled := b.chrome.followed[id]
	b.mu.Unlock()
	file, err := os.Stat(path)
	switch {
	case cancelled:
		return string(seam.BrowserDownloadCancelled), 0
	case err == nil && (total <= 0 || file.Size() == total):
		return string(seam.BrowserDownloadComplete), 0
	}
	return string(seam.BrowserDownloadInterrupted), interruptUnfinished
}

func (b *browserWiring) followedDownloadCancelled(id uint32) {
	b.mu.Lock()
	if _, followed := b.chrome.followed[id]; followed {
		b.chrome.followed[id] = true
	}
	b.mu.Unlock()
}

// followedDownloadPaused notes a pause or resume of such a download on its row,
// which CEF does not report either.
func (b *browserWiring) followedDownloadPaused(id uint32, paused bool) {
	b.mu.Lock()
	_, followed := b.chrome.followed[id]
	for i := range b.chrome.downloads {
		if followed && b.chrome.downloads[i].ID == id {
			b.chrome.downloads[i].Paused = paused
		}
	}
	b.mu.Unlock()
	if followed {
		b.postState()
	}
}
