//go:build unix

package main

// browser_mcp_profile_keep_fixture_test.go covers sign-in persistence fixtures.

import (
	"bytes"
	"context"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/sealedfile"
	"github.com/jeffpierce/gormlin/internal/securejar"
)

const (
	keepChildStep     = "GORMLIN_TEST_KEEP_STEP"
	keepChildProfiles = "GORMLIN_TEST_KEEP_PROFILES"
)

// keepPage is one bound page's cookies as the fake bridge holds them.
type keepPage struct {
	profileCookies
}

func newKeepPage(f *profileFixture) keepPage {
	return keepPage{profileCookies{c: &fakeHeadlessCreation{state: map[string]string{}}, f: f}}
}

func (p keepPage) set(key, value string) {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	p.c.state[key] = value
}

func (p keepPage) drop(keys ...string) {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	for _, key := range keys {
		delete(p.c.state, key)
	}
}

// lose is the engine losing its whole list, the marker included.
func (p keepPage) lose() {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	clear(p.c.state)
}

func (p keepPage) get(key string) string {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	return p.c.state[key]
}

// begin claims b, restores a new page and starts its running saves.
func begin(t *testing.T, f *profileFixture, b *browserMCPProfileBinding, log *slog.Logger) (*browserMCPProfileClaim, keepPage) {
	t.Helper()
	claim, err := b.claim(log)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	page := newKeepPage(f)
	if err := claim.restore(context.Background(), page); err != nil {
		t.Fatalf("restore: %v", err)
	}
	claim.start(page)
	return claim, page
}

// end is the orderly end: the last save, then the lock's release.
func end(claim *browserMCPProfileClaim, page headlessCookieBridge) {
	ctx, cancel := context.WithTimeout(context.Background(), browserMCPProfileExportTimeout)
	defer cancel()
	claim.export(ctx, page)
	claim.close()
}

// keptAt is name=value of every stored cookie that has not ended at at.
func (f *profileFixture) keptAt(t *testing.T, b *browserMCPProfileBinding, at time.Time) string {
	t.Helper()
	open := b.open
	if open == nil {
		open = openSealedJar
	}
	jar, err := open(b.root)
	if err != nil {
		t.Fatal(err)
	}
	cookies, err := jar.Load(at)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range cookies {
		out = append(out, c.Name+"="+c.Value)
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

// keyedBinding is a profile sealed under a fixed key, so two processes open one store.
func keyedBinding(t *testing.T, profiles string) *browserMCPProfileBinding {
	t.Helper()
	b, err := newBrowserMCPProfileBinding(profiles, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	b.pageScripts = true
	key := bytes.Repeat([]byte{7}, 32)
	b.sealed = func(root, name string) (*sealedfile.File, error) { return sealedfile.OpenKey(root, name, key) }
	b.open = func(root string) (secureJarStore, error) {
		file, err := b.sealed(root, "cookies")
		if err != nil {
			return nil, err
		}
		return sealedJar{jar: securejar.With(file)}, nil
	}
	b.openPasskeys = func(root string) (browserMCPPasskeyStore, error) {
		file, err := b.sealed(root, browserMCPPasskeyName)
		if err != nil {
			return nil, err
		}
		return sealedPasskeys{file: file}, nil
	}
	return b
}

// hookJar runs around one staged save.
type hookJar struct {
	secureJarStore
	save func(next func() error) error
}

func (j hookJar) Save(cookies []cef.SecureCookie, now time.Time) error {
	return j.save(func() error { return j.secureJarStore.Save(cookies, now) })
}

// stageHook wraps every staged jar of b, never the claim's own.
func stageHook(b *browserMCPProfileBinding, hook func(stage string, next func() error) error) {
	open := b.open
	if open == nil {
		open = openSealedJar
	}
	b.open = func(root string) (secureJarStore, error) {
		jar, err := open(root)
		if err != nil || root == b.root {
			return jar, err
		}
		return hookJar{secureJarStore: jar, save: func(next func() error) error { return hook(root, next) }}, nil
	}
}

// stallFirst holds b's first staged save until release is closed.
func stallFirst(b *browserMCPProfileBinding) (entered, release chan struct{}) {
	entered, release = make(chan struct{}), make(chan struct{})
	var once sync.Once
	stageHook(b, func(_ string, next func() error) error {
		once.Do(func() {
			close(entered)
			<-release
		})
		return next()
	})
	return entered, release
}

// logAt closes hit at the first record with message msg.
func logAt(msg string) (*slog.Logger, chan struct{}) {
	base, _ := testBootLog()
	hit := make(chan struct{})
	return slog.New(profileLogSignal{Handler: base.Handler(), msg: msg, hit: hit, once: &sync.Once{}}), hit
}

func await(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal(what)
	}
}

// tickTurn hands the saver one turn and reports whether it was taken.
func tickTurn(tick chan time.Time) bool {
	select {
	case tick <- time.Time{}:
		return true
	case <-time.After(time.Second):
		return false
	}
}
