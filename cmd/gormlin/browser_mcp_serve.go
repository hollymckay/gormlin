package main

// browser_mcp_serve.go covers stdio service and output.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

// serve reads one JSON-RPC object per line and writes one line per response,
// matching out-of-order replies by ID. It returns nil at a clean end of input and when the
// run's context ends, and the read or write error otherwise. Once the input or
// the context has ended it is stopping: pending replies drain in both cases.
// At end of input, requests already read are still
// started for browserMCPSettleTimeout, the call in flight when that passes is
// answered as unsettled, and a request still queued then is an error. The end
// of input is also the client's disconnect: a browser call in flight is
// cancelled and one still queued is answered with the closed session's
// refusal, so neither acts on the page. No wait here depends on the reader or
// on stdout being drained. A parked takeover call does not hold the loop: its
// lines and its late reply are written here, between requests, and the end of
// input waits for its reply until stop. The client's replies and its
// cancellation of a queued, dispatching or parked call are handled on the
// reader as they arrive, so a stalled stdout write never lets a cancelled call
// park or keeps a park or its ticket alive.
func (s *browserMCPServer) serve(ctx context.Context, in io.Reader, out io.Writer) error {
	conn := newBrowserMCPConn()
	conn.tracker = s.takeover
	if conn.tracker == nil {
		conn.tracker = &browserMCPTakeover{}
	}
	// close runs first, so a track on the still-running reader either registers before forget or sees returned and registers nothing.
	defer conn.tracker.forget(conn)
	defer conn.close()
	ctx = context.WithValue(ctx, browserMCPConnKey{}, conn)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	control := func(line []byte) bool { return s.control(conn, line) }
	track := func(line []byte) *browserMCPCallSlot { return conn.tracker.track(conn, line) }
	input := readBrowserMCPInput(in, control, track, func() {
		conn.end()
		if s.disconnect != nil {
			s.disconnect()
		}
	})
	stopping, stop, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var writeDeadline time.Time
	defer close(returned)
	go func() {
		select {
		case <-ctx.Done():
		case <-input.ended:
		case <-returned:
			return
		}
		writeDeadline = time.Now().Add(2 * browserMCPSettleTimeout)
		close(stopping)
		timer := time.NewTimer(browserMCPSettleTimeout)
		defer timer.Stop()
		select {
		case <-timer.C:
			close(stop)
		case <-returned:
		}
	}()
	write := func(response any) error {
		encoded, err := json.Marshal(response)
		if err != nil {
			return fmt.Errorf("browser MCP: encode response: %w", err)
		}
		return browserMCPWrite(stopping, &writeDeadline, out, append(encoded, '\n'))
	}
	err := s.serveLines(ctx, conn, input, stop, write)
	if ctx.Err() != nil && errors.Is(err, errBrowserMCPWriteTimeout) {
		return nil
	}
	return err
}

func (s *browserMCPServer) serveLines(ctx context.Context, conn *browserMCPConn, input *browserMCPInput, stop <-chan struct{}, write func(any) error) error {
	for {
		if ctx.Err() != nil {
			return conn.drain(write)
		}
		if _, err := conn.flush(write); err != nil {
			return err
		}
		queued, ok, left := input.take()
		if !ok {
			select {
			case <-ctx.Done():
				return conn.drain(write)
			case <-input.ready:
				continue
			case <-conn.wake:
				continue
			case <-input.ended: // the reader has exited, so this take sees every line it queued
				if queued, ok, left = input.take(); !ok {
					if err := conn.drain(write); err != nil {
						return err
					}
					return input.readErr()
				}
			}
		}
		select {
		case <-stop:
			return fmt.Errorf("browser MCP: %d queued request lines were not run: the server stops %s after the end of input", left+1, browserMCPSettleTimeout)
		default:
		}
		response := s.handle(ctx, stop, queued.line, queued.call)
		if response == nil {
			continue
		}
		conn.tracker.release(queued.call)
		if err := write(response); err != nil {
			return err
		}
	}
}

// control handles, on the reader, a client's reply and a cancellation of a
// call on conn, and reports the line consumed; a reply gets no reply and one
// for no live park is stale. A cancellation that names no call read before it
// is queued as a notification and binds to nothing, so a later call that reuses
// the ID is not cancelled.
func (s *browserMCPServer) control(conn *browserMCPConn, line []byte) bool {
	var request browserMCPRequest
	if json.Unmarshal(line, &request) != nil || request.JSONRPC != "2.0" {
		return false
	}
	switch {
	case request.Method == nil && len(request.ID) != 0 && (request.Result != nil || request.Error != nil):
		s.takeover.reply(request.ID, request.Result, request.Error != nil)
		return true
	case request.Method != nil && *request.Method == "notifications/cancelled" && len(request.ID) == 0:
		return conn.tracker.cancelled(conn, request.Params)
	}
	return false
}

var errBrowserMCPWriteTimeout = fmt.Errorf("browser MCP: write stdout: the response was not accepted within %s of the end of input", browserMCPSettleTimeout)

// Stopping writes share one budget so a slow reader cannot renew it per reply.
func browserMCPWrite(stopping <-chan struct{}, deadline *time.Time, out io.Writer, line []byte) error {
	done := make(chan error, 1)
	go func() {
		_, err := out.Write(line)
		done <- err
	}()
	written := func(err error) error {
		if err != nil {
			return fmt.Errorf("browser MCP: write stdout: %w", err)
		}
		return nil
	}
	select {
	case err := <-done:
		return written(err)
	case <-stopping:
	}
	timer := time.NewTimer(min(browserMCPSettleTimeout, time.Until(*deadline)))
	defer timer.Stop()
	select {
	case err := <-done:
		return written(err)
	case <-timer.C:
		return errBrowserMCPWriteTimeout
	}
}
