//go:build linux

package main

// browser_mcp_download_book_test.go covers download responses.

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Class 4: the agent reads each end of a download once, on its own tab while that is open, and no reply or log carries the bytes, the path or the name in the log.
func TestBrowserMCPDownloadReplies(t *testing.T) {
	const mib, mark = int64(1 << 20), "MARK-7f3a"
	saving, release := make(chan struct{}), make(chan struct{})
	var hold bool
	stubDownloadStore(t, func(s *browserMCPDownloads) {
		s.step = func(at string) {
			if at == "binned" && hold {
				close(saving)
				<-release
			}
		}
	})
	f := newProfileFixture(t)
	native, pool := f.nativePool(t)
	b := f.binding(t, "alpha")
	b.pageScripts = false
	var poolLogs lockedBuffer // the sessions and their tabs log here, not to f.logs
	pool.log = slog.New(slog.NewTextHandler(&poolLogs, nil))
	c := f.open(t, pool, b)
	first := downloadTab(t, c)
	second := downloadTab(t, c)
	one, two := offeredSink(t, native, 1), offeredSink(t, native, 2)

	says := func(what, got, want string) {
		t.Helper()
		if !strings.Contains(got, want) {
			t.Fatalf("%s: the reply is %q, want %q", what, got, want)
		}
	}
	silent := func(what, got string) {
		t.Helper()
		if strings.Contains(got, "ownload") {
			t.Fatalf("%s: the reply tells of a download: %q", what, got)
		}
	}
	d := one.BeginDownload("report.pdf", "application/pdf", 40*mib)
	if d == nil {
		t.Fatal("a tab with a store refused its first download")
	}
	d.Update(12*mib, 40*mib, func() {})
	silent("another tab", downloadCall(t, c, second, readPage))
	for range 2 {
		says("running", downloadCall(t, c, first, readPage), `A download is running: "report.pdf", 12 of 40 MiB. Keep this tab open and call read_page until it is kept.`)
	}
	writePart(t, d.Path(), mark, 40*mib)
	d.End(true)
	done := downloadEnd(t, d.(*browserMCPDownload))
	says("kept", downloadCall(t, c, first, readPage), `Download kept: "report.pdf", 40 MiB, application/pdf, id `+done.ID+`. It is in the user's store. You cannot open it; give the user this id.`)
	silent("a told end", downloadCall(t, c, first, readPage))

	d = one.BeginDownload("u", "", -1)
	says("unknown length", downloadCall(t, c, first, readPage), `A download is running: "u". Keep`)
	d.End(false)
	says("interrupted", downloadCall(t, c, first, readPage), `"u". Nothing was kept.`)
	if one.BeginDownload("big", "", 200*mib+1) != nil {
		t.Fatal("a file over the cap was admitted")
	}
	says("refused", downloadCall(t, c, first, readPage), "Download refused: over 200 MiB a file. Nothing was kept.")

	// Past 32 untold notes the refused and interrupted ones are counted; a fixed text stays.
	pool.downloads.(*browserMCPDownloadBook).add(browserMCPDownloadNote{tab: "gone", text: browserMCPTextUnbound})
	one.BeginDownload("cut", "", -1).End(false)
	for range 33 {
		one.BeginDownload("big", "", 200*mib+1)
	}
	dropped := downloadCall(t, c, first, readPage)
	says("dropped notes", dropped, "3 more downloads were refused or interrupted. Nothing of them was kept.")
	says("a fixed text", dropped, browserMCPTextUnbound)
	silent("told notes", downloadCall(t, c, first, readPage))

	store := filepath.Join(f.profiles, "alpha", "downloads")
	sent := []string{`view-source:file://` + store, `file://` + store + `/` + done.ID + `.bin`}
	for _, way := range []string{
		`{"action":"navigate","url":"` + sent[1] + `"}`,
		`{"action":"navigate","url":"` + sent[0] + `"}`,
		`{"action":"evaluate","script":"1"}`,
		`{"action":"screenshot"}`, readPage,
	} {
		downloadCall(t, c, first, way)
	}

	hold = true
	d = two.BeginDownload("late", "", 4)
	writePart(t, d.Path(), "", 4)
	d.End(true)
	select {
	case <-saving:
	case <-time.After(5 * time.Second):
		t.Fatal("the save did not start")
	}
	says("closing tab", downloadCall(t, c, second, `{"action":"close_tab"}`), `Download received: "late". It is being saved. Keep this browser open and call any action until it is kept.`)
	close(release)
	downloadEnd(t, d.(*browserMCPDownload))
	says("its tab closed", downloadCall(t, c, first, readPage), `Download kept: "late", 1 MiB, unknown type, id `)

	// A tab whose setup failed refuses with one sentence, and the folder is in no reply or log.
	const unset = "Download refused: this tab could not be connected to the download store. Nothing was kept. Close this tab and open a new one."
	failDownloadSetup.Store(true)
	t.Cleanup(func() { failDownloadSetup.Store(false) })
	third := downloadTab(t, c)
	three := offeredSink(t, native, 3)
	if three.BeginDownload("a", "", 1) != nil || three.BeginDownload("b", "", 1) != nil {
		t.Fatal("a download was admitted by a tab whose setup failed")
	}
	if got := downloadCall(t, c, third, readPage); strings.Count(got, unset) != 1 {
		t.Fatalf("the reply is %q, want %q once", got, unset)
	}
	// When that second call fails too, the page takes no sink, so new_tab fails and the failed tab's place comes free.
	failDownloadRegister.Store(true)
	t.Cleanup(func() { failDownloadRegister.Store(false) })
	if got := downloadCall(t, c, "", `{"action":"new_tab"}`); strings.Contains(got, "tab_id") {
		t.Fatalf("new_tab gave a tab that has no sink: %q", got)
	}
	failDownloadRegister.Store(false)
	// Two tabs are open, so the second of these fits only once the failed one has left the list.
	downloadTab(t, c)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		got := downloadCall(t, c, "", `{"action":"new_tab"}`)
		if strings.Contains(got, "tab_id") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the failed tab keeps its place: %q", got)
		}
	}
	f.close(t, c)
	// A reply may repeat the address the test asked for; anything else that names the store is a leak.
	replies := c.wire.String()
	for _, own := range sent {
		replies = strings.ReplaceAll(replies, own, "")
	}
	for _, leak := range []string{mark, store} {
		if strings.Contains(replies, leak) || strings.Contains(f.logs.String()+poolLogs.String(), leak) {
			t.Fatalf("a reply or the log carries %q", leak)
		}
	}
	if !strings.Contains(poolLogs.String(), "cause=download_setup_failed") {
		t.Fatalf("the failed setup is not in the log: %s", poolLogs.String())
	}
	if strings.Contains(f.logs.String()+poolLogs.String(), "report.pdf") || strings.Contains(c.wire.String(), ".bin\"") {
		t.Fatal("the log carries a name, or a reply a path")
	}
}

// Class 1: a save that outlives the session keeps the profile's lock until it ends, and the next claim holds the file.
func TestBrowserMCPDownloadSaveKeepsLock(t *testing.T) {
	saving, release := make(chan struct{}), make(chan struct{})
	stubDownloadStore(t, func(s *browserMCPDownloads) {
		s.step = func(at string) {
			if at == "binned" {
				close(saving)
				<-release
			}
		}
	})
	wait := browserMCPStoreWait
	browserMCPStoreWait = 10 * time.Millisecond
	t.Cleanup(func() { browserMCPStoreWait = wait })
	f := newProfileFixture(t)
	native, pool := f.nativePool(t)
	b := f.binding(t, "alpha")
	c := f.open(t, pool, b)
	downloadTab(t, c)
	d := offeredSink(t, native, 1).BeginDownload("x", "", 4)
	writePart(t, d.Path(), "", 4)
	d.End(true)
	select {
	case <-saving:
	case <-time.After(5 * time.Second):
		t.Fatal("the save did not start")
	}
	f.close(t, c)
	if claim, err := b.claim(downloadTestLog); err == nil {
		claim.close()
		t.Fatal("the profile was claimed while a save ran")
	} else if !strings.Contains(err.Error(), "up to one minute, or longer while it still saves a download") {
		t.Errorf("the refused claim does not name the save: %v", err)
	}
	close(release)
	downloadEnd(t, d.(*browserMCPDownload))
	deadline := time.Now().Add(5 * time.Second)
	for {
		claim, err := b.claim(downloadTestLog)
		if err == nil {
			claim.close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the lock was not let go after the save: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := downloadNames(t, filepath.Join(f.profiles, "alpha")); len(got) != 2 {
		t.Fatalf("the next claim holds %v, want the pair", got)
	}
}

// Class 6: --browser-mcp leaves no new file readable by others, and no other start of gormlin changes its mask.
func TestBrowserMCPDownloadMask(t *testing.T) {
	browserMCPProcessFixture("TestBrowserMCPDownloadMask")
	defer syscall.Umask(syscall.Umask(0o022))
	for route, want := range map[string]int{"mcp": 0o077, "plain": 0o022} {
		dir := t.TempDir()
		cmd := browserMCPFixtureCommand("TestBrowserMCPDownloadMask", "boot:"+route+":env", browserMCPChildEnv(dir, nil))
		output := browserMCPRunChild(t, cmd, 2*headlessRootReplyBound)
		var got int
		if err := browserMCPReadJSON(filepath.Join(dir, "mask.json"), &got); err != nil || got != want {
			t.Errorf("%s: the mask after the run is %#o (%v), want %#o; output tail: %s", route, got, err, want, browserMCPTail(output))
		}
	}
}

// Class 4 and 6: an unsafe store leaves the sign-ins open and says once that downloads are off; an unbound browser keeps none and makes no folder.
func TestBrowserMCPDownloadNoStore(t *testing.T) {
	f := newProfileFixture(t)
	root := filepath.Join(f.profiles, "alpha")
	f.seed(t, "alpha", "kept-sign-in")
	wide := filepath.Join(root, "downloads")
	if err := os.Mkdir(wide, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(wide, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := checkBrowserMCPProfileDisk(f.profiles, root, uint32(os.Getuid())); err != nil {
		t.Fatalf("an unsafe downloads folder refuses the sign-ins: %v", err)
	}
	for _, tc := range []struct {
		binding *browserMCPProfileBinding
		want    string
	}{
		{f.binding(t, "alpha"), "Download refused: this browser's download store is switched off because its folder is unsafe or cannot be read. Nothing was kept. Tell the user."},
		{nil, "This browser keeps no downloads."},
	} {
		native, pool := f.nativePool(t)
		c := f.open(t, pool, tc.binding)
		tab := downloadTab(t, c)
		sink := offeredSink(t, native, 1)
		if sink.BeginDownload("a", "", 1) != nil || sink.BeginDownload("b", "", 1) != nil {
			t.Fatal("a download was admitted with no store")
		}
		if got := downloadCall(t, c, tab, readPage); strings.Count(got, tc.want) != 1 {
			t.Fatalf("the reply is %q, want %q once", got, tc.want)
		}
		sink.BeginDownload("c", "", 1)
		if got := downloadCall(t, c, tab, readPage); strings.Contains(got, tc.want) {
			t.Fatalf("told twice: %q", got)
		}
		f.close(t, c)
	}
	if entries, err := os.ReadDir(wide); err != nil || len(entries) != 0 {
		t.Fatalf("the unsafe folder was written: %v %v", entries, err)
	}
}
