//go:build unix

package main

// browser_mcp_profile_connection_test.go covers profile client fixtures.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

// profileReply is one tools/call answer as the client reads it.
type profileReply struct {
	text    string
	isError bool
}

func profileInit(id int, params string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"initialize","params":%s}`+"\n", id, params)
}

func profileCall(id int, arguments string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"browser","arguments":%s}}`+"\n", id, arguments)
}

func profileReplies(t *testing.T, out string) map[int]profileReply {
	t.Helper()
	replies := map[int]profileReply{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		var reply struct {
			ID     int `json:"id"`
			Result *struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
				IsError bool `json:"isError"`
			} `json:"result"`
		}
		if line == "" || json.Unmarshal([]byte(line), &reply) != nil || reply.Result == nil {
			continue
		}
		var texts []string
		for _, c := range reply.Result.Content {
			texts = append(texts, c.Text)
		}
		replies[reply.ID] = profileReply{text: strings.Join(texts, "\n"), isError: reply.Result.IsError}
	}
	return replies
}

// run is one --browser-mcp connection through runBrowserMCP, whose trusted
// compose hands it pool and binding: whether the session's retirement was
// confirmed, the server log, and the run's error. It may run off the test goroutine.
func (f *profileFixture) run(pool *headlessBrowsers, binding *browserMCPProfileBinding, in io.Reader, out io.Writer) (bool, *lockedBuffer, error) {
	log, logs := testBootLog()
	compose := func(headlessHost, string, *slog.Logger) (browserMCPWorker, error) {
		return browserMCPWorker{workers: pool, store: pool.objects, profile: binding}, nil
	}
	browser := headlessBrowser{start: func(context.Context, cef.Options) (headlessHost, error) { return imageFakeHost{}, nil }}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	retired := false
	err := runBrowserMCP(ctx, browser, f.data, in, out, log, compose, func() { retired = true })
	return retired, logs, err
}

// profileConn is one open connection: stdin stays open until close, because its end is the client's disconnect.
type profileConn struct {
	tab   string
	in    *io.PipeWriter
	lines chan string
	wire  strings.Builder
	done  chan struct{}
	ok    bool
	logs  *lockedBuffer
	err   error
}

func (f *profileFixture) open(t *testing.T, pool *headlessBrowsers, binding *browserMCPProfileBinding) *profileConn {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := &profileConn{in: inW, lines: make(chan string, 16), done: make(chan struct{})}
	t.Cleanup(func() { inW.Close() })
	go func() {
		scanner := bufio.NewScanner(outR)
		scanner.Buffer(make([]byte, 0, 64<<10), browserMCPMaxLine)
		for scanner.Scan() {
			c.lines <- scanner.Text()
		}
		close(c.lines)
	}()
	go func() {
		defer close(c.done)
		c.ok, c.logs, c.err = f.run(pool, binding, inR, outW)
		outW.Close()
	}()
	return c
}

// send writes one request and returns its one reply line, bounded at 5 s.
func (c *profileConn) send(t *testing.T, request string) string {
	t.Helper()
	if strings.Contains(request, `"method":"tools/call"`) {
		if c.tab == "" {
			var r struct{ ID int }
			if err := json.Unmarshal([]byte(request), &r); err != nil {
				t.Fatal(err)
			}
			line := c.exchange(t, profileCall(r.ID, `{"action":"new_tab"}`))
			reply := profileReplies(t, line)[r.ID]
			if reply.isError {
				c.wire.WriteString(line + "\n")
				return line
			}
			c.tab = tabFromReply(t, reply.text)
		}
		request = strings.Replace(request, `"arguments":{`, `"arguments":{"tab_id":"`+c.tab+`",`, 1)
	}
	line := c.exchange(t, request)
	c.wire.WriteString(line + "\n")
	return line
}

func (c *profileConn) exchange(t *testing.T, request string) string {
	t.Helper()
	if _, err := io.WriteString(c.in, request); err != nil {
		t.Fatal(err)
	}
	select {
	case line, ok := <-c.lines:
		if !ok {
			t.Fatal("the connection ended before answering")
		}
		return line
	case <-time.After(5 * time.Second):
		t.Fatal("no reply within 5 s")
	}
	return ""
}

// close ends stdin, the client's disconnect, and waits for the run, bounded at 15 s.
func (f *profileFixture) close(t *testing.T, c *profileConn) {
	t.Helper()
	c.in.Close()
	select {
	case <-c.done:
	case <-time.After(15 * time.Second):
		t.Fatal("the run did not return within 15 s of the disconnect")
	}
	if c.err != nil || !c.ok {
		t.Fatalf("runBrowserMCP = %v with retirement confirmed %v, want nil and true", c.err, c.ok)
	}
	f.logs = c.logs
}

// serve runs one connection over requests, each answered before the next is sent, then disconnects.
func (f *profileFixture) serve(t *testing.T, pool *headlessBrowsers, binding *browserMCPProfileBinding, requests ...string) (map[int]profileReply, string) {
	t.Helper()
	c := f.open(t, pool, binding)
	for _, r := range requests {
		c.send(t, r)
	}
	f.close(t, c)
	return profileReplies(t, c.wire.String()), c.wire.String()
}

// assertNoStore fails when the wire or the log carries the store's path, key reference or sealed file names, or the log a cookie value.
func (f *profileFixture) assertNoStore(t *testing.T, wire string, values ...string) {
	t.Helper()
	for _, leak := range []string{f.profiles, "gormsec1", ".sealed", "cookies.key"} {
		if strings.Contains(wire, leak) || strings.Contains(f.logs.String(), leak) {
			t.Fatalf("the wire or the server log carries store detail %q", leak)
		}
	}
	for _, v := range values {
		if strings.Contains(f.logs.String(), v) {
			t.Fatalf("the server log carries cookie value %q", v)
		}
	}
}
