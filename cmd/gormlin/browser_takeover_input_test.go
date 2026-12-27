//go:build unix

package main

// browser_takeover_input_test.go covers native operator input.

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jeffpierce/gormlin/internal/browser/cef"
)

// Classes 2, 4 and 6: the operator's event reaches the page as sent or not at all, stops when the viewer leaves, and typed text is never disclosed.
func TestBrowserTakeoverInputNative(t *testing.T) {
	logs := captureTakeoverLogs(t)
	l, clock := startTestTakeover(t)
	f := &takeoverInputFake{}
	in := newTakeoverInput(l, f.pages)
	_, v := claimTakeoverInput(t, l)
	send := func(message string) error {
		clock.advance(takeoverInputSpacing)
		return handleTakeoverInput(in, takeoverCtx(t), v, []byte(message))
	}
	for _, c := range []struct {
		message string
		calls   []string
	}{
		{`{"kind":"move","x":0,"y":799}`, []string{"move 0 799"}},
		{`{"kind":"click","x":1279,"y":0}`, []string{"click 1279 0"}},
		{`{"kind":"wheel","x":5,"y":6,"dx":-1200,"dy":1200}`, []string{"wheel 5 6 -1200 1200"}},
		{`{"kind":"key","key":"Enter"}`, []string{"enter"}},
		{`{"kind":"key","key":"ArrowLeft"}`, []string{fmt.Sprintf("keys %d:37 %d:37", cef.KeyRawKeyDown, cef.KeyUp)}},
		{`{"kind":"text","text":"aé😀\\u"}`, []string{"char a", "char é", "char 😀", `char \`, "char u"}},
	} {
		wantTakeoverInput(t, f, send(c.message), nil, c.calls...)
	}
	const secret = "zq-invented-phrase"
	for _, message := range []string{
		``, `[]`, `{"kind":"move","x":1}`, `{"kind":"move","x":1,"y":2,"tab":"tab-9"}`, `{"kind":"move","x":1,"x":2,"y":2}`,
		`{"kind":"move","x":1280,"y":0}`, `{"kind":"move","x":0,"y":800}`, `{"kind":"click","x":-1,"y":0}`,
		`{"kind":"click","x":1.0,"y":0}`, `{"kind":"click","x":"1","y":0}`, `{"kind":"wheel","x":1,"y":1,"dx":1201,"dy":0}`,
		`{"kind":"key","key":"F5"}`, `{"kind":"drag","x":1,"y":1}`, `{"kind":"text","text":""}`, `{"kind":"text","text":"\ud800"}`,
		`{"kind":"text","text":"\udc00"}`, "{\"kind\":\"text\",\"text\":\"\xff\"}", `{"kind":"text","text":"a"} x`,
		`{"kind":"text","text":"` + strings.Repeat("a", 257) + `"}`,
		`{"kind":"move","x":1,"y":2}` + strings.Repeat(" ", takeoverInputMaxBytes),
		`{"kind":"text","text":"` + secret + `","mask":1}`,
	} {
		if err := send(message); err != errTakeoverInputMalformed || len(f.taken()) != 0 {
			t.Fatalf("%.60q: answer %v, want the malformed refusal and no native effect", message, err)
		}
	}
	f.fail = errors.New("native failure quoting " + secret)
	err := send(`{"kind":"text","text":"` + secret + `"}`)
	wantTakeoverInput(t, f, err, errTakeoverInputFailed, "char z")
	if strings.Contains(err.Error(), secret) || strings.Contains(logs.String(), secret) {
		t.Fatal("typed text reached an answer or a log")
	}

	// The admitted viewer's socket passes a text message to the same handler.
	socket := &takeoverInputFake{ran: make(chan struct{}, 16)}
	path := writeTakeoverCredential(t, t.TempDir(), takeoverTestCredential+"\n", 0o600)
	bench, streamCtx := newTakeoverBench(t, newTakeoverUI(t)), make(chan context.Context, 1)
	served, err := startTakeoverListener(takeoverConfig{addr: "127.0.0.1:0", credentialPath: path, now: clock.read,
		routes: takeoverFramesRoutes(takeoverFramesConfig{
			pages:  func(takeoverTarget) (takeoverFrameSource, error) { return bench, nil },
			inputs: socket.pages,
			beforeWrite: func(ctx context.Context) {
				select {
				case streamCtx <- ctx:
				default:
				}
			},
		})})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(served.close)
	frames := served.routes.(*takeoverFrames)
	frames.input.wait = time.Hour // only the viewer leaving may end the held text
	park := beginTestPark(t, served)
	query := url.Values{"session": {takeoverTestTarget.session}, "tab": {takeoverTestTarget.tab},
		"ticket": {mintTestTicket(t, served, park)}}
	dialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second, Subprotocols: []string{takeoverSubprotocol,
		takeoverCredentialPrefix + base64.RawURLEncoding.EncodeToString([]byte(takeoverTestCredential))}}
	conn, _, err := dialer.DialContext(takeoverCtx(t), "ws://"+served.addr()+takeoverFramesPath+"?"+query.Encode(),
		http.Header{"Origin": {served.expectedOrigin}})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"kind":"click","x":3,"y":4}`)); err != nil {
		t.Fatalf("send: %v", err)
	}
	select {
	case <-socket.ran:
	case <-time.After(5 * time.Second):
		t.Fatal("the viewer's message reached no native input within 5 s")
	}
	wantTakeoverInput(t, socket, nil, nil, "click 3 4")

	takeoverInputSettled(t, frames.input)
	held, release, units := make(chan struct{}), make(chan struct{}), 0
	socket.before = func() {
		if units++; units == 2 {
			close(held)
			select {
			case <-release:
			case <-time.After(5 * time.Second):
			}
		}
	}
	say := func(message string) {
		t.Helper()
		clock.advance(takeoverInputSpacing)
		if err := conn.WriteMessage(websocket.TextMessage, []byte(message)); err != nil {
			t.Fatalf("send: %v", err)
		}
	}
	say(`{"kind":"text","text":"abcdef"}`)
	select {
	case <-held:
	case <-time.After(5 * time.Second):
		t.Fatal("the second unit was not reached within 5 s")
	}
	say(`{"kind":"click","x":5,"y":6}`)
	leaving := websocket.FormatCloseMessage(websocket.CloseNormalClosure, "")
	if err := conn.WriteControl(websocket.CloseMessage, leaving, time.Now().Add(5*time.Second)); err != nil {
		t.Fatalf("close: %v", err)
	}
	// The server closes TCP only after it has cancelled the stream.
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	for err = nil; err == nil; {
		_, _, err = conn.ReadMessage()
	}
	_, unseen := io.Copy(io.Discard, conn.UnderlyingConn())
	running, _ := frames.active()
	close(release)
	(&takeoverFramesFixture{f: frames, l: served}).waitIdle(t)
	wantTakeoverInput(t, socket, nil, nil, "char a")
	if unseen != nil || running != 1 {
		t.Fatalf("with a unit held: leaving seen %v, %d streams active; want seen and the stream waiting for its native work", unseen, running)
	}

	// A Close whose reply waits behind a frame write ends input while the viewer's TCP stays open.
	server := httptest.NewUnstartedServer(served)
	writes := &takeoverHeldWrites{Listener: server.Listener, writing: make(chan struct{}), release: make(chan struct{})}
	server.Listener = writes
	server.Start()
	t.Cleanup(server.Close)
	dialer.NetDialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	query.Set("ticket", mintTestTicket(t, served, park))
	conn, _, err = dialer.DialContext(takeoverCtx(t), "ws://"+served.addr()+takeoverFramesPath+"?"+query.Encode(),
		http.Header{"Origin": {served.expectedOrigin}})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	held, release, units = make(chan struct{}), make(chan struct{}), 0
	say(`{"kind":"text","text":"abcdef"}`)
	select {
	case <-held:
	case <-time.After(5 * time.Second):
		t.Fatal("the second unit was not reached within 5 s")
	}
	writes.armed.Store(true)
	paintTakeover(t, bench, 4, 4, 1, 2, 3)
	select {
	case <-writes.writing:
	case <-time.After(5 * time.Second):
		t.Fatal("no frame write was held within 5 s")
	}
	if err := conn.WriteControl(websocket.CloseMessage, leaving, time.Now().Add(5*time.Second)); err != nil {
		t.Fatalf("close: %v", err)
	}
	// The bound is under the default close handler's 1 s reply wait, so the unit is let go while a reply still waits.
	select {
	case <-(<-streamCtx).Done():
	case <-time.After(500 * time.Millisecond):
	}
	close(release)
	takeoverInputSettled(t, frames.input)
	reached := socket.taken()
	close(writes.release)
	(&takeoverFramesFixture{f: frames, l: served}).waitIdle(t)
	if !slices.Equal(reached, []string{"char a"}) {
		t.Fatalf("after a Close with its reply waiting, native %q, want only the unit granted before it", reached)
	}
}
