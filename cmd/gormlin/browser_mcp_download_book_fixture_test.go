//go:build linux

package main

// browser_mcp_download_book_fixture_test.go covers download store fixtures.

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

// offeredDownloads keeps each fake page's sink, which the C callbacks would call.
var offeredDownloads sync.Map

// failDownloadSetup makes a tab's store setup fail with an error that names the folder.
var failDownloadSetup atomic.Bool

// failDownloadRegister makes the call without a folder fail too.
var failDownloadRegister atomic.Bool

func (c *fakeHeadlessCreation) AllowDownloads(_ context.Context, sink cef.AgentDownloadSink, dir string) error {
	if dir == "" && failDownloadRegister.Load() {
		return fmt.Errorf("the page is gone")
	}
	if dir != "" && failDownloadSetup.Load() {
		return fmt.Errorf("no download folder %s", dir)
	}
	offeredDownloads.Store(c, sink)
	return nil
}

func offeredSink(t *testing.T, native *fakeHeadlessNative, page int) cef.AgentDownloadSink {
	t.Helper()
	sink, ok := offeredDownloads.Load(native.creation(page))
	if !ok {
		t.Fatal("the page was offered no download sink")
	}
	return sink.(cef.AgentDownloadSink)
}

// stubDownloadStore gives each claimed store room on any disk and hands it to the test.
func stubDownloadStore(t *testing.T, edit func(*browserMCPDownloads)) {
	t.Helper()
	prior := openBrowserMCPStore
	t.Cleanup(func() { openBrowserMCPStore = prior })
	openBrowserMCPStore = func(root string, log *slog.Logger) (browserMCPStore, error) {
		s, err := openBrowserMCPDownloads(root, log)
		if err != nil {
			return nil, err
		}
		s.free = func() (uint64, error) { return 1 << 40, nil }
		edit(s)
		return s, nil
	}
}

// downloadCall is one tools/call on tab and the text of its reply.
func downloadCall(t *testing.T, c *profileConn, tab, arguments string) string {
	t.Helper()
	if tab != "" {
		arguments = `{"tab_id":"` + tab + `",` + arguments[1:]
	}
	line := c.exchange(t, profileCall(7, arguments))
	c.wire.WriteString(line + "\n")
	return profileReplies(t, line)[7].text
}

func downloadTab(t *testing.T, c *profileConn) string {
	t.Helper()
	return tabFromReply(t, downloadCall(t, c, "", `{"action":"new_tab"}`))
}

const readPage = `{"action":"read_page"}`
