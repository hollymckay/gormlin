//go:build linux

package mcpbound

// front_fixture_test.go covers engine process fixtures.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const (
	call    = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"browser"}}`
	refusal = "browser MCP: 3 headless browsers are already live on this machine (the bound is 3); none was stopped for this request; retry after one ends"
	restart = "browser restarted: the previous browser was shut down after 15 minutes idle; its pages, tabs and session state are gone"
	denied  = "browser MCP engine: refused: started without a slot from a browser MCP front; run gormlin --no-window --browser-mcp"
)

func fixture(path string) func(int) (string, error) {
	return func(uid int) (string, error) {
		if uid != os.Getuid() {
			return "", fmt.Errorf("wrong uid")
		}
		return path, nil
	}
}

func engine(home string) *exec.Cmd { return exec.Command(os.Args[0], "engine", home) }

func realAfter(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTimer(d)
	return t.C, func() { t.Stop() }
}

func TestMain(m *testing.M) {
	if len(os.Args) != 3 || (os.Args[1] != "engine" && os.Args[1] != "front") {
		os.Exit(m.Run())
	}
	home := os.Args[2]
	time.AfterFunc(10*time.Second, func() { os.Exit(7) })
	lookup := fixture(home)
	if os.Args[1] == "front" {
		f := Front{Home: lookup, Command: func() *exec.Cmd { return engine(home) }, Now: time.Now, After: realAfter}
		if f.Run(os.Stdin, os.Stdout) != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	end, err := Accept(lookup)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if os.WriteFile(filepath.Join(home, "started"), nil, 0600) != nil {
		os.Exit(3)
	}
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	lines := scan(os.Stdin, 1<<20, nil)
	defer end(true)
	for {
		select {
		case <-time.After(5 * time.Second):
			os.Exit(4)
		case <-term:
			if os.Getenv("PARK") == "yes" {
				fmt.Println(`{"jsonrpc":"2.0","method":"stopping"}`)
				select {
				case <-lines:
					os.Exit(5)
				case <-term:
				case <-time.After(5 * time.Second):
					os.Exit(6)
				}
			}
			return
		case ev, ok := <-lines:
			line := string(ev.line)
			if !ok {
				return
			}
			switch {
			case strings.Contains(line, `"wait"`):
				fmt.Println(`{"jsonrpc":"2.0","method":"ask","id":7}`)
			default:
				fmt.Printf(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"%d"}]}}`+"\n", os.Getpid())
			}
		}
	}
}

type clock struct {
	sec   atomic.Int64
	armed chan chan time.Time
	stop  chan time.Duration
	fire  chan time.Time
}

func (c *clock) now() time.Time { return time.Unix(1700000000+c.sec.Load(), 0) }

func (c *clock) after(d time.Duration) (<-chan time.Time, func()) {
	if d != 15*time.Minute {
		if c.stop != nil {
			c.stop <- d
			return c.fire, func() {}
		}
		return realAfter(d)
	}
	ch := make(chan time.Time)
	c.armed <- ch
	return ch, func() {}
}

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case x := <-ch:
		return x
	case <-time.After(5 * time.Second):
		t.Fatal("missing rendezvous")
	}
	panic("unreachable")
}

type client struct {
	t     *testing.T
	in    io.WriteCloser
	lines <-chan event
	done  chan error
	cmd   *exec.Cmd
}

func (c *client) send(line string) {
	c.t.Helper()
	done := make(chan error, 1)
	go func() { _, err := fmt.Fprintln(c.in, line); done <- err }()
	if receive(c.t, done) != nil {
		c.t.Fatal("front refused input")
	}
}

func (c *client) read() string {
	c.t.Helper()
	s := string(receive(c.t, c.lines).line)
	if s == "" {
		c.t.Fatal("front gave no reply")
	}
	return s
}

func (c *client) ask() string { c.t.Helper(); c.send(call); return c.read() }

func (c *client) close() {
	if c.in != nil {
		c.in.Close()
		c.in = nil
		if receive(c.t, c.done) != nil {
			c.t.Error("front failed")
		}
	}
}

func launch(t *testing.T, home, base string, k *clock, configure ...func(*Front)) *client {
	c := &client{t: t, done: make(chan error, 1)}
	var r io.Reader
	if base != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		t.Cleanup(cancel)
		cmd := exec.CommandContext(ctx, os.Args[0], "front", home)
		cmd.Env = append(os.Environ(), "HOME="+base, "XDG_CACHE_HOME="+base, "DATA_ROOT="+t.TempDir())
		c.cmd = cmd
		c.in, _ = cmd.StdinPipe()
		r, _ = cmd.StdoutPipe()
		if err := cmd.Start(); err != nil {
			t.Fatal("front start")
		}
		go func() { c.done <- cmd.Wait() }()
	} else {
		in, w := io.Pipe()
		rd, out := io.Pipe()
		r = rd
		c.in = w
		root := t.TempDir()
		f := Front{Home: fixture(home), Now: k.now, After: k.after, Command: func() *exec.Cmd {
			cmd := engine(home)
			cmd.Dir = root
			return cmd
		}}
		for _, setup := range configure {
			setup(&f)
		}
		go func() { c.done <- f.Run(in, out); out.Close(); in.Close() }()
	}
	c.lines = scan(r, 1<<20, nil)
	t.Cleanup(c.close)
	return c
}

type row struct {
	Owner  string
	PID    int `json:"engine_pid"`
	Age    int `json:"age_s"`
	Idle   int `json:"idle_s"`
	Count  int `json:"process_count"`
	RSS    int `json:"rss_bytes"`
	Reason string
	Clean  bool
}

func rows(t *testing.T, home string, k *clock) []row {
	t.Helper()
	var b bytes.Buffer
	if err := Status(fixture(home), k.now(), &b); err != nil {
		t.Fatal("status")
	}
	if bytes.Contains(b.Bytes(), []byte("token")) {
		t.Fatal("credential in status")
	}
	return decode(t, &b)
}

func decode(t *testing.T, r io.Reader) []row {
	var a []row
	d := json.NewDecoder(io.LimitReader(r, 1<<20))
	for d.More() {
		var v row
		if d.Decode(&v) != nil {
			t.Fatal("invalid record")
		}
		a = append(a, v)
	}
	return a
}

func exits(t *testing.T, h string) []row {
	f, err := os.Open(filepath.Join(h, ".cache/gormlin-browser-mcp/exits.log"))
	if err != nil {
		t.Fatal("missing exits")
	}
	defer f.Close()
	return decode(t, f)
}

type reply struct {
	Result struct {
		IsError bool
		Content []struct{ Text string }
	}
}

func pid(t *testing.T, s string) int {
	t.Helper()
	var v reply
	if json.Unmarshal([]byte(s), &v) != nil || len(v.Result.Content) == 0 {
		t.Fatal("missing result")
	}
	n, _ := strconv.Atoi(v.Result.Content[len(v.Result.Content)-1].Text)
	if n <= 0 {
		t.Fatal("no engine pid")
	}
	return n
}

func refused(s string) bool {
	var v reply
	return json.Unmarshal([]byte(s), &v) == nil && v.Result.IsError && len(v.Result.Content) == 1 && v.Result.Content[0].Text == refusal
}
