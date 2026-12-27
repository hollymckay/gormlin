//go:build linux

package main

// browser_mcp_totp_action_clock_test.go covers authenticator clock fixtures.

import (
	"sync"
	"testing"
	"time"
)

// totpClock is the view's wall and monotonic clock; a wait advances it at once, except the drain's, which the test ends,
// and an answer's, which is handed over once the fake page has acted, at exactly the time asked for.
type totpClock struct {
	mu       sync.Mutex
	at, skew time.Duration // since the epoch; skew moves the wall clock alone
	waits    []time.Duration
	drain    chan time.Time
	draining chan struct{}

	clicked, entered, asked chan struct{} // asked: an answer's time was asked for
	answered                chan struct{} // the view took an answer's time
}

func (c *totpClock) act(done chan struct{}) {
	select {
	case done <- struct{}{}:
	default:
	}
}

func (c *totpClock) answer(acted chan struct{}, end time.Duration) <-chan time.Time {
	for _, left := range []chan struct{}{acted, c.answered} { // left by an earlier call
		select {
		case <-left:
		default:
		}
	}
	ready := make(chan time.Time) // unbuffered, so only a view that waits takes it
	go func() {
		select {
		case <-acted:
		case <-time.After(5 * time.Second):
		}
		c.mu.Lock()
		c.at = end
		c.mu.Unlock()
		select {
		case ready <- time.Time{}:
			c.act(c.answered)
		case <-time.After(5 * time.Second):
		}
	}()
	c.act(c.asked)
	return ready
}

// waited fails a reply that went out without taking its answer's time.
func (c *totpClock) waited(t *testing.T) {
	t.Helper()
	select {
	case <-c.answered:
	case <-time.After(5 * time.Second):
		t.Error("the reply did not wait for its fixed time")
	}
}

func (c *totpClock) mono() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Unix(0, 0).Add(c.at)
}

func (c *totpClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Unix(0, 0).Add(c.at + c.skew)
}

func (c *totpClock) after(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if d == browserMCPTOTPDrain {
		c.draining <- struct{}{}
		return c.drain
	}
	c.waits = append(c.waits, d)
	switch d {
	case 6 * time.Second: // a closed click's or close_tab's answer
		return c.answer(c.clicked, c.at+d)
	case 10 * time.Second: // a submit's answer
		return c.answer(c.entered, c.at+d)
	}
	c.at += d
	ready := make(chan time.Time, 1)
	ready <- time.Time{}
	return ready
}

func (c *totpClock) set(seconds int) {
	c.mu.Lock()
	c.at = time.Duration(seconds) * time.Second
	c.mu.Unlock()
}
