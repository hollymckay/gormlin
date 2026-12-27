//go:build linux

package main

// browser_mcp_download_save_test.go covers download publication checks.

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"unicode"
)

// Class 4: a save that fails leaves no half pair and is told as interrupted, and an unreadable folder loses nothing.
func TestBrowserMCPDownloadFailedSaveAndListing(t *testing.T) {
	for fault, step := range map[string]string{"record write": "record", "last sync": "sync", "part sync": "part", "record sync": "record", "swapped part": "part"} {
		root := resolvedTempDir(t)
		s := openTestDownloads(t, root)
		var logged lockedBuffer
		s.log = slog.New(slog.NewTextHandler(&logged, nil))
		d := s.Begin("f", "", 4)
		if fault == "record write" {
			if err := os.Mkdir(filepath.Join(s.Dir(), d.State().ID+".json.tmp"), 0o700); err != nil {
				t.Fatal(err)
			}
		} else {
			s.sync = func(f *os.File) error {
				switch {
				case fault == "last sync" && f.Name() == s.Dir(), fault == "part sync" && f.Name() == d.Path(),
					fault == "record sync" && strings.HasSuffix(f.Name(), ".json.tmp"):
					return errors.New("injected")
				case fault == "swapped part" && f.Name() == d.Path():
					// Another file takes the hashed part's name before the rename.
					if err := os.Remove(d.Path()); err != nil {
						return err
					}
					writePart(t, d.Path(), "other", 4)
				}
				return f.Sync()
			}
		}
		if got := finishDownload(t, d, 4); got.Phase != browserMCPDownloadInterrupted {
			t.Fatalf("%s: %+v, want interrupted", fault, got)
		}
		if got := downloadNames(t, root); len(got) != 0 {
			t.Fatalf("%s: left %v", fault, got)
		}
		if !strings.Contains(logged.String(), "step="+step) || strings.Contains(logged.String(), root) {
			t.Fatalf("%s: the log does not name the step alone: %s", fault, logged.String())
		}
	}

	// A rest that cannot be removed after the rename to .bin is counted.
	rest := openTestDownloads(t, resolvedTempDir(t))
	stuck := rest.Begin("f", "", 4)
	rest.sync = func(f *os.File) error {
		if f.Name() == stuck.Path() {
			if err := errors.Join(os.Remove(f.Name()), os.MkdirAll(filepath.Join(f.Name(), "x"), 0o700)); err != nil {
				return err
			}
		}
		return f.Sync()
	}
	if got := finishDownload(t, stuck, 4); got.Phase != browserMCPDownloadInterrupted || rest.files != 1 {
		t.Fatalf("a rest that stays: %+v, %d files counted, want 1", got, rest.files)
	}

	root := resolvedTempDir(t)
	want := seedDownloads(t, root, 1, 1)
	dir := filepath.Join(root, "downloads")
	for i := range 999 {
		writePart(t, filepath.Join(dir, fmt.Sprintf("junk%d", i)), "", 0)
	}
	want = downloadNames(t, root)
	if _, err := openBrowserMCPDownloads(root, downloadTestLog); err == nil || len(downloadNames(t, root)) != len(want) {
		t.Fatalf("a folder past 1,000 entries: err %v, %d of %d entries left", err, len(downloadNames(t, root)), len(want))
	}
	if os.Geteuid() == 0 {
		return
	}
	if err := os.Chmod(dir, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	_, err := openBrowserMCPDownloads(root, downloadTestLog)
	if chmod := os.Chmod(dir, 0o700); chmod != nil {
		t.Fatal(chmod)
	}
	if err == nil || len(downloadNames(t, root)) != len(want) {
		t.Fatalf("a folder that cannot be listed: err %v, %d entries left", err, len(downloadNames(t, root)))
	}
}

// Class 6: the site's name is never part of a path, and the name that is told and recorded is clean.
func TestBrowserMCPDownloadSiteName(t *testing.T) {
	root := resolvedTempDir(t)
	s := openTestDownloads(t, root)
	names := []string{"../../x", "/etc/x", "a\n\x1b[31m\u202e\"'`\\b\xff", strings.Repeat("n", 5000), "", "same", "same"}
	ids := map[string]bool{}
	for _, name := range names {
		got := finishDownload(t, s.Begin(name, "text/\nhtml\"", 1), 1)
		ids[got.ID] = true
		raw, err := os.ReadFile(filepath.Join(root, "downloads", got.ID+".json"))
		if err != nil {
			t.Fatalf("%q: %v", name, err)
		}
		var record browserMCPDownloadRecord
		if err := json.Unmarshal(raw, &record); err != nil || record.ID != got.ID || record.Name != got.Name || record.Type != "text/_html_" || record.Size != 1 ||
			record.SHA256 != "6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d" {
			t.Fatalf("%q: record %s, %v", name, raw, err)
		}
		dirty := strings.IndexFunc(got.Name, func(r rune) bool { return !unicode.IsPrint(r) || strings.ContainsRune("/\\\"'`\ufffd", r) })
		if got.Name == "" || len([]rune(got.Name)) > 120 || dirty >= 0 {
			t.Fatalf("%q is told as %q", name, got.Name)
		}
	}
	if len(ids) != len(names) || len(downloadNames(t, root)) != 2*len(names) {
		t.Fatalf("%d downloads made %v", len(names), downloadNames(t, root))
	}
}

// Class 6: a swapped part is refused without a wait, kept files are 0600, and an unsafe folder takes nothing.
func TestBrowserMCPDownloadUnsafeFiles(t *testing.T) {
	root := resolvedTempDir(t)
	s := openTestDownloads(t, root)
	other := filepath.Join(resolvedTempDir(t), "other")
	writePart(t, other, "kept elsewhere", 14)
	for what, swap := range map[string]func(string) error{
		"symlink":     func(p string) error { return os.Symlink(other, p) },
		"FIFO":        func(p string) error { return syscall.Mkfifo(p, 0o600) },
		"second link": func(p string) error { return os.Link(other, p) },
	} {
		d := s.Begin(what, "", 14)
		if err := swap(d.Path()); err != nil {
			t.Fatal(err)
		}
		d.End(true)
		if got := downloadEnd(t, d); got.Phase != browserMCPDownloadInterrupted || len(downloadNames(t, root)) != 0 {
			t.Fatalf("%s: %+v left %v", what, got, downloadNames(t, root))
		}
	}
	if info, err := os.Stat(other); err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("the other file was changed: %v", err)
	}
	finishDownload(t, s.Begin("m", "", 1), 1)
	for _, name := range downloadNames(t, root) {
		if info, err := os.Lstat(filepath.Join(s.Dir(), name)); err != nil || info.Mode() != 0o600 {
			t.Fatalf("%s is not 0600: %v", name, err)
		}
	}

	wide, linked, target := resolvedTempDir(t), resolvedTempDir(t), resolvedTempDir(t)
	if err := os.Mkdir(filepath.Join(wide, "downloads"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(wide, "downloads"), 0o755); err != nil {
		t.Fatal(err)
	}
	writePart(t, filepath.Join(wide, "downloads", "junk"), "", 0)
	writePart(t, filepath.Join(target, "junk"), "", 0)
	if err := os.Symlink(target, filepath.Join(linked, "downloads")); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{wide, linked} {
		if _, err := openBrowserMCPDownloads(bad, downloadTestLog); err == nil {
			t.Fatal("an unsafe folder was opened")
		}
	}
	for _, dir := range []string{filepath.Join(wide, "downloads"), target} {
		if _, err := os.Lstat(filepath.Join(dir, "junk")); err != nil {
			t.Fatalf("an unsafe folder was swept: %v", err)
		}
	}
}
