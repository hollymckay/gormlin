package sso

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// CallbackPath is the redirect URI path; RegisteredRedirectURI is what the
	// app registration lists. The identity provider ignores the loopback port.
	CallbackPath          = "/sso/callback"
	RegisteredRedirectURI = "http://127.0.0.1" + CallbackPath
	resultPath            = "/sso/result"
	resultWait            = 30 * time.Second
	maxStrayRequests      = 16
	maxCallbackHeader     = 16 << 10
)

// callback is the one authorization response the listener accepts.
type callback struct {
	code, state string
	errCode     string // OAuth "error" from the provider
	errNumber   string // e.g. AADSTS50105, from error_description
}

// loopback is the RFC 8252 7.3 redirect listener: 127.0.0.1 on an ephemeral
// port, one callback request, then a result page without the code in its URL.
type loopback struct {
	ln          net.Listener
	srv         *http.Server
	host        string // 127.0.0.1:port, the only Host header accepted
	redirectURI string
	origin      Origin
	log         *slog.Logger

	callbacks chan callback
	used      atomic.Bool
	stray     atomic.Int32
	overflow  chan struct{} // closed when the stray-request bound is reached
	overOnce  sync.Once

	outcomeOnce sync.Once
	outcome     chan struct{} // closed once the outcome text is set
	outcomeText string
	served      chan struct{} // closed when the result page was written
	servedOnce  sync.Once
	closeOnce   sync.Once
}

func listenLoopback(log *slog.Logger) (*loopback, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("loopback_listen_failed: %w", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	host := "127.0.0.1:" + strconv.Itoa(port)
	origin, err := ParseOrigin("http://" + host)
	if err != nil {
		_ = ln.Close()
		return nil, err
	}
	l := &loopback{ln: ln, host: host, redirectURI: "http://" + host + CallbackPath, origin: origin, log: log,
		callbacks: make(chan callback, 1), overflow: make(chan struct{}), outcome: make(chan struct{}), served: make(chan struct{})}
	l.srv = &http.Server{Handler: l, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: resultWait + 10*time.Second, MaxHeaderBytes: maxCallbackHeader}
	l.srv.SetKeepAlivesEnabled(false)
	go func() {
		if err := l.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Warn("sso: loopback listener stopped", "receipt", true, "port", port, "error", err.Error())
		}
	}()
	return l, nil
}

func (l *loopback) port() int { return l.ln.Addr().(*net.TCPAddr).Port }

func (l *loopback) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	// A Host other than the literal loopback address is a DNS-rebinding page,
	// not the identity provider's redirect.
	if r.Host != l.host || r.Method != http.MethodGet {
		l.strayRequest(w, r, "wrong_host_or_method")
		return
	}
	switch r.URL.Path {
	case CallbackPath:
		if !l.used.CompareAndSwap(false, true) {
			l.page(w, http.StatusGone, "This sign-in link was already used. Start a new sign-in from Gormlin Admin.")
			return
		}
		q := r.URL.Query()
		l.callbacks <- callback{code: q.Get("code"), state: q.Get("state"), errCode: safeCode(q.Get("error")),
			errNumber: providerErrorNumber.FindString(q.Get("error_description"))}
		// The code leaves the address bar and history: the tab lands on the result page.
		http.Redirect(w, r, resultPath, http.StatusSeeOther)
	case resultPath:
		select {
		case <-l.outcome:
			l.page(w, http.StatusOK, l.outcomeText)
		case <-time.After(resultWait):
			l.page(w, http.StatusOK, "Gormlin is still finishing the sign-in. Check Admin, Secure browsing.")
		case <-r.Context().Done():
		}
		l.servedOnce.Do(func() { close(l.served) })
	default:
		l.strayRequest(w, r, "unknown_path")
	}
}

func (l *loopback) strayRequest(w http.ResponseWriter, r *http.Request, reason string) {
	n := l.stray.Add(1)
	l.log.Debug("sso: loopback stray request", "reason", reason, "method", r.Method, "stray", n)
	if n >= maxStrayRequests {
		l.overOnce.Do(func() { close(l.overflow) })
	}
	http.NotFound(w, r)
}

func (l *loopback) page(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `<!doctype html><html><head><meta charset="utf-8"><title>Gormlin sign-in</title></head>`+
		`<body style="font:16px system-ui;margin:3em"><h1 style="font-size:20px">Gormlin sign-in</h1><p>%s</p></body></html>`, html.EscapeString(text))
}

// finish sets the text the result page shows. It contains no identity.
func (l *loopback) finish(text string) {
	l.outcomeOnce.Do(func() { l.outcomeText = text; close(l.outcome) })
}

// close stops the listener once the result page was served or after a grace
// period, so the tab can still load it. It returns once the port is closed.
func (l *loopback) close(ctx context.Context, wait bool) {
	if wait && l.used.Load() {
		select {
		case <-l.served:
		case <-time.After(resultWait):
		case <-ctx.Done():
		}
	}
	// served is signalled before the handler's response is flushed, so a
	// graceful, bounded shutdown lets that response finish; Close then ends
	// anything still open.
	l.closeOnce.Do(func() {
		done, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = l.srv.Shutdown(done)
		_ = l.srv.Close()
	})
}
