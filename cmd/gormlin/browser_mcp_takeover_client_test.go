//go:build unix

package main

// browser_mcp_takeover_client_test.go covers takeover client fixtures.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// takeoverMCPHeld blocks every write while armed, so a test can stall stdout; entered gets the line a write blocks on.
type takeoverMCPHeld struct {
	w       io.Writer
	hold    atomic.Pointer[chan struct{}]
	entered chan []byte
}

func (h *takeoverMCPHeld) Write(p []byte) (int, error) {
	if c := h.hold.Load(); c != nil {
		select {
		case h.entered <- append([]byte(nil), p...):
		default:
		}
		<-*c
	}
	return h.w.Write(p)
}

type takeoverMCPClient struct {
	in     *io.PipeWriter
	out    *takeoverMCPHeld
	lines  chan []byte
	served chan error
	mu     sync.Mutex
	seen   [][]byte
}

type takeoverMCPWire struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
}

type takeoverMCPResult struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	IsError bool `json:"isError"`
}

// connect serves s on paired pipes; cleanup closes the input and waits for serve to return.
func (s *takeoverMCPSession) connect(t *testing.T) *takeoverMCPClient {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := &takeoverMCPClient{in: inW, out: &takeoverMCPHeld{w: outW, entered: make(chan []byte, 1)}, lines: make(chan []byte, 256), served: make(chan error, 1)}
	go func() {
		err := s.server.serve(context.Background(), inR, c.out)
		_ = outW.Close()
		c.served <- err
	}()
	go func() {
		scanner := bufio.NewScanner(outR)
		scanner.Buffer(make([]byte, 0, 64<<10), browserMCPMaxLine)
		for scanner.Scan() {
			c.lines <- append([]byte(nil), scanner.Bytes()...)
		}
		close(c.lines)
	}()
	t.Cleanup(func() {
		if release := c.out.hold.Swap(nil); release != nil {
			close(*release)
		}
		_ = inW.Close()
		select {
		case <-c.served:
		case <-time.After(10 * time.Second):
			t.Error("serve did not return within 10 s of the end of input")
		}
	})
	return c
}

// stalled returns the line the next held write blocks on.
func (c *takeoverMCPClient) stalled(t *testing.T) []byte {
	t.Helper()
	select {
	case line := <-c.out.entered:
		return line
	case <-time.After(5 * time.Second):
		t.Fatal("the server did not start writing within 5 s")
		return nil
	}
}

func (c *takeoverMCPClient) send(t *testing.T, line string) {
	t.Helper()
	if _, err := io.WriteString(c.in, line+"\n"); err != nil {
		t.Fatalf("send: %v", err)
	}
}

func (c *takeoverMCPClient) next(t *testing.T) takeoverMCPWire {
	t.Helper()
	select {
	case line, ok := <-c.lines:
		if !ok {
			t.Fatal("the server closed stdout")
		}
		c.mu.Lock()
		c.seen = append(c.seen, line)
		c.mu.Unlock()
		var msg takeoverMCPWire
		if err := json.Unmarshal(line, &msg); err != nil {
			t.Fatalf("a line of %d bytes is not JSON-RPC: %v", len(line), err)
		}
		return msg
	case <-time.After(5 * time.Second):
		t.Fatal("no line from the server within 5 s")
		return takeoverMCPWire{}
	}
}

func (c *takeoverMCPClient) initialize(t *testing.T, protocol, capabilities string) {
	t.Helper()
	c.send(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":"init","method":"initialize","params":{"protocolVersion":%q,"capabilities":%s}}`, protocol, capabilities))
	reply := c.reply(t, `"init"`)
	var result struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if err := json.Unmarshal(reply.Result, &result); err != nil || result.ProtocolVersion != protocol {
		t.Fatalf("initialize negotiated %q (%v), want %q", result.ProtocolVersion, err, protocol)
	}
}

// reply reads the next line and requires it to be the reply to id, so nothing else was written before it.
func (c *takeoverMCPClient) reply(t *testing.T, id string) takeoverMCPWire {
	t.Helper()
	msg := c.next(t)
	if msg.Method != "" || string(msg.ID) != id {
		t.Fatalf("next line is method %q id %s, want the reply to %s", msg.Method, msg.ID, id)
	}
	return msg
}

// call sends a browser tools/call; id is a number or a raw JSON string, written as given.
func (c *takeoverMCPClient) call(t *testing.T, id any, arguments string) {
	t.Helper()
	c.send(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":%v,"method":"tools/call","params":{"name":"browser","arguments":%s}}`, id, arguments))
}

func (c *takeoverMCPClient) result(t *testing.T, id any) takeoverMCPResult {
	t.Helper()
	reply := c.reply(t, fmt.Sprint(id))
	var result takeoverMCPResult
	if err := json.Unmarshal(reply.Result, &result); err != nil {
		t.Fatalf("reply %v: %v", id, err)
	}
	return result
}

// shape describes a result by its fields and sizes, never its text, so a failure prints no URL, ticket or credential.
func (r takeoverMCPResult) shape() string {
	sizes := make([]string, len(r.Content))
	for i, item := range r.Content {
		sizes[i] = fmt.Sprintf("%s/%dB", item.Type, len(item.Text))
	}
	return fmt.Sprintf("isError=%v items=%v", r.IsError, sizes)
}

// ping proves no line is queued ahead of it: the next line read is its reply.
func (c *takeoverMCPClient) ping(t *testing.T, id int) {
	t.Helper()
	c.send(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/list"}`, id))
	c.reply(t, fmt.Sprint(id))
}

func requireTakeoverRequired(t *testing.T, result takeoverMCPResult) {
	t.Helper()
	if len(result.Content) != 1 || result.Content[0].Type != "text" || result.Content[0].Text != "takeover_required" || !result.IsError {
		t.Fatalf("result %s, want one text item exactly takeover_required", result.shape())
	}
}

func requireRefusal(t *testing.T, result takeoverMCPResult, want string) {
	t.Helper()
	if len(result.Content) != 1 || !result.IsError || !strings.Contains(result.Content[0].Text, want) {
		t.Fatalf("result %s, want a refusal containing %q", result.shape(), want)
	}
}
