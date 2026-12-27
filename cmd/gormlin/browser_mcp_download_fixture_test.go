//go:build linux

package main

// browser_mcp_download_fixture_test.go covers download storage fixtures.

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const downloadKillEnv = "GORMLIN_TEST_DOWNLOAD_KILL"

var downloadTestLog = slog.New(slog.NewTextHandler(io.Discard, nil))

func openTestDownloads(t *testing.T, root string) *browserMCPDownloads {
	t.Helper()
	s, err := openBrowserMCPDownloads(root, downloadTestLog)
	if err != nil {
		t.Fatal(err)
	}
	s.free = func() (uint64, error) { return 1 << 40, nil }
	return s
}

// writePart stands in for Chromium; the file is sparse, so a cap-sized one costs no disk.
func writePart(t *testing.T, path, head string, size int64) {
	t.Helper()
	if err := os.WriteFile(path, []byte(head), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, size); err != nil {
		t.Fatal(err)
	}
}

func downloadEnd(t *testing.T, d *browserMCPDownload) browserMCPDownloadState {
	t.Helper()
	select {
	case <-d.Done():
	case <-time.After(5 * time.Second):
		t.Fatalf("the download did not end: %+v", d.State())
	}
	return d.State()
}

func finishDownload(t *testing.T, d *browserMCPDownload, size int64) browserMCPDownloadState {
	t.Helper()
	writePart(t, d.Path(), "", size)
	d.End(true)
	return downloadEnd(t, d)
}

func downloadNames(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, "downloads"))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// writerFunc runs on each log line.
type writerFunc func()

func (f writerFunc) Write(p []byte) (int, error) { f(); return len(p), nil }

// seedDownloads makes n kept pairs holding total bytes and returns their names.
func seedDownloads(t *testing.T, root string, n int, total int64) []string {
	t.Helper()
	dir := filepath.Join(root, "downloads")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range n {
		size := total / int64(n)
		if i == 0 {
			size += total % int64(n)
		}
		id := fmt.Sprintf("%016x", i)
		writePart(t, filepath.Join(dir, id+".bin"), "", size)
		writePart(t, filepath.Join(dir, id+".json"), "not a record", 12)
	}
	return downloadNames(t, root)
}
