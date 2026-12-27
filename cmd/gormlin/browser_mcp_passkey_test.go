//go:build linux

package main

// browser_mcp_passkey_test.go covers passkey lifetime.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/zalando/go-keyring"
	"log/slog"
)

// A bound page gets its profile's sealed passkeys before its
// first call is answered, with verification denied unless the trusted
// binding's policy grants it, whatever the client sends; what the page
// enrols is in the sealed record after retirement, and the next connection
// restores it. An unbound connection gets an empty authenticator and writes nothing.
func TestBrowserMCPPasskeyLifecycle(t *testing.T) {
	f := newProfileFixture(t)
	first := syntheticPasskey(t, "alpha.test")
	f.seedPasskeys(t, "alpha", first)
	alpha := f.binding(t, "alpha")
	pool, attached, poolLogs := passkeyPool(t, f)
	c := f.open(t, pool, alpha)
	c.send(t, profileInit(1, `{"user_verified":true,"userVerification":"required","_meta":{"passkeys":{"isUserVerified":true}}}`))
	if r := profileReplies(t, c.send(t, profileCall(2, `{"action":"evaluate","script":"read","user_verified":true}`)))[2]; !r.isError || !strings.Contains(r.text, `field "user_verified" is not accepted`) {
		t.Fatalf("a call claiming verification answered %+v, want the field refused by name", r)
	}
	if r := profileReplies(t, c.send(t, profileCall(3, `{"action":"evaluate","script":"read"}`)))[3]; r.isError {
		t.Fatalf("the bound connection's call failed: %+v", r)
	}
	auth := takeAttached(t, attached)
	if auth.verified {
		t.Fatal("verification was granted from client-sent fields; only the trusted binding's policy may grant it")
	}
	if got := passkeyIDs(auth.held...); len(got) != 1 || got[0] != string(first.CredentialID) {
		t.Fatalf("the page was attached with %d passkeys, want the sealed one restored before its first call", len(got))
	}
	enrolled := syntheticPasskey(t, "alpha.test")
	auth.enrol(enrolled)
	f.close(t, c)
	if !auth.closed {
		t.Fatal("the authenticator was not detached on retirement")
	}
	if got := f.savedPasskeys(t, "alpha"); len(got) != 2 || got[0] != string(first.CredentialID) || got[1] != string(enrolled.CredentialID) {
		t.Fatalf("alpha's sealed passkeys after retirement hold %d, want the restored one and the enrolled one", len(got))
	}
	f.assertNoPasskey(t, c.wire.String()+poolLogs.String(), first, enrolled)

	allowed := f.binding(t, "alpha")
	allowed.userVerification = true
	pool, attached, _ = passkeyPool(t, f)
	_, _ = f.serve(t, pool, allowed, profileCall(1, `{"action":"evaluate","script":"read"}`))
	if auth := takeAttached(t, attached); !auth.verified || len(auth.held) != 2 {
		t.Fatalf("the granting binding's page: verified %v with %d passkeys, want verified with both restored", auth.verified, len(auth.held))
	}

	// The unbound page enrols while its connection is open, then retires: only then has its keeper had the chance to save.
	before := f.files(t)
	pool, attached, _ = passkeyPool(t, f)
	c = f.open(t, pool, nil)
	c.send(t, profileCall(1, `{"action":"evaluate","script":"read"}`))
	unbound := takeAttached(t, attached)
	if unbound.verified || len(unbound.held) != 0 {
		t.Fatalf("an unbound page: verified %v with %d passkeys, want an empty unverified authenticator", unbound.verified, len(unbound.held))
	}
	unbound.enrol(syntheticPasskey(t, "alpha.test"))
	f.close(t, c)
	if !unbound.closed {
		t.Fatal("the unbound authenticator was not detached on retirement")
	}
	if after := f.files(t); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatal("an unbound connection changed the profiles root")
	}
	pool, attached, _ = passkeyPool(t, f)
	_, _ = f.serve(t, pool, nil, profileCall(1, `{"action":"evaluate","script":"read"}`))
	if again := takeAttached(t, attached); len(again.held) != 0 {
		t.Fatalf("an unbound reconnect restored %d passkeys, want none", len(again.held))
	}

	// Until the native ceremony passes, the production registration refuses every page by naming that proof, and a bound page still works and keeps its record.
	production := newHeadlessBrowsers(nil, nil, nil, slog.New(slog.DiscardHandler)).passkeys
	off, ok := production(nil)
	if !ok {
		t.Fatal("the production registration offers no attach, want the switched-off refusal")
	}
	if a, err := off(context.Background(), true, nil); a != nil || err == nil || !strings.Contains(err.Error(), "native CEF page ceremony is not yet proven") {
		t.Fatalf("the production attach answered %v, want a refusal naming the missing native ceremony", err)
	}
	pool, _, poolLogs = passkeyPool(t, f)
	pool.passkeys = production
	if replies, _ := f.serve(t, pool, f.binding(t, "alpha"), profileCall(1, `{"action":"evaluate","script":"read"}`)); replies[1].isError {
		r := replies[1]
		t.Fatalf("a bound page's call while passkeys are off answered %+v, want it served", r)
	}
	if !strings.Contains(poolLogs.String(), "native CEF page ceremony is not yet proven") {
		t.Fatal("the switched-off refusal left no receipt naming the missing native ceremony")
	}
	if got := f.savedPasskeys(t, "alpha"); len(got) != 2 {
		t.Fatalf("alpha's sealed passkeys after a switched-off page hold %d, want the 2 saved before", len(got))
	}
}

// Enrolment past cef.PasskeyCap is removed from the
// authenticator and never stored, and no earlier credential is evicted; a
// failed write, a torn staging file or a failed read keeps the last good
// record and the profile's cookies; a store with no protected key refuses the profile.
func TestBrowserMCPPasskeyDurability(t *testing.T) {
	f := newProfileFixture(t)
	var full []cef.Passkey
	for i := 0; i < cef.PasskeyCap; i++ {
		full = append(full, syntheticPasskey(t, "alpha.test"))
	}
	f.seedPasskeys(t, "alpha", full...)
	pool, attached, poolLogs := passkeyPool(t, f)
	c := f.open(t, pool, f.binding(t, "alpha"))
	c.send(t, profileCall(1, `{"action":"evaluate","script":"read"}`))
	auth := takeAttached(t, attached)
	auth.enrol(syntheticPasskey(t, "alpha.test"), syntheticPasskey(t, "alpha.test"))
	f.close(t, c)
	if got := f.savedPasskeys(t, "alpha"); fmt.Sprint(got) != fmt.Sprint(passkeyIDs(full...)) {
		t.Fatalf("after enrolment past the cap the record holds %d passkeys, want exactly the %d earlier ones", len(got), cef.PasskeyCap)
	}
	if auth.removed != 2 || len(auth.held) != cef.PasskeyCap {
		t.Fatalf("the authenticator removed %d and holds %d, want the 2 past the cap removed and %d kept", auth.removed, len(auth.held), cef.PasskeyCap)
	}
	if !strings.Contains(poolLogs.String(), "outcome=cap_refused") {
		t.Fatal("the cap refusal left no receipt")
	}

	g := newProfileFixture(t)
	good := syntheticPasskey(t, "alpha.test")
	g.seedPasskeys(t, "alpha", good)
	g.seed(t, "alpha", "COOKIE-ZQ")
	torn := g.binding(t, "alpha")
	torn.openPasskeys = func(root string) (browserMCPPasskeyStore, error) {
		store, err := openBrowserMCPPasskeys(root)
		return tornPasskeys{store, root}, err
	}
	pool, attached, _ = passkeyPool(t, g)
	c = g.open(t, pool, torn)
	c.send(t, profileCall(1, `{"action":"evaluate","script":"cookie.sid=COOKIE-ZQ"}`))
	takeAttached(t, attached).enrol(syntheticPasskey(t, "alpha.test"))
	g.close(t, c)
	if got := g.savedPasskeys(t, "alpha"); len(got) != 1 || got[0] != string(good.CredentialID) {
		t.Fatalf("after an interrupted write the record holds %d passkeys, want the last good one", len(got))
	}
	if got := g.saved(t, "alpha"); len(got) != 1 || got[0] != "sid=COOKIE-ZQ" {
		t.Fatalf("a failed passkey write changed the cookies: %v", got)
	}

	pool, attached, _ = passkeyPool(t, g)
	c = g.open(t, pool, g.binding(t, "alpha"))
	c.send(t, profileCall(1, `{"action":"evaluate","script":"read"}`))
	unreadable := takeAttached(t, attached)
	unreadable.mu.Lock()
	unreadable.failRead = true
	unreadable.mu.Unlock()
	unreadable.enrol(syntheticPasskey(t, "alpha.test"))
	g.close(t, c)
	if got := g.savedPasskeys(t, "alpha"); len(got) != 1 || got[0] != string(good.CredentialID) {
		t.Fatalf("after a failed read the record holds %d passkeys, want the last good one", len(got))
	}

	// A record file far past its bound is refused without reading it whole: its size never sets an allocation.
	g.seedPasskeys(t, "gamma", good)
	if err := os.Truncate(filepath.Join(g.binding(t, "gamma").root, "secure", "passkeys.sealed"), 32<<20); err != nil {
		t.Fatal(err)
	}
	oversized, err := openBrowserMCPPasskeys(g.binding(t, "gamma").root)
	if err != nil {
		t.Fatal(err)
	}
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	_, err = oversized.Load()
	runtime.ReadMemStats(&m1)
	if err == nil || m1.TotalAlloc-m0.TotalAlloc > 4<<20 {
		t.Fatalf("loading a 32 MiB record answered %v after allocating %d bytes, want a refusal within 4 MiB", err, m1.TotalAlloc-m0.TotalAlloc)
	}

	// Saves that time out behind a stalled write leave one writer and one pending snapshot, and the newest snapshot is written last.
	w := newProfileFixture(t)
	stalled := stalledPasskeys{saves: make(chan int, 80), release: make(chan struct{})}
	stalling := w.binding(t, "alpha")
	stalling.openPasskeys = func(string) (browserMCPPasskeyStore, error) { return stalled, nil }
	claimLog, _ := testBootLog()
	claim, err := stalling.claim(claimLog)
	if err != nil {
		t.Fatal(err)
	}
	claim.passkeysAttached(true, 0)
	gone := make(chan struct{})
	close(gone)
	short := func(n int) string {
		return claim.savePasskeys(expiredAfterAdmission{context.Background(), gone}, make([]cef.Passkey, n))
	}
	short(1)
	select {
	case <-stalled.saves:
	case <-time.After(5 * time.Second):
		t.Fatal("the first passkey write did not start within 5 s")
	}
	goroutines := runtime.NumGoroutine()
	for n := 2; n <= 65; n++ {
		if outcome := short(n); outcome != "deadline_write_admitted" {
			t.Fatalf("a save behind a stalled write answered %q, want deadline_write_admitted", outcome)
		}
	}
	if grown := runtime.NumGoroutine() - goroutines; grown > 4 {
		t.Fatalf("64 saves timed out behind a stalled write left %d more goroutines, want one writer and one pending snapshot", grown)
	}
	close(stalled.release)
	claim.close()
	select {
	case n := <-stalled.saves:
		if n != 65 {
			t.Fatalf("after the stall the writer wrote snapshot %d, want only the newest, 65", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the pending snapshot was not written within 5 s of the stall's end")
	}

	h := newProfileFixture(t)
	keyring.MockInitWithError(errors.New("no secret service"))
	defer keyring.MockInit()
	replies, _ := h.serve(t, h.pool(t), h.binding(t, "alpha"), profileCall(1, `{"action":"evaluate","script":"read"}`))
	if r := replies[1]; !r.isError || !strings.Contains(r.text, "sealed store is unavailable") {
		t.Fatalf("with no protected key store the bound call answered %+v, want the unavailable refusal", r)
	}
	if present, _ := filepathGlob(h.profiles, "*", "secure", "passkeys.sealed"); present {
		t.Fatal("a passkey record was written with no protected key")
	}
}

// tornPasskeys leaves a torn staging file beside the record and fails its write, as a crash mid-publication would.
type tornPasskeys struct {
	browserMCPPasskeyStore
	root string
}

func (s tornPasskeys) Save([]cef.Passkey) error {
	_ = os.WriteFile(filepath.Join(s.root, "secure", "passkeys.sealed.tmp-torn"), []byte{1, 2}, 0o600)
	return errors.New("the write was interrupted")
}

// expiredAfterAdmission passes savePasskeys' admission check (Err is nil) and is already done at its wait, so each save times out with no clock involved.
type expiredAfterAdmission struct {
	context.Context
	done chan struct{}
}

func (c expiredAfterAdmission) Done() <-chan struct{} { return c.done }
func (c expiredAfterAdmission) Err() error            { return nil }

// stalledPasskeys is a record whose writes each announce their snapshot's length, then wait for release, as a hung disk would.
type stalledPasskeys struct {
	saves   chan int
	release chan struct{}
}

func (s stalledPasskeys) Load() ([]cef.Passkey, error) { return nil, nil }

func (s stalledPasskeys) Save(passkeys []cef.Passkey) error {
	s.saves <- len(passkeys)
	<-s.release
	return nil
}

func filepathGlob(parts ...string) (bool, error) {
	matches, err := filepath.Glob(filepath.Join(parts...))
	return len(matches) > 0, err
}
