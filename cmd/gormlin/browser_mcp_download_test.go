//go:build linux

package main

// browser_mcp_download_test.go covers download storage limits.

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// Class 3: after a kill at any step of a save, the next claim holds whole files only.
func TestBrowserMCPDownloadKillAtEachStep(t *testing.T) {
	if spec := os.Getenv(downloadKillEnv); spec != "" {
		step, root, _ := strings.Cut(spec, " ")
		s := openTestDownloads(t, root)
		d := s.Begin("new", "text/plain", 8)
		kill := func() {
			_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
			select {}
		}
		s.step = func(at string) {
			if at != step {
				return
			}
			if at == "record_written" {
				_ = os.Truncate(filepath.Join(s.Dir(), d.State().ID+".json.tmp"), 5)
			}
			kill()
		}
		writePart(t, d.Path(), "half", 4)
		if step == "part" {
			kill()
		}
		finishDownload(t, d, 8)
		t.Fatalf("step %q never came", step)
	}
	for _, step := range []string{"part", "binned", "record_written", "recorded"} {
		root := resolvedTempDir(t)
		// The seeded pair's record is unreadable: it stays.
		want := seedDownloads(t, root, 1, 3)
		child := exec.Command(os.Args[0], "-test.run=^TestBrowserMCPDownloadKillAtEachStep$", "-test.timeout=4s")
		child.Env = append(os.Environ(), downloadKillEnv+"="+step+" "+root)
		out, err := child.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("%s: the child was not killed at its step: %v\n%s", step, err, out)
		}
		openTestDownloads(t, root)
		got := downloadNames(t, root)
		if step != "recorded" {
			if !slices.Equal(got, want) {
				t.Fatalf("%s: the next claim holds %v, want %v", step, got, want)
			}
			continue
		}
		if len(got) != 4 {
			t.Fatalf("%s: the next claim holds %v, want both pairs", step, got)
		}
		for _, name := range got {
			if info, err := os.Stat(filepath.Join(root, "downloads", name)); err != nil || !slices.Contains(want, name) && strings.HasSuffix(name, ".bin") && info.Size() != 8 {
				t.Fatalf("%s: %s is not whole: %v", step, name, err)
			}
		}
	}
}

// Class 4: a file at a cap is kept, one byte or file more is refused in that cap's words, and no refusal removes a kept file.
func TestBrowserMCPDownloadCaps(t *testing.T) {
	const mib, gib = int64(1 << 20), int64(1 << 30)
	const tooBig, full = "over 200 MiB a file", "the store is full (1 GiB or 200 files) and the user must clear it"
	kept := func(what string, got browserMCPDownloadState) {
		t.Helper()
		if got.Phase != browserMCPDownloadKept || got.Reason != "" {
			t.Fatalf("%s: %+v, want kept", what, got)
		}
	}
	refused := func(what string, got browserMCPDownloadState, words string) {
		t.Helper()
		if got.Phase != browserMCPDownloadRefused || got.Reason != words {
			t.Fatalf("%s: %+v, want refused %q", what, got, words)
		}
	}
	// grown is an unknown-length download whose update reports size.
	grown := func(s *browserMCPDownloads, size int64) (d *browserMCPDownload, cancelled *bool) {
		d, cancelled = s.Begin("u", "", -1), new(bool)
		writePart(t, d.Path(), "", size)
		on := d.Update(size, -1, func() { *cancelled = true })
		if on == *cancelled {
			t.Fatalf("update at %d returned %v with cancelled %v", size, on, *cancelled)
		}
		return d, cancelled
	}

	root := resolvedTempDir(t)
	s := openTestDownloads(t, root)
	kept("a stated 200 MiB", finishDownload(t, s.Begin("a", "", 200*mib), 200*mib))
	refused("a stated 200 MiB and a byte", s.Begin("a", "", 200*mib+1).State(), tooBig)
	d, cancelled := grown(s, 200*mib)
	if *cancelled {
		t.Fatal("an unknown length of 200 MiB was cancelled")
	}
	kept("an unknown 200 MiB", finishDownload(t, d, 200*mib))
	d, _ = grown(s, 200*mib+1)
	refused("an unknown 200 MiB and a byte", d.State(), tooBig)
	if _, err := os.Lstat(d.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the cancelled download's part stayed")
	}
	refused("a wrong stated length", finishDownload(t, s.Begin("w", "", 10), 200*mib+1), tooBig)

	root = resolvedTempDir(t)
	seeded := seedDownloads(t, root, 6, gib-100)
	s = openTestDownloads(t, root)
	refused("a byte past 1 GiB", s.Begin("b", "", 101).State(), full)
	d, _ = grown(s, 101)
	refused("an unknown byte past 1 GiB", d.State(), full)
	refused("a wrong stated length past 1 GiB", finishDownload(t, s.Begin("w", "", 1), 101), full)
	first := s.Begin("first", "", 60)
	refused("the second for the last room", s.Begin("second", "", 41).State(), full)
	second := s.Begin("second", "", 40)
	kept("the first", finishDownload(t, first, 60))
	kept("the last byte", finishDownload(t, second, 40))
	for _, name := range seeded {
		if !slices.Contains(downloadNames(t, root), name) {
			t.Fatalf("a refusal removed %s", name)
		}
	}
	// The next claim counts the folder as it is.
	refused("a full store after a new claim", openTestDownloads(t, root).Begin("b", "", 1).State(), full)

	root = resolvedTempDir(t)
	seedDownloads(t, root, 199, 199)
	s = openTestDownloads(t, root)
	last := s.Begin("200th", "", 1)
	refused("a 201st file while the 200th runs", s.Begin("201st", "", 1).State(), full)
	kept("the 200th file", finishDownload(t, last, 1))
	refused("a 201st file", s.Begin("201st", "", 1).State(), full)

	root = resolvedTempDir(t)
	seedDownloads(t, root, 198, 198)
	s = openTestDownloads(t, root)
	stuck := s.Begin("stuck", "", 1)
	if err := os.MkdirAll(filepath.Join(stuck.Path(), "held"), 0o700); err != nil {
		t.Fatal(err)
	}
	stuck.Cancel()
	stuck.End(false)
	if got := s.Begin("199", "", 1).State(); got.Phase != browserMCPDownloadRunning {
		t.Fatalf("a part that stays was counted twice: %+v", got)
	}
	refused("a part that stays", s.Begin("200", "", 1).State(), full)

	s = openTestDownloads(t, resolvedTempDir(t))
	four := []*browserMCPDownload{}
	for range 4 {
		four = append(four, s.Begin("r", "", 1))
	}
	refused("a fifth at once", s.Begin("r", "", 1).State(), "4 are running")
	kept("one of four", finishDownload(t, four[0], 1))
	if got := s.Begin("r", "", 1).State(); got.Phase != browserMCPDownloadRunning {
		t.Fatalf("an ended download kept its slot: %+v", got)
	}

	s = openTestDownloads(t, resolvedTempDir(t))
	free := uint64(2*gib + 10)
	s.free = func() (uint64, error) { return free, nil }
	const low = "too little free disk"
	refused("a byte into the reserve", s.Begin("d", "", 11).State(), low)
	held := s.Begin("d", "", 6)
	refused("two that pass the reserve together", s.Begin("d", "", 5).State(), low)
	d, _ = grown(s, 0)
	free = uint64(2*gib + 5)
	held.Update(0, 6, func() {})
	refused("a disk that filled meanwhile", held.State(), low)
	free = uint64(2*gib - 1)
	d.Update(1, -1, func() {})
	refused("an unknown length on a full disk", d.State(), low)
	s.free = func() (uint64, error) { return 0, errors.New("unread") }
	refused("free space that cannot be read", s.Begin("d", "", 1).State(), low)
}
