package main

// browser_mcp_conn.go covers connection outbox.

import (
	"bytes"
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
)

// browserMCPConn is one serve run's state that a parked call shares with the
// loop: what initialize negotiated, the queued park lines and late replies,
// and the end of the connection.
type browserMCPConn struct {
	tracker        *browserMCPTakeover
	urlElicitation atomic.Bool
	ended          chan struct{} // closed once at the end of input or serve's return; every park on this connection ends
	endOnce        sync.Once
	returned       chan struct{} // closed by serve's return; a late reply is then dropped
	wake           chan struct{} // one token while a line or reply is queued

	mu      sync.Mutex
	lines   [][]byte
	replies []*browserMCPResponse
	pending int // Calls remain counted through a park until their reply is queued.
	closing int
	lanes   map[browserMCPLaneKey]*browserMCPLane
}

type browserMCPConnKey struct{}

func newBrowserMCPConn() *browserMCPConn {
	return &browserMCPConn{ended: make(chan struct{}), returned: make(chan struct{}), wake: make(chan struct{}, 1)}
}

func browserMCPConnFrom(ctx context.Context) *browserMCPConn {
	conn, _ := ctx.Value(browserMCPConnKey{}).(*browserMCPConn)
	return conn
}

func (c *browserMCPConn) end() { c.endOnce.Do(func() { close(c.ended) }) }

func (c *browserMCPConn) close() {
	c.end()
	close(c.returned)
}

func (c *browserMCPConn) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// send queues one park line without waiting; it never blocks a park's end on stdout.
func (c *browserMCPConn) send(message any) {
	encoded, err := json.Marshal(message)
	if err != nil {
		return
	}
	c.mu.Lock()
	queued := len(c.lines) < browserMCPConnMaxLines
	if queued {
		c.lines = append(c.lines, append(encoded, '\n'))
	}
	c.mu.Unlock()
	if queued {
		c.signal()
	}
}

// flush writes the queued park lines, then the late replies, in queue order,
// and reports the calls still unanswered; the count is read with the
// queues, because a reply is queued in the same hold that uncounts it.
func (c *browserMCPConn) flush(write func(any) error) (pending int, err error) {
	c.mu.Lock()
	lines, replies, pending := c.lines, c.replies, c.pending
	c.lines, c.replies = nil, nil
	c.mu.Unlock()
	for _, line := range lines {
		if err := write(json.RawMessage(bytes.TrimSuffix(line, []byte("\n")))); err != nil {
			return pending, err
		}
	}
	for _, reply := range replies {
		if err := write(reply); err != nil {
			return pending, err
		}
	}
	return pending, nil
}

// At stop, settle answers even a stuck worker, so drain waits only for reply bookkeeping.
func (c *browserMCPConn) drain(write func(any) error) error {
	for {
		pending, err := c.flush(write)
		if err != nil || pending == 0 {
			return err
		}
		<-c.wake
	}
}
