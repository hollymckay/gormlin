package main

// browser_mcp_gate_stdio_test.go covers stdio exchange fixtures.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

// errStdioBound is the stdio fixture's own failure when a step makes no progress within its 5 s bound.
var errStdioBound = errors.New("stdio fixture: no progress within 5 s")

// stdioExchange writes request to serve's stdin, returns the first reply
// line, then closes stdin and requires serve to return nil. Stdin stays open
// until the reply; the write, the reply and the teardown are each bounded at
// 5 s, and on any return every pipe end is closed, serve's context is
// cancelled and the workers are joined within 5 s, so a silent peer cannot
// park the fixture.
func stdioExchange(serve func(context.Context, io.Reader, io.Writer) error, request string) (reply string, err error) {
	ctx, cancel := context.WithCancel(context.Background())
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	var workers sync.WaitGroup
	defer func() {
		cancel()
		for _, end := range []io.Closer{stdinW, stdinR, stdoutW, stdoutR} {
			_ = end.Close()
		}
		joined := make(chan struct{})
		go func() { workers.Wait(); close(joined) }()
		select {
		case <-joined:
		case <-time.After(5 * time.Second):
			err = errors.Join(err, fmt.Errorf("%w: workers did not exit after the pipes closed", errStdioBound))
		}
	}()
	served, replies, written := make(chan error, 1), make(chan string, 1), make(chan error, 1)
	workers.Add(3)
	go func() {
		defer workers.Done()
		served <- serve(ctx, stdinR, stdoutW)
		_ = stdoutW.Close()
	}()
	go func() {
		defer workers.Done()
		line, _ := bufio.NewReader(io.LimitReader(stdoutR, 1<<20)).ReadString('\n')
		replies <- line
		_, _ = io.Copy(io.Discard, stdoutR)
	}()
	go func() {
		defer workers.Done()
		_, err := io.WriteString(stdinW, request)
		written <- err
	}()
	select {
	case err := <-written:
		if err != nil {
			return "", fmt.Errorf("request write: %w", err)
		}
	case <-time.After(5 * time.Second):
		return "", fmt.Errorf("%w: the request write", errStdioBound)
	}
	select {
	case reply = <-replies:
	case <-time.After(5 * time.Second):
		return "", fmt.Errorf("%w: the reply", errStdioBound)
	}
	_ = stdinW.Close()
	select {
	case err := <-served:
		if err != nil {
			return reply, fmt.Errorf("serve returned %w at the end of input, want nil", err)
		}
	case <-time.After(5 * time.Second):
		return reply, fmt.Errorf("%w: serve's return at the end of input", errStdioBound)
	}
	return reply, nil
}

// call runs one browser call with args through c's server, bounded at 5 s, and returns its one text and whether it is an MCP error.
func (c *fakeMCPClient) call(t *testing.T, args map[string]any) (string, bool) {
	t.Helper()
	if c.tab == "" {
		text, failed := c.raw(t, map[string]any{"action": "new_tab"})
		if failed {
			return text, true
		}
		c.tab = tabFromReply(t, text)
	}
	args["tab_id"] = c.tab
	return c.raw(t, args)
}

func (c *fakeMCPClient) raw(t *testing.T, args map[string]any) (string, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	arguments, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	result := c.server.dispatch(ctx, arguments, false)
	if len(result.Content) != 1 {
		t.Fatalf("%s answered %d content items, want 1", args["action"], len(result.Content))
	}
	return result.Content[0].Text, result.IsError
}

// evaluations is how many evaluates, the fake page's one native mutation, reached c's page.
func (c *fakeHeadlessCreation) evaluations() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.calls)
}

// operatorRefusal reports whether text is the family's denial with the gate's operator-control cause.
func operatorRefusal(text string) bool {
	return strings.Contains(text, "ERR-TOOL-DENIED") && strings.Contains(text, errBrowserMCPOperator.Error())
}
