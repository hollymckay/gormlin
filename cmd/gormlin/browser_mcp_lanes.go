package main

import (
	"context"
	"encoding/json"

	"github.com/jeffpierce/gormlin/internal/tools/browser"
)

// Separate fields keep arbitrary tab input from selecting the opening or image queue.
type browserMCPLaneKey struct {
	tab   string
	open  bool
	image bool
	close bool
}

type browserMCPLane struct {
	count int
	tail  chan struct{}
}

func browserMCPCallTab(arguments json.RawMessage) string {
	var args map[string]json.RawMessage
	var tab string
	if json.Unmarshal(arguments, &args) == nil {
		_ = json.Unmarshal(args["tab_id"], &tab)
	}
	return tab
}

// The reader reserves a predecessor before taking another line; only the worker waits for it.
func (s *browserMCPServer) browserCall(ctx context.Context, stop <-chan struct{}, id, arguments json.RawMessage, slot *browserMCPCallSlot, image bool) {
	conn := browserMCPConnFrom(ctx)
	if slot == nil {
		slot = &browserMCPCallSlot{id: id, conn: conn, parked: make(chan struct{})}
	}
	key := browserMCPLaneKey{image: image}
	if !image {
		action := browserMCPAction(arguments)
		if action == "new_tab" {
			key.open = true
		} else {
			key.close = action == "close_tab"
			key.tab = browserMCPCallTab(arguments)
		}
	}
	reply := func(result browserMCPCallResult) {
		conn.replies = append(conn.replies, &browserMCPResponse{JSONRPC: "2.0", ID: id, Result: result})
	}
	var previous, next chan struct{}
	conn.mu.Lock()
	lane := conn.lanes[key]
	var refusal string
	switch {
	case lane != nil && lane.count >= 4:
		switch {
		case key.open:
			refusal = "this browser already has 4 tab openings running or waiting; retry after one answers"
		case key.image:
			refusal = "this browser already has 4 image requests running or waiting; retry after one answers"
		case key.close:
			refusal = "this tab already has 4 close_tab calls running; retry after one answers"
		default:
			refusal = "this tab already has 4 calls running or waiting; retry after one answers"
		}
	case key.close && conn.closing >= 32:
		refusal = "this browser already has 32 close_tab calls running; retry after one answers"
	case !key.close && conn.pending-conn.closing >= 32:
		refusal = "this browser already has 32 calls running or waiting; retry after one answers"
	}
	if refusal != "" {
		reply(browserMCPText(refusal, true))
		conn.mu.Unlock()
		conn.tracker.release(slot)
		conn.signal()
		return
	}
	conn.pending++
	if lane == nil {
		if conn.lanes == nil {
			conn.lanes = make(map[browserMCPLaneKey]*browserMCPLane)
		}
		lane = &browserMCPLane{}
		conn.lanes[key] = lane
	}
	lane.count++
	if key.close {
		conn.closing++
	} else {
		previous, next = lane.tail, make(chan struct{})
		lane.tail = next
	}
	conn.mu.Unlock()

	go func() {
		if previous != nil {
			<-previous
		}
		run := func(ctx context.Context) browserMCPCallResult {
			conn.tracker.mu.Lock()
			cancelled := slot.cancelled
			conn.tracker.mu.Unlock()
			if cancelled {
				if !image && browserMCPAction(arguments) == "request_takeover" {
					return browserMCPText(browser.TakeoverRequired, true)
				}
				return browserMCPText(context.Canceled.Error(), true)
			}
			if image {
				return s.generateImage(ctx, arguments)
			}
			return s.call(ctx, arguments)
		}
		done := make(chan browserMCPCallResult, 1)
		go func() {
			done <- s.settle(context.WithValue(ctx, browserMCPCallSlotKey{}, slot), stop, run)
		}()
		var result browserMCPCallResult
		parked := false
		select {
		case result = <-done:
		case <-slot.parked:
			parked = true
		}
		conn.tracker.release(slot)
		conn.mu.Lock()
		lane.count--
		if lane.count == 0 {
			delete(conn.lanes, key)
		}
		if next != nil {
			close(next)
		}
		if parked {
			conn.mu.Unlock()
			result = <-done
			conn.mu.Lock()
		}
		conn.pending--
		if key.close {
			conn.closing--
		}
		select {
		case <-conn.returned:
		default:
			reply(result)
		}
		conn.mu.Unlock()
		conn.signal()
	}()
}
