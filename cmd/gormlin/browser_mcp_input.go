package main

// browser_mcp_input.go covers queued input.

import (
	"bufio"
	"fmt"
	"io"
	"sync"
)

// browserMCPInput reads request lines ahead of the server into a queue bounded
// by browserMCPMaxPending bytes, so the reader never waits on the server and
// ended closes as soon as the input does, whatever is queued or in flight.
// The reader runs the ended function first, so the client's session is
// disconnected before the server can see that the input is over.
type browserMCPInput struct {
	mu      sync.Mutex
	pending []browserMCPQueued
	bytes   int
	err     error         // the read error or the overflow; set before ended closes
	ready   chan struct{} // holds one token while a line may be queued
	ended   chan struct{}
}

// browserMCPQueued is one queued request line and the tools/call slot track registered for it, nil for any other line.
type browserMCPQueued struct {
	line []byte
	call *browserMCPCallSlot
}

// control sees each line first and consumes the ones it handles, so they are
// never queued behind the request being answered; track registers a queued
// tools/call before serve can take it, so a later cancel on the reader finds it.
func readBrowserMCPInput(in io.Reader, control func(line []byte) bool, track func(line []byte) *browserMCPCallSlot, ended func()) *browserMCPInput {
	input := &browserMCPInput{ready: make(chan struct{}, 1), ended: make(chan struct{})}
	go func() {
		defer close(input.ended)
		defer ended()
		scanner := bufio.NewScanner(in)
		scanner.Buffer(make([]byte, 0, 64<<10), browserMCPMaxLine)
		for scanner.Scan() {
			line := append([]byte(nil), scanner.Bytes()...)
			if control(line) {
				continue
			}
			input.mu.Lock()
			if input.bytes+len(line)+1 > browserMCPMaxPending {
				input.err = fmt.Errorf("more than %d bytes of requests are queued behind the one being answered", browserMCPMaxPending)
				input.mu.Unlock()
				return
			}
			// track takes the park lock inside this hold; no path takes input.mu while it holds the park lock.
			queued := browserMCPQueued{line: line, call: track(line)}
			input.pending, input.bytes = append(input.pending, queued), input.bytes+len(line)+1
			input.mu.Unlock()
			select {
			case input.ready <- struct{}{}:
			default:
			}
		}
		input.mu.Lock()
		input.err = scanner.Err()
		input.mu.Unlock()
	}()
	return input
}

// take removes the oldest queued line and reports how many stay queued. The
// slot is cleared first: the queue's array outlives the reslice, and a slot
// left set would keep a line past the browserMCPMaxPending bytes counted.
func (i *browserMCPInput) take() (queued browserMCPQueued, ok bool, left int) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if len(i.pending) == 0 {
		return browserMCPQueued{}, false, 0
	}
	queued = i.pending[0]
	i.pending[0] = browserMCPQueued{}
	i.pending = i.pending[1:]
	i.bytes -= len(queued.line) + 1
	return queued, true, len(i.pending)
}

func (i *browserMCPInput) readErr() error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.err != nil {
		return fmt.Errorf("browser MCP: read stdin: %w", i.err)
	}
	return nil
}
