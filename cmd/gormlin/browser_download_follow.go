package main

import (
	"os"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	followDownloadEvery = time.Second
	// followDownloadStall: a file that has not grown for so long, and is not
	// paused, is reported as stopped.
	followDownloadStall = 60 * time.Second
	// interruptLostSight is Gormlin's own reason, after CEF's last (50); its
	// words are in browserDownloadsState.ts.
	interruptLostSight = 60
)

// followDownloadFile keeps a download's row true after its page closed itself
// (window.close()): the file goes on, but CEF reports a download only while
// the browser it came from lives. The size of the file on the disk is what is
// left to see. It ends with the download, or with the browser.
func (b *browserWiring) followDownloadFile(ev cef.Event) {
	id := ev.Download.ID
	path := browserDownloadNames.Path(id)
	b.log.Info("browser download followed on the disk", "module", string(seam.ModuleBrowser), "receipt", true,
		"download_id", id, "cause", "its_page_closed", "path_known", path != "")
	if path == "" {
		return // a Save As dialog's file: the row says what CEF said last
	}
	retired := b.browserRetirementSignal()
	b.mu.Lock()
	if b.chrome.followed == nil {
		b.chrome.followed = map[uint32]bool{}
	}
	b.chrome.followed[id] = true
	b.mu.Unlock()
	go func() {
		tick := time.NewTicker(followDownloadEvery)
		defer tick.Stop()
		grown := time.Now()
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
			file, err := os.Stat(path)
			partial, partialErr := os.Stat(path + ".crdownload")
			if partialErr == nil {
				file, err = partial, nil
			}
			switch {
			case err != nil:
				next.State = string(seam.BrowserDownloadCancelled) // Chromium removes the file of a cancelled download
			case file.Size() > d.ReceivedBytes:
				next.ReceivedBytes, grown = file.Size(), time.Now()
			case d.Paused:
				grown = time.Now()
			case time.Since(grown) > followDownloadStall:
				next.State, next.InterruptReason = string(seam.BrowserDownloadInterrupted), interruptLostSight
			}
			if err == nil && partialErr != nil && d.TotalBytes > 0 && file.Size() == d.TotalBytes {
				next.State = string(seam.BrowserDownloadComplete)
			}
			next.Cancellable = next.State == string(seam.BrowserDownloadInProgress)
			b.observeDownload(cef.Event{Handle: ev.Handle, Download: next})
		}
	}()
}

// followedDownloadPaused notes a pause or resume of such a download on its row,
// which CEF does not report either.
func (b *browserWiring) followedDownloadPaused(id uint32, paused bool) {
	b.mu.Lock()
	followed := b.chrome.followed[id]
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
