//go:build linux

package main

// browser_mcp_service_lifecycle_test.go covers service exit and relay behavior.

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// Class 6: no offered action, refusal or log line carries the sealed cookie, the key or the store's path, and there is no page script.
func TestBrowserMCPProfileWaysOut(t *testing.T) {
	f := newProfileFixture(t)
	s := newServiceRun(t)
	f.profiles = s.state
	t.Setenv(browserMCPStateEnv, s.state)
	t.Setenv(browserMCPCredentialsEnv, s.creds)
	b, err := browserMCPServiceBinding("alpha", nil)
	if err != nil {
		t.Fatal(err)
	}
	jar, err := b.open(b.root)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := jar.Save([]cef.SecureCookie{{Name: "sid", Value: "WAYS-ZQ", Domain: "example.test", Path: "/",
		Creation: now, Expires: now.Add(time.Hour)}}, now); err != nil {
		t.Fatal(err)
	}
	calls := []string{`{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n"}
	for i, arguments := range []string{
		`{"action":"evaluate","script":"document.cookie"}`,
		`{"action":"navigate","url":"https://example.test/"}`,
		`{"action":"navigate","url":"file:///nonexistent"}`,
		`{"action":"navigate","url":"javascript:document.cookie"}`,
		`{"action":"navigate","url":"data:text/html,x"}`,
		`{"action":"navigate","url":"view-source:https://example.test/"}`,
		`{"action":"read_page"}`, `{"action":"click_selector","selector":"a"}`,
		`{"action":"type_into_selector","selector":"a","text":"x"}`, `{"action":"select_option","selector":"a","option_value":"x"}`,
		`{"action":"scroll","direction":"down"}`, `{"action":"screenshot"}`, `{"action":"back"}`, `{"action":"forward"}`,
		`{"action":"reload"}`, `{"action":"stop"}`, `{"action":"close_tab"}`,
	} {
		calls = append(calls, profileCall(i+2, arguments))
	}
	replies, wire := f.serve(t, f.pool(t), b, calls...)
	list, _, _ := strings.Cut(wire, "\n")
	for _, line := range strings.Split(wire, "\n") {
		if strings.Contains(line, `"inputSchema"`) {
			list = line
		}
	}
	if strings.Contains(strings.ToLower(list), "evaluate") {
		t.Fatalf("a bound browser's tool list names evaluate: %s", list)
	}
	if r := replies[2]; !r.isError || !strings.Contains(r.text, `action "evaluate" is not available`) {
		t.Fatalf("evaluate on a bound page = %+v, want a registry refusal", r)
	}
	assertNoMark(t, "the wire", wire, "WAYS-ZQ", s.state)
	assertNoMark(t, "the log", f.logs.String(), "WAYS-ZQ")
}

// Class 6: a text root that holds, or lies in, the state or credentials folder is refused, through links too.
func TestBrowserMCPProfileTextRoot(t *testing.T) {
	s := newServiceRun(t)
	t.Setenv(browserMCPStateEnv, s.state)
	t.Setenv(browserMCPCredentialsEnv, s.creds)
	inside, apart, alias := filepath.Join(s.state, "text"), filepath.Join(s.dir, "text"), filepath.Join(s.dir, "alias")
	for _, d := range []string{inside, apart} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(s.creds, alias); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{apart: true, s.dir: false, s.state: false, inside: false, s.creds: false, alias: false} {
		root, err := os.OpenRoot(path)
		if err != nil {
			t.Fatal(err)
		}
		_, err = browserMCPServiceBinding("alpha", root)
		root.Close()
		if (err == nil) != want {
			t.Fatalf("text root %s: %v, want accepted %v", path, err, want)
		}
	}
}

// Class 4: the relay delivers a reply sent after the end of its input, and says in one line that it was not accepted.
func TestBrowserMCPProfileRelay(t *testing.T) {
	dir, err := os.MkdirTemp("", "relay")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s")
	var out, errs bytes.Buffer
	if code := browserMCPConnect(path, strings.NewReader(""), &out, &errs); code == exitOK || strings.Count(errs.String(), "\n") != 1 {
		t.Fatalf("no socket: exit %d, stderr %q", code, errs.String())
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	got := make(chan string, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		raw, err := io.ReadAll(io.LimitReader(conn, 1<<10))
		if err == nil { // the end of input arrived
			_, _ = io.WriteString(conn, "late reply\n")
		}
		got <- string(raw)
	}()
	out.Reset()
	if code := browserMCPConnect(path, strings.NewReader("request\n"), &out, &errs); code != exitOK || out.String() != "late reply\n" {
		t.Fatalf("relay: exit %d, out %q", code, out.String())
	}
	if raw := <-got; raw != "request\n" {
		t.Fatalf("the service read %q", raw)
	}
}

// Class 6: the wiring's row is the second line behind the face's own navigation policy, and refuses loopback and the home network.
func TestBrowserMCPWiringDeniesPrivate(t *testing.T) {
	wiring := browserMCPWiring(slog.New(slog.DiscardHandler))
	ctx := tools.WithOrigin(context.Background(), tools.Origin{Kind: browserMCPIdentity, ID: browserMCPIdentity})
	// Every address is a number, so no name is looked up, and the check sends nothing.
	for _, address := range []string{"http://127.0.0.1", "http://192.168.1.1", "http://[::1]"} {
		if err := wiring.checkAgentDestination(ctx, address); err == nil || egressErrorCode(err) != "egress_denied" {
			t.Errorf("%s: %v, want a policy refusal", address, err)
		}
	}
	if err := wiring.checkAgentDestination(ctx, "http://93.184.216.34"); err != nil {
		t.Errorf("a public address is refused: %v", err)
	}
}

// Class 6: an order that is no usage, or names an ending many sites share, is
// refused before the key is opened or the store is touched.
func TestBrowserMCPProfileForgetEarly(t *testing.T) {
	s := newServiceRun(t)
	t.Setenv(browserMCPStateEnv, s.state)
	t.Setenv(browserMCPCredentialsEnv, s.creds)
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if _, err := unix.InotifyAddWatch(fd, filepath.Join(s.creds, browserMCPKeyName), unix.IN_OPEN); err != nil {
		t.Fatal(err)
	}
	// The kernel queues an open's event before the open returns, so an empty queue means no open.
	opened := func() bool {
		var buf [4096]byte
		n, _ := unix.Read(fd, buf[:])
		return n > 0
	}
	for _, tc := range []struct {
		site, extra, want string
		opens             bool
	}{
		{site: "all", extra: "--no-window", want: "usage"},
		{site: "https://one.test/", want: "usage"},
		{site: "co.uk", want: "an ending that many sites share; name one site"},
		{site: "COM", want: "an ending that many sites share; name one site"},
		{site: "github.io", want: "an ending that many sites share; name one site"},
		{site: "one.test", want: "missing or is not private", opens: true},
		{site: "localhost", want: "missing or is not private", opens: true},
		{site: "home", want: "missing or is not private", opens: true},
		{site: "192.168.1.1", want: "missing or is not private", opens: true},
		{site: "all", want: "missing or is not private", opens: true},
	} {
		args := []string{"--browser-mcp-profile=alpha", "--browser-mcp-forget=" + tc.site}
		if tc.extra != "" {
			args = append(args, tc.extra)
		}
		var out bytes.Buffer
		code := browserMCPForget(args, &out, &out)
		if got := opened(); code == exitOK || !strings.Contains(out.String(), tc.want) || got != tc.opens {
			t.Errorf("%v: exit %d, %q, key opened %v; want %q and %v", args, code, out.String(), got, tc.want, tc.opens)
		}
	}
	if entries, err := os.ReadDir(s.state); err != nil || len(entries) != 0 {
		t.Errorf("a refused order left %v in the state folder (%v)", entries, err)
	}
}
