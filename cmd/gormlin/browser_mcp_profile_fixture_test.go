//go:build unix

package main

// browser_mcp_profile_fixture_test.go covers profile storage fixtures.

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/secretstore"
	"github.com/zalando/go-keyring"
)

// profileFixture is one test's profiles root on the real sealed store, whose
// key lives in go-keyring's in-process mock, never the host keychain.
type profileFixture struct {
	profiles string
	data     string
	logs     *lockedBuffer
	exports  chan profileExport // one per bridge export, for the deadline check
	stall    bool               // the bridge's export waits for its deadline
}

// profileExport is one export's start and deadline as the bridge saw them.
type profileExport struct {
	started, deadline time.Time
	bounded           bool
}

func newProfileFixture(t *testing.T) *profileFixture {
	t.Helper()
	keyring.MockInit()
	// On Linux secretstore reaches go-keyring, whose provider MockInit replaced; any other store would be the host's.
	if got := secretstore.Method(); got != "Secret Service" {
		t.Fatalf("secretstore uses %q, want the go-keyring Secret Service path that keyring.MockInit isolates", got)
	}
	profiles := resolvedTempDir(t)
	// A claim needs a profiles root private to its account.
	if err := os.Chmod(profiles, 0o700); err != nil {
		t.Fatal(err)
	}
	return &profileFixture{profiles: profiles, data: resolvedTempDir(t), exports: make(chan profileExport, 8)}
}

func (f *profileFixture) binding(t *testing.T, name string) *browserMCPProfileBinding {
	t.Helper()
	b, err := newBrowserMCPProfileBinding(f.profiles, name)
	if err != nil {
		t.Fatal(err)
	}
	b.pageScripts = true
	return b
}

// seed saves one persistent cookie into name's real sealed jar.
func (f *profileFixture) seed(t *testing.T, name, value string) {
	t.Helper()
	jar, err := openSealedJar(f.binding(t, name).root)
	if err != nil {
		t.Fatalf("open %s's sealed jar: %v", name, err)
	}
	now := time.Now()
	if err := jar.Save([]cef.SecureCookie{{Name: "sid", Value: value, Domain: "example.test", Path: "/", Secure: true,
		Creation: now, Expires: now.Add(24 * time.Hour)}}, now); err != nil {
		t.Fatalf("seed %s: %v", name, err)
	}
}

// saved is name's sealed jar's cookies as name=value, reopened from disk.
func (f *profileFixture) saved(t *testing.T, name string) []string {
	t.Helper()
	jar, err := openSealedJar(f.binding(t, name).root)
	if err != nil {
		t.Fatalf("reopen %s's sealed jar: %v", name, err)
	}
	cookies, err := jar.Load(time.Now())
	if err != nil {
		t.Fatalf("load %s's sealed jar: %v", name, err)
	}
	var out []string
	for _, c := range cookies {
		out = append(out, c.Name+"="+c.Value)
	}
	sort.Strings(out)
	return out
}

// files is every file under the profiles root with its bytes.
func (f *profileFixture) files(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(f.profiles, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		out[path] = string(raw)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// profileCookies is the fake page's cookie bridge: a state key "cookie.<name>"
// is a persistent cookie and "session.<name>" a session cookie, both written by
// an evaluate "<key>=<value>" as the page itself would set them; "expires.<name>"
// is a persistent cookie's end date and "marker.<name>" the profile's marker.
type profileCookies struct {
	c *fakeHeadlessCreation
	f *profileFixture
}

func (p profileCookies) ImportCookies(_ context.Context, cookies []cef.SecureCookie) error {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	for _, c := range cookies {
		if c.Domain == browserMCPMarkerDomain {
			p.c.state["marker."+c.Name] = c.Value
			continue
		}
		p.c.state["cookie."+c.Name] = c.Value
		p.c.state["expires."+c.Name] = c.Expires.Format(time.RFC3339Nano)
	}
	return nil
}

func (p profileCookies) ExportCookies(ctx context.Context) ([]cef.SecureCookie, error) {
	deadline, bounded := ctx.Deadline()
	select {
	case p.f.exports <- profileExport{started: time.Now(), deadline: deadline, bounded: bounded}:
	default: // only the first exports are looked at
	}
	if p.f.stall {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	now := time.Now()
	var out []cef.SecureCookie
	for key, value := range p.c.state {
		c := cef.SecureCookie{Value: value, Domain: "example.test", Path: "/", Secure: true, Creation: now}
		if name, ok := strings.CutPrefix(key, "cookie."); ok {
			c.Name, c.Expires = name, now.Add(24*time.Hour)
			if end, err := time.Parse(time.RFC3339Nano, p.c.state["expires."+name]); err == nil {
				c.Expires = end
			}
		} else if name, ok := strings.CutPrefix(key, "session."); ok {
			c.Name = name
		} else if name, ok := strings.CutPrefix(key, "marker."); ok {
			c.Name, c.Domain = name, browserMCPMarkerDomain
		} else {
			continue
		}
		out = append(out, c)
	}
	return out, nil
}

// pool is a fresh fake pool whose pages carry profileCookies.
func (f *profileFixture) pool(t *testing.T) *headlessBrowsers {
	t.Helper()
	_, pool := f.nativePool(t)
	return pool
}

// nativePool is pool with its fake native, for a test that retires a page itself.
func (f *profileFixture) nativePool(t *testing.T) (*fakeHeadlessNative, *headlessBrowsers) {
	t.Helper()
	native, pool := newFakeHeadlessPool(t)
	// This fixture uses only cookie state, shared with the lease's import and export bridge.
	pool.sibling = func(ctx context.Context, parent headlessCreation, url string) headlessCreation {
		c := native.open(ctx, url).(*fakeHeadlessCreation)
		c.state = parent.(*fakeHeadlessCreation).state
		return c
	}
	pool.cookies = func(creation headlessCreation) (headlessCookieBridge, bool) {
		return profileCookies{c: creation.(*fakeHeadlessCreation), f: f}, true
	}
	return native, pool
}
