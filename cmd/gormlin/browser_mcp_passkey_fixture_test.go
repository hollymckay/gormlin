//go:build linux

package main

// browser_mcp_passkey_fixture_test.go covers passkey storage fixtures.

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"strings"
	"sync"
	"testing"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

// fakePasskeys is a fake page's authenticator: the test enrols into it as the page would.
type fakePasskeys struct {
	mu       sync.Mutex
	held     []cef.Passkey
	verified bool
	changed  chan struct{}
	removed  int
	closed   bool
	failRead bool
}

func (a *fakePasskeys) Passkeys(context.Context) ([]cef.Passkey, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.failRead {
		return nil, cef.ErrPasskeys
	}
	return append([]cef.Passkey(nil), a.held...), nil
}

func (a *fakePasskeys) Remove(_ context.Context, id []byte) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i, p := range a.held {
		if string(p.CredentialID) == string(id) {
			a.held = append(a.held[:i], a.held[i+1:]...)
			a.removed++
			return nil
		}
	}
	return cef.ErrPasskeys
}

func (a *fakePasskeys) Changed() <-chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.changed
}

func (a *fakePasskeys) Close(context.Context) {
	a.mu.Lock()
	a.closed = true
	a.mu.Unlock()
}

// enrol adds passkeys as the page's ceremony would and signals the change.
func (a *fakePasskeys) enrol(passkeys ...cef.Passkey) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.held = append(a.held, passkeys...)
	close(a.changed)
	a.changed = make(chan struct{})
}

// passkeyPool is the profile fixture's fake pool whose first pages get fake authenticators, each sent on attached.
func passkeyPool(t *testing.T, f *profileFixture) (*headlessBrowsers, chan *fakePasskeys, *lockedBuffer) {
	t.Helper()
	pool := f.pool(t)
	// The claim logs through the pool's logger; the fixture's pool discards it, so it gets its own buffer.
	var logs *lockedBuffer
	pool.log, logs = testBootLog()
	attached := make(chan *fakePasskeys, 4)
	pool.passkeys = func(headlessCreation) (headlessPasskeyAttach, bool) {
		return func(_ context.Context, verified bool, passkeys []cef.Passkey) (headlessPasskeys, error) {
			a := &fakePasskeys{held: append([]cef.Passkey(nil), passkeys...), verified: verified, changed: make(chan struct{})}
			attached <- a
			return a, nil
		}, true
	}
	return pool, attached, logs
}

func takeAttached(t *testing.T, attached chan *fakePasskeys) *fakePasskeys {
	t.Helper()
	select {
	case a := <-attached:
		return a
	case <-time.After(5 * time.Second):
		t.Fatal("no authenticator was attached within 5 s")
		return nil
	}
}

// syntheticPasskey is a fresh P-256 credential for rp, harmless outside the test.
func syntheticPasskey(t *testing.T, rp string) cef.Passkey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	return cef.Passkey{CredentialID: id, Discoverable: true, RPID: rp, PrivateKey: pkcs8, UserHandle: []byte("u1"), SignCount: 1}
}

func (f *profileFixture) seedPasskeys(t *testing.T, name string, passkeys ...cef.Passkey) {
	t.Helper()
	store, err := openBrowserMCPPasskeys(f.binding(t, name).root)
	if err != nil {
		t.Fatalf("open %s's sealed passkeys: %v", name, err)
	}
	if err := store.Save(passkeys); err != nil {
		t.Fatalf("seed %s's passkeys: %v", name, err)
	}
}

// savedPasskeys is name's sealed passkey record reopened from disk, as credential ids.
func (f *profileFixture) savedPasskeys(t *testing.T, name string) []string {
	t.Helper()
	store, err := openBrowserMCPPasskeys(f.binding(t, name).root)
	if err != nil {
		t.Fatalf("reopen %s's sealed passkeys: %v", name, err)
	}
	passkeys, err := store.Load()
	if err != nil {
		t.Fatalf("load %s's sealed passkeys: %v", name, err)
	}
	var ids []string
	for _, p := range passkeys {
		ids = append(ids, string(p.CredentialID))
	}
	return ids
}

func passkeyIDs(passkeys ...cef.Passkey) []string {
	var ids []string
	for _, p := range passkeys {
		ids = append(ids, string(p.CredentialID))
	}
	return ids
}

// assertNoPasskey fails when the wire, the log or a store file carries a credential's key or id in any encoding.
func (f *profileFixture) assertNoPasskey(t *testing.T, wire string, passkeys ...cef.Passkey) {
	t.Helper()
	files := f.files(t)
	for _, p := range passkeys {
		for _, field := range [][]byte{p.PrivateKey, p.CredentialID} {
			for _, form := range []string{string(field), base64.StdEncoding.EncodeToString(field), base64.RawURLEncoding.EncodeToString(field)} {
				if strings.Contains(wire, form) || strings.Contains(f.logs.String(), form) {
					t.Fatal("the wire or the server log carries a passkey's key or credential id")
				}
				for path, raw := range files {
					if strings.Contains(raw, form) {
						t.Fatalf("store file %s holds a passkey's key or credential id in plaintext", path)
					}
				}
			}
		}
	}
}
