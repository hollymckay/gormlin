// Gormlin-native; nothing ported.
//
// browser_takeover.go is the operator takeover listener: a loopback HTTP
// listener, reached by an SSH forward, that admits one viewer holding both a
// single-use ticket minted for the current park of a session's tab and the
// operator credential from a 0600 file. One mutex orders park begin and end,
// ticket mint and consumption, the credential budget, the viewer slot and the
// native input unit, so no admission or grant outlives the state it checked.
package main

// browser_takeover.go covers takeover listener startup.

import (
	"bytes"
	"crypto/sha256"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// takeoverTicketTTL covers noticing the elicitation, opening the forwarded
	// page and typing the credential; a leaked URL is useless after it, and a
	// new park mints a new ticket.
	takeoverTicketTTL = 5 * time.Minute
	// takeoverCredentialAttempts bounds failed credential comparisons for the
	// listener's lifetime: a few typing mistakes pass, and after exhaustion only
	// a restart that reloads the credential file admits anyone.
	takeoverCredentialAttempts = 5
	// takeoverMaxTickets bounds the live tickets the listener keeps.
	takeoverMaxTickets = 16
	// takeoverMaxCredentialBytes bounds the credential file and request body.
	takeoverMaxCredentialBytes = 4096
)

// Refusal causes are fixed strings, so no refusal carries request data.
const (
	takeoverBindNotLoopback      = "bind_not_loopback"
	takeoverCredentialUnreadable = "credential_unreadable"
	takeoverCredentialNotRegular = "credential_not_regular"
	takeoverCredentialMode       = "credential_mode_not_0600"
	takeoverCredentialEmpty      = "credential_empty"
	takeoverCredentialTooLarge   = "credential_too_large"
	takeoverHostMismatch         = "host_mismatch"
	takeoverOriginMissing        = "origin_missing"
	takeoverOriginNull           = "origin_null"
	takeoverOriginAmbiguous      = "origin_ambiguous"
	takeoverOriginForeign        = "origin_foreign"
	takeoverParkActive           = "park_already_active"
	takeoverParkNotCurrent       = "park_not_current"
	takeoverTicketLimit          = "ticket_limit"
	takeoverTicketUnknown        = "ticket_unknown"
	takeoverTicketExpired        = "ticket_expired"
	takeoverTicketTarget         = "ticket_target_mismatch"
	takeoverBudgetExhausted      = "credential_budget_exhausted"
	takeoverCredentialRefused    = "credential_refused"
	takeoverSlotTaken            = "viewer_slot_taken"
	takeoverClaimRevoked         = "claim_revoked"
	takeoverUnitPending          = "native_unit_pending"
	takeoverUnitResolved         = "native_unit_resolved"
)

// takeoverRefusal is every refusal this file returns; its text is its cause.
type takeoverRefusal struct{ cause string }

func (r *takeoverRefusal) Error() string { return "takeover refused: " + r.cause }

func takeoverRefuse(cause string) error { return &takeoverRefusal{cause: cause} }

type takeoverTarget struct{ session, tab string }

// takeoverPark is the server-owned proof that a call is parked on takeover for
// one target; only beginPark makes one, so no request can forge it.
type takeoverPark struct {
	target takeoverTarget
	ended  bool
	done   chan struct{} // closed once by endPark, so a stream ends without polling
	// expires is when input stops, even if the park's own deadline timer runs late.
	expires time.Time
}

type takeoverTicket struct {
	park    *takeoverPark
	expires time.Time
}

// takeoverViewer is the claim on the sole viewer slot; a held claim is freed
// only by endViewer, so a stream's slot stays reserved until its workers join.
type takeoverViewer struct {
	park *takeoverPark
	held bool
}

// takeoverNativeUnit is one granted, undelivered native input event.
type takeoverNativeUnit struct{ viewer *takeoverViewer }

type takeoverAdmission struct {
	host       string
	origins    []string
	target     takeoverTarget
	ticket     string
	credential []byte
	hold       bool // the claim is held until endViewer, never freed by a park end
}

// takeoverStats is what an operator or a test reads of the listener's state.
type takeoverStats struct {
	charged     int
	comparisons int64
	tickets     int
	viewer      bool
	unitPending bool
}

type takeoverConfig struct {
	addr           string           // literal loopback IP and port
	host           string           // Host the forward presents; empty means the bound address
	credentialPath string           // 0600 regular file
	now            func() time.Time // nil means time.Now
	// routes, when set, builds the handler for every path but /admit before Serve starts.
	routes func(*takeoverListener) takeoverRoutes
}

// takeoverRoutes serves every path but /admit after the Host check; close runs
// first in the listener's close, because srv.Close never ends hijacked connections.
type takeoverRoutes interface {
	http.Handler
	close()
}

type takeoverListener struct {
	expectedHost   string
	expectedOrigin string
	credentialSum  [sha256.Size]byte
	now            func() time.Time
	ln             net.Listener
	srv            *http.Server
	served         chan struct{}
	routes         takeoverRoutes
	comparisons    atomic.Int64
	// compareSeam, when set, runs after an attempt is charged and before the
	// comparison; it is the rendezvous that orders concurrent admissions.
	compareSeam func()

	mu      sync.Mutex
	parks   map[takeoverTarget]*takeoverPark
	tickets map[[sha256.Size]byte]*takeoverTicket
	charged int
	viewer  *takeoverViewer
	unit    *takeoverNativeUnit
}

// startTakeoverListener loads the credential, binds the literal loopback
// address and serves; it refuses before binding when either is wrong.
func startTakeoverListener(cfg takeoverConfig) (*takeoverListener, error) {
	host, _, err := net.SplitHostPort(cfg.addr)
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		return nil, takeoverRefuse(takeoverBindNotLoopback)
	}
	credential, err := loadTakeoverCredential(cfg.credentialPath)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", cfg.addr)
	if err != nil {
		return nil, err
	}
	l := &takeoverListener{
		expectedHost:  cfg.host,
		credentialSum: sha256.Sum256(credential),
		now:           cfg.now,
		ln:            ln,
		served:        make(chan struct{}),
		parks:         map[takeoverTarget]*takeoverPark{},
		tickets:       map[[sha256.Size]byte]*takeoverTicket{},
	}
	if l.expectedHost == "" {
		l.expectedHost = ln.Addr().String()
	}
	l.expectedOrigin = "http://" + l.expectedHost
	if l.now == nil {
		l.now = time.Now
	}
	if cfg.routes != nil {
		l.routes = cfg.routes(l)
	}
	l.srv = &http.Server{
		Handler:           l,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		MaxHeaderBytes:    8 << 10,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	go func() {
		defer close(l.served)
		_ = l.srv.Serve(ln)
	}()
	return l, nil
}

// loadTakeoverCredential reads a nonempty regular file whose mode is exactly
// 0600; the Lstat refuses a FIFO or symlink before an open could block on it.
func loadTakeoverCredential(path string) ([]byte, error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, takeoverRefuse(takeoverCredentialUnreadable)
	}
	if err := takeoverCredentialFileOK(before); err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, takeoverRefuse(takeoverCredentialUnreadable)
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(before, opened) {
		return nil, takeoverRefuse(takeoverCredentialUnreadable)
	}
	if err := takeoverCredentialFileOK(opened); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, takeoverMaxCredentialBytes+1))
	if err != nil {
		return nil, takeoverRefuse(takeoverCredentialUnreadable)
	}
	if len(data) > takeoverMaxCredentialBytes {
		return nil, takeoverRefuse(takeoverCredentialTooLarge)
	}
	data = bytes.TrimRight(data, "\r\n")
	if len(data) == 0 {
		return nil, takeoverRefuse(takeoverCredentialEmpty)
	}
	return data, nil
}

func takeoverCredentialFileOK(fi os.FileInfo) error {
	if !fi.Mode().IsRegular() {
		return takeoverRefuse(takeoverCredentialNotRegular)
	}
	if fi.Mode()&(os.ModePerm|os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0o600 {
		return takeoverRefuse(takeoverCredentialMode)
	}
	return nil
}

func (l *takeoverListener) addr() string { return l.ln.Addr().String() }

// close ends the routes' hijacked connections, stops serving and waits for the serve loop to return.
func (l *takeoverListener) close() {
	if l.routes != nil {
		l.routes.close()
	}
	_ = l.srv.Close()
	<-l.served
}
