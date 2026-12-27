//go:build linux

package cef

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// webAuthnHelperNames numbers each fake helper's abstract name, so parallel packages and cases never share a listener.
var webAuthnHelperNames atomic.Int64

// webAuthnHelperPeer is one connection the fake helper accepted.
type webAuthnHelperPeer struct {
	conn *net.UnixConn
}

// packet reads one message within webAuthnWait; a closed or silent connection is none.
func (p *webAuthnHelperPeer) packet() ([]byte, bool) {
	buf := make([]byte, webAuthnHelperRequestMax+1)
	if p.conn.SetReadDeadline(time.Now().Add(webAuthnWait)) != nil {
		return nil, false
	}
	n, _, _, _, err := p.conn.ReadMsgUnix(buf, nil)
	if err != nil || n == 0 {
		return nil, false
	}
	return buf[:n], true
}

// closedUnsent reports whether the client closed within webAuthnWait without sending a byte more.
func (p *webAuthnHelperPeer) closedUnsent() bool {
	buf := make([]byte, 1)
	if p.conn.SetReadDeadline(time.Now().Add(webAuthnWait)) != nil {
		return false
	}
	n, _, _, _, err := p.conn.ReadMsgUnix(buf, nil)
	return n == 0 && !isTimeout(err)
}

func isTimeout(err error) bool {
	ne, ok := err.(net.Error)
	return ok && ne.Timeout()
}

// webAuthnHelperFake is a helper listener on a scratch abstract name run by the test's own uid; serve handles each connection on its own goroutine.
type webAuthnHelperFake struct {
	name     string
	ln       *net.UnixListener
	accepted atomic.Int64
	wg       sync.WaitGroup
}

func newWebAuthnHelperFake(t *testing.T, serve func(p *webAuthnHelperPeer)) *webAuthnHelperFake {
	t.Helper()
	f := &webAuthnHelperFake{name: fmt.Sprintf("@gormlin-webauthn-test/%d/%d", os.Getpid(), webAuthnHelperNames.Add(1))}
	ln, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: f.name, Net: "unixpacket"})
	if err != nil {
		t.Fatal(err)
	}
	f.ln = ln
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		for {
			conn, err := ln.AcceptUnix()
			if err != nil {
				return
			}
			f.accepted.Add(1)
			f.wg.Add(1)
			go func() {
				defer f.wg.Done()
				defer conn.Close()
				// The helper's own send buffer, so an oversized reply still leaves as one packet.
				_ = conn.SetWriteBuffer(2 * webAuthnHelperReplyMax)
				serve(&webAuthnHelperPeer{conn: conn})
			}()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		done := make(chan struct{})
		go func() {
			f.wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * webAuthnWait):
			t.Error("the fake helper's connections did not end within the wait")
		}
	})
	return f
}

// client is the real helper client on this fake's name, proving the test's own uid.
func (f *webAuthnHelperFake) client(exchange time.Duration) *webAuthnHelperClient {
	return newWebAuthnHelperClient(f.name, uint32(os.Getuid()), exchange)
}

// webAuthnHelperHook is a fresh hook on the shared fake DevTools with the given helper, root default context 7 ("unique-7") reported.
func webAuthnHelperHook(t *testing.T, helper WebAuthnHelper) *webAuthnFixture {
	t.Helper()
	f := &webAuthnFixture{t: t, outcomes: make(chan WebAuthnOutcome, 16),
		dt: &webAuthnFakeDevTools{frame: map[string]any{"id": "root", "loaderId": "loader-1", "securityOrigin": webAuthnGoogleOrigin, "url": webAuthnGoogleOrigin + "/"}}}
	f.hook = newWebAuthnHook(f.dt, helper, func(o WebAuthnOutcome) { f.outcomes <- o })
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), webAuthnWait)
		defer cancel()
		f.hook.close(ctx)
	})
	f.context(7, "unique-7", "root", true)
	return f
}

// webAuthnHelperOK is the helper's success reply for the ceremony.
func webAuthnHelperOK(ceremony string) map[string]any {
	b64 := base64.RawURLEncoding.EncodeToString
	c := map[string]any{"credential_id": b64([]byte("fixture-credential")), "authenticator_attachment": "cross-platform",
		"authenticator_data": b64(make([]byte, 37))}
	if ceremony == "create" {
		c["transports"], c["attestation_object"], c["public_key"], c["public_key_algorithm"] = []string{"hybrid"},
			b64([]byte{0xa3, 0x63, 0x66, 0x6d, 0x74}), b64([]byte{0x30, 0x59}), -7
	} else {
		c["signature"], c["user_handle"] = b64([]byte{0x30, 0x44}), b64([]byte("fixture-user"))
	}
	return map[string]any{"outcome": "ok", "credential": c}
}

// webAuthnWithin is the fake helper's next report, bounded past the fake's own webAuthnWait reads so a client that never connects fails the case.
func webAuthnWithin[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(2 * webAuthnWait):
		t.Fatal("no report from the fake helper within the wait")
		var zero T
		return zero
	}
}

func webAuthnJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// wantOneRefusal fails unless the hook refused at the helper stage and the page got exactly one NotAllowedError, in the calling context only.
func (f *webAuthnFixture) wantOneRefusal(cause string) {
	f.t.Helper()
	if o := f.outcome(); o.Outcome != "refused" || o.Stage != "helper" || o.Cause != cause {
		f.t.Fatalf("outcome %+v, want refused at helper for %s", o, cause)
	}
	f.wantSettledOnlyTo("unique-7")
	f.dt.mu.Lock()
	defer f.dt.mu.Unlock()
	if len(f.dt.settles) != 1 || f.dt.settles[0].record["ok"] != false || f.dt.settles[0].record["name"] != "NotAllowedError" {
		f.t.Fatalf("settles %+v, want one NotAllowedError", f.dt.settles)
	}
}
