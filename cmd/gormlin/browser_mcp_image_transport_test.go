//go:build unix

package main

// browser_mcp_image_transport_test.go covers image transport fixtures.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"

	provcodex "github.com/jeffpierce/gormlin/internal/provider/codex"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// imageScript is what the fake Codex app-server does on each turn of one
// wiring: turn k completes items[k] (the last list repeats), and the hooks
// are the rendezvous a test parks a call on.
type imageScript struct {
	items    [][]map[string]any
	failTurn bool
	atTurn   func() // inside turn/start, before its answer
	atDial   func() // in Dispatch, after the reservation and before any transport call

	mu         sync.Mutex
	dispatches int
	turns      int
	params     map[string][]string // the JSON of each request's params by method
}

func (s *imageScript) counts() (dispatches, turns int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dispatches, s.turns
}

func (s *imageScript) sent(method string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.params[method]...)
}

// imageFakeTransport is codex.Transport over the script, one per dispatch as the managed broker gives one process per turn.
type imageFakeTransport struct {
	script *imageScript
	notes  chan provcodex.InboundMessage
}

func (*imageFakeTransport) Dial(context.Context, []string) error { return nil }

func (t *imageFakeTransport) Do(_ context.Context, method string, params any) (json.RawMessage, error) {
	encoded, _ := json.Marshal(params)
	s := t.script
	s.mu.Lock()
	if s.params == nil {
		s.params = map[string][]string{}
	}
	s.params[method] = append(s.params[method], string(encoded))
	turn := s.turns
	if method == "turn/start" {
		s.turns++
	}
	s.mu.Unlock()
	switch method {
	case "thread/start":
		return json.RawMessage(`{"thread":{"id":"thread-image","status":{"type":"idle"},"turns":[]}}`), nil
	case "turn/start":
		if s.atTurn != nil {
			s.atTurn()
		}
		items := s.items[min(turn, len(s.items)-1)]
		for _, item := range items {
			t.note("item/completed", map[string]any{"item": item})
		}
		status, failure := "completed", any(nil)
		if s.failTurn {
			status, failure = "failed", map[string]any{"message": "PROVIDER-SECRET-DETAIL"}
		}
		t.note("turn/completed", map[string]any{"turn": map[string]any{"id": "turn-image", "status": status, "error": failure}})
		return json.RawMessage(`{"turnId":"turn-image"}`), nil
	}
	return json.RawMessage(`{}`), nil
}

func (t *imageFakeTransport) note(method string, params map[string]any) {
	params["threadId"], params["turnId"] = "thread-image", "turn-image"
	encoded, _ := json.Marshal(params)
	t.notes <- provcodex.InboundMessage{Method: method, Params: encoded}
}

func (t *imageFakeTransport) Notifications() <-chan provcodex.InboundMessage { return t.notes }
func (*imageFakeTransport) Close() error                                     { return nil }

// imageProcessCredential is a subscription credential without protocol auth, which codex.ManagedAdapter refuses.
type imageProcessCredential struct {
	ref    seam.CredentialReferenceID
	gen    int64
	source string
}

func (c imageProcessCredential) ReferenceID() seam.CredentialReferenceID { return c.ref }
func (c imageProcessCredential) Generation() int64                       { return c.gen }
func (imageProcessCredential) AuthClass() seam.AuthClass                 { return seam.AuthClassSubscriptionOAuth }
func (imageProcessCredential) Env() []string                             { return nil }
func (c imageProcessCredential) SourceIdentity() string                  { return c.source }

// imageFakeCredential is the prepared captured credential, a seam.CodexProtocolCredential as the managed route requires.
type imageFakeCredential struct{ imageProcessCredential }

func (imageFakeCredential) ApplyCodexAuth(context.Context, seam.CodexAuthTarget) error { return nil }

// imageManagedAdapter stands in for codex.ManagedAdapter, whose broker spawns
// a real app-server: it reports its binding and account home, refuses a
// request credential that is not the prepared protocol one as
// managed_adapter.go#managedCredentialMatchesRequest does, and runs the turn
// through codex.New over the fake transport with the process view of that credential.
type imageManagedAdapter struct {
	binding  seam.OpaqueID
	home     seam.NativeHomeAffinity
	prepared imageFakeCredential
	script   *imageScript
	log      *slog.Logger
}

func (a *imageManagedAdapter) BindingID() seam.OpaqueID                    { return a.binding }
func (a *imageManagedAdapter) NativeHomeAffinity() seam.NativeHomeAffinity { return a.home }

func (a *imageManagedAdapter) Dispatch(ctx context.Context, req seam.DispatchRequest, sink seam.StreamSink) (seam.DispatchOutcome, error) {
	presented, ok := req.Credential.(imageFakeCredential)
	if !ok || presented != a.prepared || req.Continuation == nil || req.Continuation.Decision.NativeHome != a.home {
		return seam.DispatchOutcome{}, fmt.Errorf("imageManagedAdapter: request credential or home is not the admitted one")
	}
	s := a.script
	s.mu.Lock()
	s.dispatches++
	s.mu.Unlock()
	if s.atDial != nil {
		s.atDial()
	}
	req.Credential = presented.imageProcessCredential
	return provcodex.New(a.binding, &imageFakeTransport{script: s, notes: make(chan provcodex.InboundMessage, 64)}, a.log).Dispatch(ctx, req, sink)
}

// imageLogs is the server log every run writes, the adapter's withheld records included.
type imageLogs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *imageLogs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *imageLogs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}
