//go:build linux

package main

import (
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"syscall"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

const (
	browserMCPTextUnbound  = "This browser keeps no downloads."
	browserMCPTextStoreOff = "Download refused: this browser's download store is switched off because its folder is unsafe or cannot be read. Nothing was kept. Tell the user."
	browserMCPTextUnset    = "Download refused: this tab could not be connected to the download store. Nothing was kept. Close this tab and open a new one."
	// browserMCPBookMax bounds the untold entries; past it the oldest refused or interrupted one is dropped and counted.
	browserMCPBookMax = 32
)

func init() {
	restrictBrowserMCPFileMask = func() { syscall.Umask(0o077) }
	newBrowserMCPBook = func() browserMCPBook { return &browserMCPDownloadBook{} }
	openBrowserMCPStore = func(root string, log *slog.Logger) (browserMCPStore, error) {
		s, err := openBrowserMCPDownloads(root, log)
		if err != nil {
			return nil, err
		}
		return s, nil
	}
}

// browserMCPDownloadNote is one thing to tell: a download, or a fixed text.
type browserMCPDownloadNote struct {
	tab, text string
	d         *browserMCPDownload
}

type browserMCPDownloadBook struct {
	mu      sync.Mutex
	entries []browserMCPDownloadNote
	// said holds each open tab's fixed texts, so each is told once a tab.
	said    map[browserMCPDownloadNote]bool
	dropped int
}

func (b *browserMCPDownloadBook) add(note browserMCPDownloadNote) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if note.d == nil {
		if b.said[note] {
			return
		}
		if b.said == nil {
			b.said = map[browserMCPDownloadNote]bool{}
		}
		b.said[note] = true
	}
	if len(b.entries) >= browserMCPBookMax {
		if i := slices.IndexFunc(b.entries, func(n browserMCPDownloadNote) bool {
			if n.d == nil {
				return false
			}
			phase := n.d.State().Phase
			return phase == browserMCPDownloadRefused || phase == browserMCPDownloadInterrupted
		}); i >= 0 {
			b.entries = slices.Delete(b.entries, i, i+1)
			b.dropped++
		}
	}
	b.entries = append(b.entries, note)
}

type browserMCPDownloadTab struct {
	book  *browserMCPDownloadBook
	tab   string
	store *browserMCPDownloads
	why   string // what a tab with no store is told
}

func (b *browserMCPDownloadBook) sink(tab string, claim *browserMCPProfileClaim) (cef.AgentDownloadSink, string) {
	s := browserMCPDownloadTab{book: b, tab: tab, why: browserMCPTextUnbound}
	if claim != nil {
		s.why = browserMCPTextStoreOff
		s.store, _ = claim.store.(*browserMCPDownloads)
	}
	if s.store == nil {
		return s, ""
	}
	return s, s.store.Dir()
}

// unset is the sink of a tab whose setup failed.
func (b *browserMCPDownloadBook) unset(tab string) cef.AgentDownloadSink {
	return browserMCPDownloadTab{book: b, tab: tab, why: browserMCPTextUnset}
}

func (s browserMCPDownloadTab) BeginDownload(name, kind string, total int64) cef.AgentDownload {
	if s.store == nil {
		s.book.add(browserMCPDownloadNote{tab: s.tab, text: s.why})
		return nil
	}
	d := s.store.Begin(name, kind, total)
	s.book.add(browserMCPDownloadNote{tab: s.tab, d: d})
	if d.State().Phase != browserMCPDownloadRunning {
		return nil
	}
	return d
}

// hasFailure leaves each notice for its tab because a closed view cannot give details.
func (b *browserMCPDownloadBook) hasFailure() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.dropped > 0 || slices.ContainsFunc(b.entries, func(n browserMCPDownloadNote) bool {
		if n.d == nil {
			return true
		}
		phase := n.d.State().Phase
		return phase == browserMCPDownloadRefused || phase == browserMCPDownloadInterrupted
	})
}

// notices tells each end once; a running or saving download is told on every reply until it ends.
func (b *browserMCPDownloadBook) notices(tab string, open map[string]bool) (out []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.entries = slices.DeleteFunc(b.entries, func(n browserMCPDownloadNote) bool {
		if n.tab != tab && open[n.tab] {
			return false
		}
		text, done := n.tell(open[n.tab])
		if text != "" && !slices.Contains(out, text) {
			out = append(out, text)
		}
		return done
	})
	if b.dropped > 0 {
		out = append(out, fmt.Sprintf("%d more downloads were refused or interrupted. Nothing of them was kept.", b.dropped))
		b.dropped = 0
	}
	maps.DeleteFunc(b.said, func(n browserMCPDownloadNote, _ bool) bool { return !open[n.tab] })
	return out
}

// tell is the note's text and whether that was its last.
func (n browserMCPDownloadNote) tell(open bool) (string, bool) {
	if n.d == nil {
		return n.text, true
	}
	s := n.d.State()
	mib := func(size int64) int64 { return (size + 1<<20 - 1) >> 20 }
	switch s.Phase {
	case browserMCPDownloadRunning:
		if !open {
			return "", false
		}
		size := ""
		if s.Total > 0 {
			size = fmt.Sprintf(", %d of %d MiB", mib(s.Received), mib(s.Total))
		}
		return fmt.Sprintf(`A download is running: "%s"%s. Keep this tab open and call read_page until it is kept.`, s.Name, size), false
	case browserMCPDownloadSaving:
		return fmt.Sprintf(`Download received: "%s". It is being saved. Keep this browser open and call any action until it is kept.`, s.Name), false
	case browserMCPDownloadKept:
		kind := s.Type
		if kind == "" {
			kind = "unknown type"
		}
		return fmt.Sprintf(`Download kept: "%s", %d MiB, %s, id %s. It is in the user's store. You cannot open it; give the user this id.`, s.Name, mib(s.Received), kind, s.ID), true
	case browserMCPDownloadRefused:
		return "Download refused: " + s.Reason + ". Nothing was kept.", true
	}
	return fmt.Sprintf(`A download was interrupted or its tab closed before its end: "%s". Nothing was kept.`, s.Name), true
}
