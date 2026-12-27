//go:build unix

package main

// browser_mcp_profile_stalled_test.go covers stalled profile writes.

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

// An export that does not finish is abandoned at a
// deadline inside the session's retirement wait, retirement is still
// confirmed, and the previous sealed jar is kept.
func TestBrowserMCPProfileStalledExport(t *testing.T) {
	f := newProfileFixture(t)
	f.seed(t, "alpha", "GOOD-ZQ")
	f.stall = true
	replies, _ := f.serve(t, f.pool(t), f.binding(t, "alpha"), profileCall(1, `{"action":"evaluate","script":"cookie.sid=LATE-ZQ"}`))
	if replies[1].isError {
		t.Fatalf("the call failed: %+v", replies[1])
	}
	select {
	case e := <-f.exports:
		if !e.bounded || e.deadline.Sub(e.started) >= browserMCPSettleTimeout {
			t.Fatalf("the export's deadline is %v after its start (bounded %v), want under the %s retirement wait",
				e.deadline.Sub(e.started), e.bounded, browserMCPSettleTimeout)
		}
	default:
		t.Fatal("the disconnect ran no export")
	}
	if got := f.saved(t, "alpha"); len(got) != 1 || got[0] != "sid=GOOD-ZQ" {
		t.Fatalf("alpha's jar after a stalled export = %v, want the previous sid=GOOD-ZQ", got)
	}
}

// slowSaveJar is a real sealed jar whose Save waits for release, a write slower than the export deadline; saved receives each Save's result.
type slowSaveJar struct {
	secureJarStore
	release <-chan struct{}
	saved   chan<- error
}

func (j slowSaveJar) Save(cookies []cef.SecureCookie, now time.Time) error {
	<-j.release
	err := j.secureJarStore.Save(cookies, now)
	j.saved <- err
	return err
}

// A save still running at the export deadline is fenced:
// retirement is confirmed without waiting for it, and when it finishes late
// it publishes nothing, so the previous sealed jar is what the next connection restores.
func TestBrowserMCPProfileSlowSave(t *testing.T) {
	f := newProfileFixture(t)
	f.seed(t, "alpha", "GOOD-ZQ")
	release, saved := make(chan struct{}), make(chan error, 4)
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	alpha := f.binding(t, "alpha")
	alpha.open = func(root string) (secureJarStore, error) {
		jar, err := openSealedJar(root)
		if err != nil {
			return nil, err
		}
		return slowSaveJar{secureJarStore: jar, release: release, saved: saved}, nil
	}
	// serve's close requires retirement confirmed while the save is still held.
	replies, _ := f.serve(t, f.pool(t), alpha, profileCall(1, `{"action":"evaluate","script":"cookie.sid=LATE-ZQ"}`))
	if replies[1].isError {
		t.Fatalf("the call failed: %+v", replies[1])
	}
	releaseOnce.Do(func() { close(release) })
	select {
	case <-saved:
	case <-time.After(5 * time.Second):
		t.Fatal("the held save did not finish within 5 s of its release")
	}
	if got := f.saved(t, "alpha"); len(got) != 1 || got[0] != "sid=GOOD-ZQ" {
		t.Fatalf("alpha's jar after a save that finished past its deadline = %v, want the previous sid=GOOD-ZQ", got)
	}
}

// profileLogSignal closes hit on the first record whose message is msg, so a test meets a background outcome without polling the log.
type profileLogSignal struct {
	slog.Handler
	msg  string
	hit  chan struct{}
	once *sync.Once
}

func (h profileLogSignal) Handle(ctx context.Context, r slog.Record) error {
	err := h.Handler.Handle(ctx, r)
	if r.Message == h.msg {
		h.once.Do(func() { close(h.hit) })
	}
	return err
}

func (h profileLogSignal) WithAttrs(a []slog.Attr) slog.Handler {
	h.Handler = h.Handler.WithAttrs(a)
	return h
}

func (h profileLogSignal) WithGroup(name string) slog.Handler {
	h.Handler = h.Handler.WithGroup(name)
	return h
}

// A disconnect whose save stalls before sealing, on the
// key read here, still confirms retirement within its wait, and once the
// stalled save finishes past the absolute deadline it publishes nothing, so
// the previous sealed jar is what the next connection restores.
func TestBrowserMCPProfileStalledStage(t *testing.T) {
	f := newProfileFixture(t)
	f.seed(t, "alpha", "GOOD-ZQ")
	alpha := f.binding(t, "alpha")
	keyPath := filepath.Join(alpha.root, "secure", "cookies.key")
	realKey, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	// After claim opens the jar, the key file becomes a FIFO, so the save's key read blocks until the test writes to it.
	alpha.open = func(root string) (secureJarStore, error) {
		jar, err := openSealedJar(root)
		if err == nil && root == alpha.root {
			if err := os.Remove(keyPath); err != nil {
				return nil, err
			}
			if err := syscall.Mkfifo(keyPath, 0o600); err != nil {
				return nil, err
			}
		}
		return jar, err
	}
	// An O_RDWR open never blocks and counts as a writer, so cleanup frees a reader still waiting in open.
	t.Cleanup(func() {
		if w, err := os.OpenFile(keyPath, os.O_RDWR, 0); err == nil {
			_ = w.Close()
		}
	})
	pool := f.pool(t)
	base, _ := testBootLog()
	settled := profileLogSignal{Handler: base.Handler(), msg: "browser MCP profile save settled after its deadline",
		hit: make(chan struct{}), once: &sync.Once{}}
	pool.log = slog.New(settled)
	replies, _ := f.serve(t, pool, alpha, profileCall(1, `{"action":"evaluate","script":"cookie.sid=LATE-ZQ"}`))
	if replies[1].isError {
		t.Fatalf("the call failed: %+v", replies[1])
	}
	// The O_WRONLY open returns once the stalled save has the FIFO open for reading; the write then ends its read.
	fed := make(chan error, 1)
	go func() {
		w, err := os.OpenFile(keyPath, os.O_WRONLY, 0)
		if err == nil {
			_, err = w.Write(realKey)
			err = errors.Join(err, w.Close())
		}
		fed <- err
	}()
	timeout := time.After(5 * time.Second)
	select {
	case err := <-fed:
		if err != nil {
			t.Fatalf("feed the key FIFO: %v", err)
		}
	case <-timeout:
		t.Fatal("the stalled save's key read did not open within 5 s")
	}
	select {
	case <-settled.hit:
	case <-timeout:
		t.Fatal("the stalled save did not settle within 5 s of its key read's release")
	}
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, realKey, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := f.saved(t, "alpha"); len(got) != 1 || got[0] != "sid=GOOD-ZQ" {
		t.Fatalf("alpha's jar after a save that settled past its deadline = %v, want the previous sid=GOOD-ZQ", got)
	}
}
