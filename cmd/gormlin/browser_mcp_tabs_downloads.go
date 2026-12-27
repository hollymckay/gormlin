package main

// browser_mcp_tabs_downloads.go covers tab download registration.

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/browser/cef"
)

// browserMCPDownloadPage is a created page whose download callbacks call a sink.
type browserMCPDownloadPage interface {
	AllowDownloads(ctx context.Context, sink cef.AgentDownloadSink, dir string) error
}

// offerDownloads gives a new tab its sink; an error means the page took none, so the tab must not open.
func (s *browserMCPSession) offerDownloads(ctx context.Context, tab string, claim *browserMCPProfileClaim, creation headlessCreation) error {
	page, ok := creation.(browserMCPDownloadPage)
	if !ok || s.workers.downloads == nil {
		return nil
	}
	sink, dir := s.workers.downloads.sink(tab, claim)
	if err := page.AllowDownloads(ctx, sink, dir); err != nil {
		// The error can name the store's folder, so only a fixed cause is logged.
		s.log.Warn("headless tab keeps no downloads", "module", "browser", "receipt", true, "cause", "download_setup_failed")
		// With no folder this only registers, so its error names no folder.
		return page.AllowDownloads(ctx, s.workers.downloads.unset(tab), "")
	}
	return nil
}

func (s *browserMCPSession) downloadNotices(tab string) []string {
	if s.workers.downloads == nil {
		return nil
	}
	s.mu.Lock()
	open := map[string]bool{}
	for id, t := range s.tabs {
		open[id] = !t.closing
	}
	s.mu.Unlock()
	return s.workers.downloads.notices(tab, open)
}
