//go:build unix

package main

// browser_takeover_boundary_test.go covers listener boundaries.

import (
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A web page or rebinding name cannot reach takeover admission, and
// the listener never serves with a credential file anyone else could read.
func TestBrowserTakeoverBoundary(t *testing.T) {
	l, _ := startTestTakeover(t)
	host, port, err := net.SplitHostPort(l.addr())
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() || port == "0" {
		t.Fatalf("bound %q, want a literal loopback address with a port", l.addr())
	}
	dir := t.TempDir()
	good := writeTakeoverCredential(t, dir, takeoverTestCredential, 0o600)
	for _, addr := range []string{"0.0.0.0:0", "[::]:0", ":0", "localhost:0"} {
		if bad, err := startTakeoverListener(takeoverConfig{addr: addr, credentialPath: good}); err == nil {
			bad.close()
			t.Fatalf("bind %q served", addr)
		} else {
			takeoverRefusedWith(t, err, takeoverBindNotLoopback)
		}
	}

	p := beginTestPark(t, l)
	ticket := mintTestTicket(t, l, p)
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
	post := func(hostHeader string, origins []string) (int, string) {
		t.Helper()
		url := "http://" + l.addr() + "/admit?session=ses-a&tab=tab-1&ticket=" + ticket
		req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(takeoverTestCredential))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = hostHeader
		if origins != nil {
			req.Header["Origin"] = origins
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return resp.StatusCode, string(body)
	}
	origin := l.expectedOrigin
	for _, c := range []struct {
		name, host, cause string
		origins           []string
	}{
		{"foreign host", "rebind.example:80", takeoverHostMismatch, []string{origin}},
		{"missing origin", l.expectedHost, takeoverOriginMissing, nil},
		{"foreign origin", l.expectedHost, takeoverOriginForeign, []string{"http://evil.example"}},
		{"null origin", l.expectedHost, takeoverOriginNull, []string{"null"}},
		{"two origins", l.expectedHost, takeoverOriginAmbiguous, []string{origin, origin}},
		{"listed origins", l.expectedHost, takeoverOriginAmbiguous, []string{origin + ", " + origin}},
	} {
		status, body := post(c.host, c.origins)
		if status != http.StatusForbidden || !strings.Contains(body, c.cause) {
			t.Fatalf("%s: status %d body %q, want 403 %s", c.name, status, body, c.cause)
		}
		if strings.Contains(body, ticket) || strings.Contains(body, takeoverTestCredential) {
			t.Fatalf("%s: refusal discloses a secret: %q", c.name, body)
		}
		if s := l.stats(); s.charged != 0 || s.comparisons != 0 || s.tickets != 1 {
			t.Fatalf("%s: header refusal touched authentication state: %+v", c.name, s)
		}
	}
	if status, body := post(l.expectedHost, []string{origin}); status != http.StatusNoContent {
		t.Fatalf("valid Host and Origin: status %d body %q, want 204", status, body)
	}
	if s := l.stats(); s.comparisons != 1 || s.tickets != 0 || s.viewer {
		t.Fatalf("after admission: %+v, want one comparison, ticket consumed, slot released", s)
	}

	start := func(path string) error {
		t.Helper()
		out := make(chan error, 1)
		go func() {
			bad, err := startTakeoverListener(takeoverConfig{addr: "127.0.0.1:0", credentialPath: path})
			if err == nil {
				bad.close()
			}
			out <- err
		}()
		select {
		case err := <-out:
			return err
		case <-time.After(5 * time.Second):
			t.Fatalf("start with %s did not return within 5 s", filepath.Base(path))
			return nil
		}
	}
	for _, mode := range []os.FileMode{0o644, 0o640, 0o400, 0o700, 0o601, 0o600 | os.ModeSetuid} {
		sub := t.TempDir()
		path := writeTakeoverCredential(t, sub, takeoverTestCredential, 0o600)
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		takeoverRefusedWith(t, start(path), takeoverCredentialMode)
	}
	takeoverRefusedWith(t, start(filepath.Join(dir, "absent")), takeoverCredentialUnreadable)
	if os.Geteuid() != 0 {
		locked := t.TempDir()
		path := writeTakeoverCredential(t, locked, takeoverTestCredential, 0o600)
		if err := os.Chmod(locked, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
		takeoverRefusedWith(t, start(path), takeoverCredentialUnreadable)
	}
	takeoverRefusedWith(t, start(writeTakeoverCredential(t, t.TempDir(), "", 0o600)), takeoverCredentialEmpty)
	fifo := filepath.Join(t.TempDir(), "credential")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	takeoverRefusedWith(t, start(fifo), takeoverCredentialNotRegular)
	if err := start(good); err != nil {
		t.Fatalf("valid 0600 credential refused: %v", err)
	}
}
