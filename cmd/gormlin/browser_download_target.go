package main

import (
	"errors"
	"path/filepath"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/browser/downloadfolder"
	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// browserDownloadNames keeps two downloads in flight from being given the
// same file name. One browser runs per process, so one table does too.
var browserDownloadNames downloadfolder.Names

// installDownloadTarget makes every browser download save straight into the
// Admin download folder (or the system Downloads folder when none is set),
// read fresh at each download, with no Save As dialog (Save image as... gets
// one from the browser, with this file name filled in; Chromium picks the folder it starts in). A folder that cannot
// take the file refuses the download with the reason on its row.
func (b *browserWiring) installDownloadTarget(settings *config.Authority) {
	cef.SetDownloadTarget(func(handle cef.Handle, id uint32, suggested string) (string, error) {
		if b.tabPrivate(handle) {
			return "", cef.ErrPrivateDownloadRefused // typed native policy notice, never a saved row
		}
		configured := settings.Current().Config.BrowserDownloadDirectory
		source := "admin"
		if configured == "" {
			source = "system_downloads"
		}
		dir, err := downloadfolder.Folder(configured)
		path := browserDownloadNames.Path(id) // asked for again after its page closed itself: the same file
		if err == nil && path == "" {
			path, err = browserDownloadNames.Pick(dir, suggested, id)
		}
		if err != nil {
			code := "download_target_failed"
			var failure *downloadfolder.Failure
			if errors.As(err, &failure) {
				code = failure.Code
			}
			b.log.Warn("browser download refused", "module", string(seam.ModuleBrowser), "receipt", true,
				"download_id", id, "tab_handle", handle, "folder_source", source, "folder", dir, "code", code,
				"cause", err.Error(), "effect", "the download is cancelled before saving; its row says why")
			return "", err
		}
		b.log.Info("browser download target", "module", string(seam.ModuleBrowser), "receipt", true,
			"download_id", id, "tab_handle", handle, "folder_source", source, "folder", dir, "file", filepath.Base(path))
		return path, nil
	})
}
