//go:build windows || darwin || linux

package cef

// agent_downloads.go covers download tracking.

/*
extern void shim_agent_download_continue(void* callback, const unsigned short* path, int len);
extern void shim_agent_download_cancel(void* callback);
extern void shim_agent_download_release(void* callback);
extern int shim_agent_download_folder(int handle, const unsigned short* dir, int len);
*/
import "C"

import (
	"context"
	"errors"
	"runtime"
)

// AgentDownload is one admitted download of an agent page; no method waits for the CEF thread.
type AgentDownload interface {
	// Path is where the browser writes the bytes.
	Path() string
	// Update takes progress and the way to cancel; false means cancel it now.
	// After an end no Update is called and no callback of that id is used, so the false for a saving or kept file never reaches the engine.
	Update(received, total int64, cancel func()) bool
	// End takes the browser's end; a page that closes ends its downloads as incomplete.
	End(complete bool)
}

// AgentDownloadSink admits one agent page's downloads; nil refuses one.
type AgentDownloadSink interface {
	BeginDownload(name, mimeType string, total int64) AgentDownload
}

// agentDownloadsPerPage bounds the downloads of one page that are held here.
const agentDownloadsPerPage = 4

// agentDownloadTarget is the held before-download callback; releasing it without Continue cancels at once and calls update from inside.
type agentDownloadTarget interface {
	Continue(path string)
	Release()
}

// agentDownloadItem is an item's callback from an update.
type agentDownloadItem interface {
	Cancel()
	Release()
}

// agentDownloadStatus is one update: stopped is cancelled or interrupted, interrupted a set reason, path "" when unknown.
type agentDownloadStatus struct {
	complete, stopped, interrupted bool
	path                           string
	received, total                int64
}

type agentDownloadKey struct {
	page BrowserKey
	id   uint32
}

type agentDownloadEntry struct {
	d      AgentDownload       // nil once it has ended
	before agentDownloadTarget // nil once continued
	item   agentDownloadItem   // nil until the first update
	// dropped is cancelled and waits for its last update or the page's close.
	dropped bool
}

func (e *agentDownloadEntry) release() {
	if e.item != nil {
		e.item.Release()
	}
	if e.before != nil {
		e.before.Release()
	}
}

func (e *agentDownloadEntry) end(complete bool) {
	if d := e.d; d != nil {
		e.d = nil
		d.End(complete)
	}
}

// agentDownloads is the table of running downloads; it is used on CEF's thread only, so it has no lock.
type agentDownloads struct {
	sinks   map[BrowserKey]AgentDownloadSink
	stored  map[BrowserKey]bool // the sink has a store
	entries map[agentDownloadKey]*agentDownloadEntry
	// later runs fn on CEF's thread without waiting; a full queue drops it, and the next update or the close cancels.
	later func(fn func())
	// outside is told that a download ended as a file outside the store.
	outside func()
}

func newAgentDownloads(h *Host) *agentDownloads {
	return &agentDownloads{sinks: map[BrowserKey]AgentDownloadSink{}, entries: map[agentDownloadKey]*agentDownloadEntry{}, stored: map[BrowserKey]bool{},
		later: func(fn func()) {
			h.Dispatch(context.Background(), DispatchLifecycle, nil, func() error { fn(); return nil })
		},
		outside: func() { h.log.Warn("cef.download.file_outside_store", "module", moduleBrowser) }}
}

// allow registers page's sink, in place of an earlier one.
func (t *agentDownloads) allow(page BrowserKey, sink AgentDownloadSink) { t.sinks[page] = sink }

// register sets the page's download folder, when it has a store, and then its sink; a failure changes neither.
func (t *agentDownloads) register(page BrowserKey, sink AgentDownloadSink, dir string, folder func(Handle, string) bool) error {
	if dir != "" && !folder(page.handle, dir) {
		return errors.New("cef: the page's download folder was not set")
	}
	t.allow(page, sink)
	t.stored[page] = dir != ""
	return nil
}

// allowed answers CEF before a download: only a page with a store takes one, and a sink without one is asked so that it tells why.
func (t *agentDownloads) allowed(page BrowserKey) bool {
	if t.stored[page] {
		return true
	}
	if sink := t.sinks[page]; sink != nil {
		sink.BeginDownload("", "", 0)
	}
	return false
}

// AllowDownloads registers the page's sink and makes dir its context's download folder; with no dir it only registers.
func (t *AgentCreationTicket) AllowDownloads(ctx context.Context, sink AgentDownloadSink, dir string) error {
	s, err := t.agentSession()
	if err != nil {
		return err
	}
	return s.windowlessCall(ctx, func() error {
		return s.host.agentDownloadTable().register(s.key, sink, dir, setAgentDownloadFolder)
	})
}

func setAgentDownloadFolder(handle Handle, dir string) bool {
	u := utf16Units(dir)
	set := C.shim_agent_download_folder(C.int(handle), u16ptr(u), C.int(len(u)))
	runtime.KeepAlive(u)
	return set != 0
}

// before takes a before-download and reports whether callback is held; one that is not is released here.
func (t *agentDownloads) before(page BrowserKey, id uint32, name, mimeType string, total int64, interrupted bool, callback agentDownloadTarget) bool {
	k := agentDownloadKey{page, id}
	// A second one for an id is a restart or a fault: the entry leaves first, so a release finds none.
	if e := t.entries[k]; e != nil {
		delete(t.entries, k)
		if e.item != nil && e.d != nil {
			e.item.Cancel()
		}
		e.release()
		callback.Release()
		e.end(false)
		return false
	}
	var d AgentDownload
	if sink := t.sinks[page]; sink != nil {
		d = sink.BeginDownload(name, mimeType, total)
	}
	switch {
	case d == nil:
	case interrupted || t.full(page): // no update would follow, so the store is told now
		d.End(false)
	default:
		t.entries[k] = &agentDownloadEntry{d: d, before: callback}
		return true
	}
	callback.Release()
	return false
}

func (t *agentDownloads) full(page BrowserKey) bool {
	n := 0
	for k := range t.entries {
		if k.page == page {
			n++
		}
	}
	return n >= agentDownloadsPerPage
}

// update takes one update and its callback reference.
func (t *agentDownloads) update(page BrowserKey, id uint32, status agentDownloadStatus, callback agentDownloadItem) {
	k := agentDownloadKey{page, id}
	e := t.entries[k]
	if e == nil {
		callback.Release()
		return
	}
	if status.complete || status.stopped {
		delete(t.entries, k)
		// Such a file is not ours to delete by a name the engine gives, so it is only logged, without the name.
		if status.complete && status.path != "" && (e.d == nil || status.path != e.d.Path()) {
			t.outside()
		}
		complete := status.complete && !e.dropped && (status.path == "" || status.path == e.d.Path())
		callback.Release()
		e.release()
		e.end(complete)
		return
	}
	if e.item == nil {
		e.item = callback
	} else {
		defer callback.Release()
	}
	switch {
	case e.dropped:
	case status.interrupted: // Chromium has begun a restart by itself
		callback.Cancel()
		e.dropped = true
	case status.path != "" && status.path != e.d.Path():
		callback.Cancel()
		e.dropped = true
		e.end(false)
	case !e.d.Update(status.received, status.total, func() { t.later(func() { t.cancel(k) }) }):
		callback.Cancel()
		e.dropped = true
	case e.before != nil:
		e.before.Continue(e.d.Path())
		e.before.Release()
		e.before = nil
	}
}

// cancel is the store's queued cancel; after an end or a drop it touches no callback.
func (t *agentDownloads) cancel(k agentDownloadKey) {
	if e := t.entries[k]; e != nil && !e.dropped && e.item != nil {
		e.item.Cancel()
		e.dropped = true
	}
}

// close ends the page's downloads and forgets its sink; each entry leaves the table before its release calls update.
func (t *agentDownloads) close(page BrowserKey) {
	for k, e := range t.entries {
		if k.page != page {
			continue
		}
		delete(t.entries, k)
		if e.item != nil && e.d != nil {
			e.item.Cancel()
		}
		e.release()
		e.end(false)
	}
	delete(t.sinks, page)
	delete(t.stored, page)
}
