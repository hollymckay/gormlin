//go:build cefnativefixture && linux

package cef

/*
typedef struct {
  int refs, add_refs, releases, acquired, destroyed, over_released, in_memory;
} fx_context_stats_t;
typedef struct {
  int creates, contexts, acquisitions, over_released, browsers;
} fx_counts_t;
void fx_install(void);
int fx_host_start(unsigned long long epoch);
void fx_host_stop(void);
void fx_fail_next_create(void);
void fx_reuse_browser_id(int serial);
fx_counts_t fx_counts(void);
fx_context_stats_t fx_context_stats(int id);
int fx_browser_context(int serial);
int fx_browser_refs(int serial);
void fx_finish_close(int serial, int linger);
void fx_destroy(int serial);
int fx_metadata(int serial, int field, const unsigned short* s, int n);
*/
import "C"

import (
	"runtime"
	"sync"
)

// nativeFixtureCounts is the fake CEF's whole-run tally: browser creation
// calls, request contexts created, context references handed out by a browser
// host, and releases past zero.
type nativeFixtureCounts struct{ Creates, Contexts, Acquisitions, OverReleased, Browsers int }

// nativeFixtureContext is one fake request context's reference ledger.
type nativeFixtureContext struct {
	Refs, AddRefs, Releases, Acquired, OverReleased int
	Destroyed, InMemory                             bool
}

// nativeFixtureHooks receives the fake CEF's close requests and creations,
// which arrive on the UI goroutine inside the shim.
var nativeFixtureHooks struct {
	mu       sync.Mutex
	closes   chan int
	creating func(serial int)
}

//export goFixtureNotify
func goFixtureNotify(kind, serial C.int) {
	nativeFixtureHooks.mu.Lock()
	closes, creating := nativeFixtureHooks.closes, nativeFixtureHooks.creating
	nativeFixtureHooks.mu.Unlock()
	switch {
	case kind == 1 && closes != nil:
		select {
		case closes <- int(serial):
		default:
		}
	case kind == 2 && creating != nil:
		creating(int(serial))
	}
}

func nativeFixtureInstall(closes chan int) {
	nativeFixtureHooks.mu.Lock()
	nativeFixtureHooks.closes, nativeFixtureHooks.creating = closes, nil
	nativeFixtureHooks.mu.Unlock()
	C.fx_install()
}

// nativeFixtureDuringCreate runs f inside the next fake creation, after CEF's
// OnAfterCreated and before the shim returns to Go.
func nativeFixtureDuringCreate(f func(serial int)) {
	nativeFixtureHooks.mu.Lock()
	nativeFixtureHooks.creating = f
	nativeFixtureHooks.mu.Unlock()
}

func nativeFixtureStart(epoch uint64) bool { return C.fx_host_start(C.ulonglong(epoch)) != 0 }
func nativeFixtureStop()                   { C.fx_host_stop() }
func nativeFixtureFailNextCreate()         { C.fx_fail_next_create() }
func nativeFixtureReuseID(serial int)      { C.fx_reuse_browser_id(C.int(serial)) }
func nativeFixtureBrowserContext(serial int) int {
	return int(C.fx_browser_context(C.int(serial)))
}
func nativeFixtureBrowserRefs(serial int) int { return int(C.fx_browser_refs(C.int(serial))) }
func nativeFixtureFinishClose(serial int, linger bool) {
	l := 0
	if linger {
		l = 1
	}
	C.fx_finish_close(C.int(serial), C.int(l))
}
func nativeFixtureDestroy(serial int) { C.fx_destroy(C.int(serial)) }

func nativeFixtureTally() nativeFixtureCounts {
	c := C.fx_counts()
	return nativeFixtureCounts{int(c.creates), int(c.contexts), int(c.acquisitions), int(c.over_released), int(c.browsers)}
}

func nativeFixtureContextLedger(id int) nativeFixtureContext {
	s := C.fx_context_stats(C.int(id))
	return nativeFixtureContext{Refs: int(s.refs), AddRefs: int(s.add_refs), Releases: int(s.releases), Acquired: int(s.acquired),
		OverReleased: int(s.over_released), Destroyed: s.destroyed != 0, InMemory: s.in_memory != 0}
}

// nativeFixtureMetadata sends field 1 (main-frame address) or 2 (title) through
// the browser's own client; false when that client has no display handler.
func nativeFixtureMetadata(serial, field int, value string) bool {
	u := utf16Units(value)
	ok := C.fx_metadata(C.int(serial), C.int(field), u16ptr(u), C.int(len(u))) != 0
	runtime.KeepAlive(u)
	return ok
}
