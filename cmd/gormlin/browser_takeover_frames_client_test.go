//go:build unix

package main

// browser_takeover_frames_client_test.go covers frame client fixtures.

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	"image/jpeg"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type takeoverDial struct {
	host, origin string
	target       takeoverTarget
	ticket       string
	protocols    []string
}

func takeoverOffer(credential string) string {
	return takeoverCredentialPrefix + base64.RawURLEncoding.EncodeToString([]byte(credential))
}

// browserDial is what the prompt's WebSocket(url, protocols) sends.
func (fx *takeoverFramesFixture) browserDial(ticket string) takeoverDial {
	return takeoverDial{host: fx.l.expectedHost, origin: fx.l.expectedOrigin, target: takeoverTestTarget, ticket: ticket,
		protocols: []string{takeoverSubprotocol, takeoverOffer(takeoverTestCredential)}}
}

func (fx *takeoverFramesFixture) dial(d takeoverDial) (*websocket.Conn, *http.Response, error) {
	q := url.Values{"session": {d.target.session}, "tab": {d.target.tab}, "ticket": {d.ticket}}
	header := http.Header{"Host": {d.host}}
	if d.origin != "" {
		header.Set("Origin", d.origin)
	}
	dialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second, Subprotocols: d.protocols}
	return dialer.Dial("ws://"+fx.l.addr()+takeoverFramesPath+"?"+q.Encode(), header)
}

func (fx *takeoverFramesFixture) admitViewer(t *testing.T, d takeoverDial) *websocket.Conn {
	t.Helper()
	conn, resp, err := fx.dial(d)
	if err != nil {
		t.Fatalf("upgrade: %v (status %v)", err, takeoverStatus(resp))
	}
	t.Cleanup(func() { _ = conn.Close() })
	if conn.Subprotocol() != takeoverSubprotocol || resp.Header.Get("Sec-Websocket-Protocol") != takeoverSubprotocol {
		t.Fatalf("selected protocol %q, want only %q", resp.Header.Get("Sec-Websocket-Protocol"), takeoverSubprotocol)
	}
	return conn
}

func takeoverStatus(resp *http.Response) int {
	if resp == nil {
		return 0
	}
	return resp.StatusCode
}

// refusedUpgrade fails unless the upgrade was refused with status and cause and leaked no secret.
func (fx *takeoverFramesFixture) refusedUpgrade(t *testing.T, d takeoverDial, status int, cause string) {
	t.Helper()
	conn, resp, err := fx.dial(d)
	if err == nil {
		_ = conn.Close()
		t.Fatalf("upgrade for %s switched protocols", cause)
	}
	if resp == nil || resp.StatusCode != status {
		t.Fatalf("upgrade for %s: status %d err %v, want %d", cause, takeoverStatus(resp), err, status)
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if !strings.Contains(string(body), cause) {
		t.Fatalf("refusal body %q, want cause %s", body, cause)
	}
	for _, secret := range []string{takeoverTestCredential, takeoverOffer(takeoverTestCredential), d.ticket} {
		if secret != "" && strings.Contains(string(body)+resp.Header.Get("Sec-Websocket-Protocol"), secret) {
			t.Fatalf("refusal for %s discloses a secret", cause)
		}
	}
}

// readTakeoverFrame reads one binary JPEG within 5 s and checks its size and colour.
func readTakeoverFrame(t *testing.T, conn *websocket.Conn, w, h int, r, g, b byte) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	kind, data, err := conn.ReadMessage()
	if err != nil || kind != websocket.BinaryMessage {
		t.Fatalf("frame read: kind %d err %v, want a binary frame", kind, err)
	}
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("frame is not a JPEG: %v", err)
	}
	if got := img.Bounds(); got != image.Rect(0, 0, w, h) {
		t.Fatalf("frame bounds %v, want %dx%d", got, w, h)
	}
	cr, cg, cb, _ := img.At(w/2, h/2).RGBA()
	for i, pair := range [][2]int{{int(cr >> 8), int(r)}, {int(cg >> 8), int(g)}, {int(cb >> 8), int(b)}} {
		if d := pair[0] - pair[1]; d > 12 || d < -12 {
			t.Fatalf("frame colour channel %d is %d, want %d (rgb %d,%d,%d)", i, pair[0], pair[1], r, g, b)
		}
	}
}

// takeoverStreamEnded fails unless the server closed conn within 5 s with no further frame.
func takeoverStreamEnded(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, _, err := conn.ReadMessage()
	var netErr net.Error
	if err == nil {
		t.Fatal("a frame arrived after the stream should have ended")
	}
	if errors.As(err, &netErr) && netErr.Timeout() {
		t.Fatal("the stream did not end within 5 s")
	}
}
