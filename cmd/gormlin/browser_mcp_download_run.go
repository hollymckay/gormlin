//go:build linux

package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// Begin admits a download of total bytes, 0 or less when unknown; the result's State says whether it runs.
func (s *browserMCPDownloads) Begin(name, kind string, total int64) *browserMCPDownload {
	var id [8]byte
	_, _ = rand.Read(id[:]) // crypto/rand.Read never fails
	cleaned := browserMCPDownloadClean(name)
	if cleaned == "" {
		cleaned = "download"
	}
	d := &browserMCPDownload{store: s, done: make(chan struct{}), state: browserMCPDownloadState{
		ID: hex.EncodeToString(id[:]), Name: cleaned, Type: browserMCPDownloadType(kind), Total: max(total, 0)}}
	free, logged := s.room(), func() {}
	s.mu.Lock()
	if s.closed {
		logged = s.settle(d, browserMCPDownloadInterrupted, "")
	} else if reason := s.over(d, d.state.Total, free); reason != "" {
		logged = s.settle(d, browserMCPDownloadRefused, reason)
	} else {
		s.active[d] = true
	}
	s.mu.Unlock()
	logged()
	return d
}

// over names the cap d would pass holding size bytes, beside every other active download; the caller holds s.mu.
func (s *browserMCPDownloads) over(d *browserMCPDownload, size int64, free uint64) string {
	if size > browserMCPDownloadFileMax {
		return browserMCPDownloadTooBig
	}
	others, running, pending := int64(0), 0, max(size-d.state.Received, 0)
	for o := range s.active {
		if o == d {
			continue
		}
		running++
		others += max(o.state.Total, o.state.Received)
		pending += max(o.state.Total-o.state.Received, 0)
	}
	switch {
	case running >= browserMCPDownloadActive:
		return browserMCPDownloadBusy
	case s.files+running >= browserMCPDownloadFiles || s.bytes+others+size > browserMCPDownloadStoreMax:
		return browserMCPDownloadFull
	}
	// A saving download's bytes are on the disk already.
	if d.state.Phase == browserMCPDownloadRunning {
		if free < browserMCPDownloadReserve+uint64(pending) {
			return browserMCPDownloadNoRoom
		}
	}
	return ""
}

// settle ends d and frees its slot; the caller holds s.mu and calls the returned log line after it.
func (s *browserMCPDownloads) settle(d *browserMCPDownload, phase browserMCPDownloadPhase, reason string) func() {
	d.state.Phase, d.state.Reason = phase, reason
	delete(s.active, d)
	size := max(d.state.Total, d.state.Received)
	log, id := s.log, d.state.ID
	close(d.done)
	return func() {
		log.Info("browser MCP download ended", "module", "browser", "receipt", true, "id", id, "size", size,
			"outcome", [...]string{"running", "saving", "kept", "refused", "interrupted"}[phase], "cause", reason)
	}
}

// Close cancels each running download, admits no more, and returns a channel that closes when no save runs.
func (s *browserMCPDownloads) Close() <-chan struct{} {
	s.mu.Lock()
	s.closed = true
	var running []*browserMCPDownload
	for d := range s.active {
		running = append(running, d)
	}
	s.mu.Unlock()
	for _, d := range running {
		d.Cancel()
	}
	idle := make(chan struct{})
	go func() {
		s.saves.Wait()
		close(idle)
	}()
	return idle
}

// Path is where the browser writes the bytes.
func (d *browserMCPDownload) Path() string {
	return filepath.Join(d.store.dir, "part-"+d.state.ID)
}

// Done closes when the download is kept, refused or interrupted.
func (d *browserMCPDownload) Done() <-chan struct{} { return d.done }

// State is the download as it may be told.
func (d *browserMCPDownload) State() browserMCPDownloadState {
	d.store.mu.Lock()
	defer d.store.mu.Unlock()
	return d.state
}

// Update records progress and the way to cancel, and reports whether the download still runs; a dropped one is cancelled here.
func (d *browserMCPDownload) Update(received, total int64, cancel func()) bool {
	s := d.store
	free, logged := s.room(), func() {}
	s.mu.Lock()
	switch d.state.Phase {
	case browserMCPDownloadSaving, browserMCPDownloadKept:
		s.mu.Unlock()
		return false
	case browserMCPDownloadRunning:
		d.cancel = cancel
		received, total = max(received, 0), max(total, 0)
		// Stored first, so the room still needed excludes what is on the disk.
		d.state.Received, d.state.Total = received, total
		reason := s.over(d, max(received, total), free)
		if reason == "" {
			s.mu.Unlock()
			return true
		}
		logged = s.settle(d, browserMCPDownloadRefused, reason)
	}
	s.mu.Unlock()
	logged()
	d.drop(cancel)
	return false
}

// Cancel ends a running download, as its page's close does; one whose end came first is left to its save.
func (d *browserMCPDownload) Cancel() {
	s := d.store
	s.mu.Lock()
	if d.state.Phase != browserMCPDownloadRunning {
		s.mu.Unlock()
		return
	}
	cancel := d.cancel
	logged := s.settle(d, browserMCPDownloadInterrupted, "")
	s.mu.Unlock()
	logged()
	d.drop(cancel)
}

// drop cancels the browser's side and removes the part, outside s.mu because cancel may call back.
func (d *browserMCPDownload) drop(cancel func()) {
	if cancel != nil {
		cancel()
	}
	d.removePart()
}

// removePart removes the part; one that stays is counted against the caps, once.
func (d *browserMCPDownload) removePart() {
	if err := os.Remove(d.Path()); err == nil || errors.Is(err, fs.ErrNotExist) {
		return
	}
	s := d.store
	size := s.size(d.Path())
	s.mu.Lock()
	defer s.mu.Unlock()
	if !d.stuck {
		d.stuck = true
		s.count(size)
	}
}

// End takes the browser's end; a complete download is saved on another goroutine, never on the caller's.
func (d *browserMCPDownload) End(complete bool) {
	s := d.store
	s.mu.Lock()
	// A dropped download's late end can leave bytes behind.
	if d.state.Phase != browserMCPDownloadRunning {
		dropped := d.state.Phase == browserMCPDownloadRefused || d.state.Phase == browserMCPDownloadInterrupted
		s.mu.Unlock()
		if dropped {
			d.removePart()
		}
		return
	}
	if !complete {
		s.mu.Unlock()
		d.Cancel()
		return
	}
	d.state.Phase = browserMCPDownloadSaving
	s.saves.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.saves.Done()
		s.saving.Lock()
		defer s.saving.Unlock()
		s.save(d)
	}()
}

// browserMCPDownloadClean makes the site's text safe to tell: at most 120 characters, none unprintable, a quote or a path separator.
func browserMCPDownloadClean(text string) string {
	return browserMCPDownloadMask(text, `/\`)
}

// browserMCPDownloadType is browserMCPDownloadClean that keeps the slash of a MIME type, which separates no path.
func browserMCPDownloadType(text string) string {
	return browserMCPDownloadMask(text, `\`)
}

func browserMCPDownloadMask(text, separators string) string {
	var out strings.Builder
	n := 0
	for _, r := range text {
		if n == browserMCPDownloadName {
			break
		}
		if !unicode.IsPrint(r) || r == unicode.ReplacementChar || r == '`' || unicode.Is(unicode.Quotation_Mark, r) || strings.ContainsRune(separators, r) {
			r = '_'
		}
		out.WriteRune(r)
		n++
	}
	return out.String()
}
