//go:build unix

package main

// browser_takeover_fixture_test.go covers listener and ticket fixtures.

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const takeoverTestCredential = "operator-secret-listener-fixture"

var takeoverTestTarget = takeoverTarget{session: "ses-a", tab: "tab-1"}

type takeoverTestClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *takeoverTestClock) read() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *takeoverTestClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func writeTakeoverCredential(t *testing.T, dir, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(dir, "credential")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func startTestTakeover(t *testing.T) (*takeoverListener, *takeoverTestClock) {
	t.Helper()
	clock := &takeoverTestClock{now: time.Unix(1_800_000_000, 0)}
	path := writeTakeoverCredential(t, t.TempDir(), takeoverTestCredential+"\n", 0o600)
	l, err := startTakeoverListener(takeoverConfig{addr: "127.0.0.1:0", credentialPath: path, now: clock.read})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(l.close)
	return l, clock
}

// takeoverRefusedWith fails unless err is the named refusal and leaks no secret.
func takeoverRefusedWith(t *testing.T, err error, cause string, secrets ...string) {
	t.Helper()
	var refusal *takeoverRefusal
	if !errors.As(err, &refusal) || refusal.cause != cause {
		t.Fatalf("got %v, want refusal %s", err, cause)
	}
	for _, s := range append(secrets, takeoverTestCredential) {
		if s != "" && strings.Contains(err.Error(), s) {
			t.Fatalf("refusal %q discloses a secret", err.Error())
		}
	}
}

func takeoverValid(l *takeoverListener, ticket, credential string) takeoverAdmission {
	return takeoverAdmission{
		host: l.expectedHost, origins: []string{l.expectedOrigin},
		target: takeoverTestTarget, ticket: ticket, credential: []byte(credential),
	}
}

func mintTestTicket(t *testing.T, l *takeoverListener, p *takeoverPark) string {
	t.Helper()
	ticket, err := l.mint(p)
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	return ticket
}

func beginTestPark(t *testing.T, l *takeoverListener) *takeoverPark {
	t.Helper()
	p, err := l.beginPark(takeoverTestTarget)
	if err != nil {
		t.Fatalf("park: %v", err)
	}
	return p
}

// takeoverRendezvous holds every admission at the compare seam until released.
type takeoverRendezvous struct{ arrived chan chan struct{} }

func holdTakeoverCompares(t *testing.T, l *takeoverListener) *takeoverRendezvous {
	r := &takeoverRendezvous{arrived: make(chan chan struct{}, 64)}
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	l.compareSeam = func() {
		release := make(chan struct{})
		r.arrived <- release
		select {
		case <-release:
		case <-done:
		}
	}
	return r
}

func (r *takeoverRendezvous) wait(t *testing.T) chan struct{} {
	t.Helper()
	select {
	case release := <-r.arrived:
		return release
	case <-time.After(5 * time.Second):
		t.Fatal("no admission reached the compare seam within 5 s")
		return nil
	}
}

type takeoverResult struct {
	viewer *takeoverViewer
	err    error
}

func admitAsync(l *takeoverListener, a takeoverAdmission) chan takeoverResult {
	out := make(chan takeoverResult, 1)
	go func() {
		v, err := l.admit(a)
		out <- takeoverResult{v, err}
	}()
	return out
}

func waitTakeoverResult(t *testing.T, ch chan takeoverResult) takeoverResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("admission did not return within 5 s")
		return takeoverResult{}
	}
}
