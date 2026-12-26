//go:build windows

package singleinstance

import (
	"bytes"

	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// The forwarder closes its end as soon as it has the acknowledgement, and on an
// orderly restart that is the same instant the primary drains. That close is how
// every exchange ends, so it must not be reported as a pipe failure; a real
// failure (the deadline, a protocol error) still warns. Observed live at
// 2026-11-29 15:08:36.841, in the same microsecond as app.restart.requested.
func TestPeerCloseEndsTheDrainWithoutAFailure(t *testing.T) {
	// The live line's error text, so this test names the status it is about.
	if got := windows.ERROR_BROKEN_PIPE.Error(); got != "The pipe has been ended." {
		t.Fatalf("ERROR_BROKEN_PIPE reads %q; the 15:08:36.841 line carried \"The pipe has been ended.\"", got)
	}

	root := filepath.Join(t.TempDir(), ".gormlin-drain")
	logs := &syncBuffer{}
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	primary, err := Acquire(root, log)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer primary.Close()

	if err = Forward(root, "gormlin://alert/open?event_id=drain-test", 2*time.Second, log); err != nil {
		t.Fatalf("forward: %v", err)
	}
	<-primary.Activations()

	// The listener drains the peer's close on its own goroutine; wait for the
	// response_drain receipt rather than assuming it has happened yet.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(logs.String(), "phase=response_drain") {
		time.Sleep(5 * time.Millisecond)
	}

	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.HasPrefix(line, "time=") && strings.Contains(line, "level=WARN") &&
			strings.Contains(line, `msg="single instance pipe operation failed"`) {
			t.Fatalf("a peer closing its end is how the exchange ends, but it was logged as a failure: %s", line)
		}
	}
	if !strings.Contains(logs.String(), `msg="single instance pipe drain ended by peer close"`) ||
		!strings.Contains(logs.String(), "cause=peer_closed") {
		t.Fatalf("the drain did not record the peer's close as its expected end; log was:\n%s", logs.String())
	}
}
