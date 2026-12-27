package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jeffpierce/gormlin/internal/assets"
	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/lanui"
)

type remoteView struct {
	w         *windowStartup
	address   string
	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}
	published chan struct{}

	mu       sync.Mutex
	server   *http.Server
	sessions map[*lanui.SocketPageChannel]struct{}
	closing  bool
	full     *remoteViewerDeps
	viewers  sync.WaitGroup
}

func newRemoteView(w *windowStartup, address string) *remoteView {
	ctx, cancel := context.WithCancel(context.Background())
	return &remoteView{
		w: w, address: address, ctx: ctx, cancel: cancel, done: make(chan struct{}),
		published: make(chan struct{}), sessions: make(map[*lanui.SocketPageChannel]struct{}),
	}
}

// The window owns this listener from the early bind until Close. Once full
// composition succeeds it calls Publish on this same owner.
func startEarlyRemoteView(w *windowStartup, address string) *remoteView {
	v := newRemoteView(w, address)
	go v.run()
	return v
}

func (v *remoteView) run() {
	defer close(v.done)
	handler, err := lanui.AssetHandler(assets.Bundle())
	if err != nil {
		v.w.log.Error("remote assets unavailable", "module", "cli", "cause", err)
		return
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/lan/ws", v.socket)
	mux.HandleFunc("/lan/objects/", v.mediaObject)
	mux.HandleFunc("/lan/artifacts/", v.mediaArtifact)
	mux.Handle("/", handler)
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	v.mu.Lock()
	if v.closing {
		v.mu.Unlock()
		return
	}
	v.server = server
	v.mu.Unlock()
	var listen net.ListenConfig
	told := "" // the sentence now on the page; the retries stay in the log only
	for v.ctx.Err() == nil {
		listener, err := listen.Listen(v.ctx, "tcp", v.address)
		if err != nil {
			args := []any{"module", "cli", "address", v.address, "cause", err}
			if sentence := remoteListenerSentence(v.address, err); sentence != told {
				diag.Withdraw(nil, told)
				told = sentence
				args = append(args, diag.PersonCan, sentence)
			}
			v.w.log.Error("remote listener failed; retrying", args...)
			select {
			case <-v.ctx.Done():
				return
			case <-time.After(5 * time.Second):
				continue
			}
		}
		diag.Withdraw(v.w.log, told)
		told = ""
		v.w.log.Info("remote listener serving", "module", "cli", "receipt", true, "url", "http://"+listener.Addr().String(), "build_version", assets.BuildVersion,
			"ms_since_process_start", bootClock.sinceProcessStart().Milliseconds())
		err = server.Serve(listener)
		if v.ctx.Err() != nil || errors.Is(err, http.ErrServerClosed) {
			return
		}
		v.w.log.Error("remote listener stopped; retrying", "module", "cli", "address", v.address, "cause", err)
	}
}

func sameRemoteOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	return origin == "http://"+r.Host || origin == "https://"+r.Host
}

func (v *remoteView) socket(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || !websocket.IsWebSocketUpgrade(r) || r.ContentLength != 0 {
		http.Error(w, "WebSocket upgrade required", http.StatusBadRequest)
		return
	}
	if !sameRemoteOrigin(r) {
		v.w.log.Warn("remote upgrade refused", "module", "bridge", "cause", "origin_mismatch")
		http.Error(w, "WebSocket origin not allowed", http.StatusForbidden)
		return
	}
	v.mu.Lock()
	if v.closing {
		v.mu.Unlock()
		http.Error(w, "remote viewer temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	v.viewers.Add(1)
	v.mu.Unlock()
	defer v.viewers.Done()

	upgrader := websocket.Upgrader{CheckOrigin: sameRemoteOrigin, HandshakeTimeout: 5 * time.Second}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		v.w.log.Warn("remote upgrade failed", "module", "bridge", "cause", err)
		return
	}
	v.mu.Lock()
	if v.closing {
		v.mu.Unlock()
		v.closeUnownedSocket(conn)
		return
	}
	ch, err := lanui.NewSocketPageChannel(conn, lanui.PageChannelOptions{}, v.w.log)
	if err != nil {
		v.mu.Unlock()
		v.w.log.Error("remote channel failed", "module", "bridge", "cause", err)
		v.closeUnownedSocket(conn)
		return
	}
	v.sessions[ch] = struct{}{}
	v.mu.Unlock()
	defer func() { v.mu.Lock(); delete(v.sessions, ch); v.mu.Unlock() }()
	if err := v.serveViewer(r.Context(), ch); err != nil {
		v.w.log.Warn("remote viewer ended", "module", "bridge", "cause", err)
	}
}

func (v *remoteView) closeUnownedSocket(conn *websocket.Conn) {
	if err := conn.Close(); err != nil {
		v.w.log.Warn("remote socket close failed", "module", "bridge", "cause", err)
	}
}

func (v *remoteView) Close() error {
	v.mu.Lock()
	v.closing = true
	v.cancel()
	server := v.server
	channels := make([]*lanui.SocketPageChannel, 0, len(v.sessions))
	for ch := range v.sessions {
		channels = append(channels, ch)
	}
	v.mu.Unlock()
	var result error
	for _, ch := range channels {
		result = errors.Join(result, ch.Close())
	}
	if server != nil {
		result = errors.Join(result, server.Shutdown(context.Background()))
	}
	<-v.done
	v.viewers.Wait()
	if result != nil {
		return fmt.Errorf("remote shutdown: %w", result)
	}
	return nil
}
