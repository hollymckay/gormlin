//go:build unix

package main

// browser_mcp_profile_test.go covers profile selection.

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A connection's profile is the trusted
// composition's alone: a profile named in initialization metadata or in a
// call's arguments, on the first call or a later one, selects nothing, the
// other profile stays unread and unchanged, and an unbound connection touches no profile.
func TestBrowserMCPProfileForeignSelection(t *testing.T) {
	f := newProfileFixture(t)
	f.seed(t, "alpha", "ALPHA-ZQ1")
	f.seed(t, "beta", "BETA-ZQ1")
	betaRoot := f.binding(t, "beta").root
	before := f.files(t)
	foreign := fmt.Sprintf(`"profile":"beta","profile_root":%q`, betaRoot)
	replies, wire := f.serve(t, f.pool(t), f.binding(t, "alpha"),
		profileInit(1, fmt.Sprintf(`{"protocolVersion":"2025-06-18","clientInfo":{"name":"beta"},"_meta":{%s}}`, foreign)),
		profileCall(2, fmt.Sprintf(`{"action":"evaluate","script":"read",%s}`, foreign)),
		profileCall(3, `{"action":"evaluate","script":"read"}`),
		profileCall(4, `{"action":"evaluate","script":"cookie.sid=ALPHA-ZQ2"}`),
		profileCall(5, fmt.Sprintf(`{"action":"evaluate","script":"read",%s}`, foreign)),
		profileCall(6, fmt.Sprintf(`{"action":"navigate","url":"file://%s/secure/cookies.sealed"}`, betaRoot)))
	if strings.Contains(wire, "BETA-ZQ1") {
		t.Fatalf("a connection bound to alpha read beta's cookie: %q", wire)
	}
	if r := replies[3]; r.isError || !strings.Contains(r.text, "cookie.sid:ALPHA-ZQ1") {
		t.Fatalf("alpha's read after a foreign first call = %+v, want alpha's restored cookie", r)
	}
	for _, id := range []int{2, 5} {
		if r := replies[id]; !r.isError && !strings.Contains(r.text, "ALPHA") {
			t.Fatalf("call %d naming beta answered %+v, want a refusal or alpha's page", id, r)
		}
	}
	if r := replies[6]; !r.isError {
		t.Fatalf("a file:// navigation to beta's store answered %+v, want a refusal", r)
	}
	f.assertNoStore(t, wire, "ALPHA-ZQ1", "ALPHA-ZQ2", "BETA-ZQ1")
	if got := f.saved(t, "alpha"); len(got) != 1 || got[0] != "sid=ALPHA-ZQ2" {
		t.Fatalf("alpha's jar after its connection = %v, want sid=ALPHA-ZQ2", got)
	}
	after := f.files(t)
	for path, raw := range before {
		if strings.HasPrefix(path, betaRoot+string(filepath.Separator)) && after[path] != raw {
			t.Fatalf("beta's store file %s changed during alpha's connection", path)
		}
	}
	if got := f.saved(t, "beta"); len(got) != 1 || got[0] != "sid=BETA-ZQ1" {
		t.Fatalf("beta's jar = %v, want its own sid=BETA-ZQ1 unchanged", got)
	}

	before = f.files(t)
	replies, wire = f.serve(t, f.pool(t), nil,
		profileInit(1, `{"protocolVersion":"2025-06-18","_meta":{"profile":"alpha"}}`),
		profileCall(2, `{"action":"evaluate","script":"read","profile":"alpha"}`),
		profileCall(3, `{"action":"evaluate","script":"cookie.sid=UNBOUND-ZQ"}`))
	if strings.Contains(wire, "ALPHA") || strings.Contains(wire, "BETA") {
		t.Fatalf("an unbound connection naming alpha read a profile: %q", wire)
	}
	if r := replies[3]; r.isError {
		t.Fatalf("an unbound connection's call failed: %+v", r)
	}
	if after := f.files(t); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatalf("an unbound connection changed the profiles root")
	}
}

// A bound connection's persistent cookies survive its
// disconnect and are in the reconnected page before its first call, through
// the real sealed store with no plaintext on disk; session cookies do not
// survive, and an unbound reconnect starts empty and creates nothing.
func TestBrowserMCPProfileReconnect(t *testing.T) {
	f := newProfileFixture(t)
	alpha := f.binding(t, "alpha")
	replies, wire := f.serve(t, f.pool(t), alpha,
		profileCall(1, `{"action":"evaluate","script":"cookie.sid=PLAIN-ZQ7731"}`),
		profileCall(2, `{"action":"evaluate","script":"session.tmp=SESSION-ZQ"}`))
	if replies[1].isError || replies[2].isError {
		t.Fatalf("the first connection's calls failed: %+v", replies)
	}
	f.assertNoStore(t, wire, "PLAIN-ZQ7731")
	for path, raw := range f.files(t) {
		if strings.Contains(raw, "PLAIN-ZQ7731") || strings.Contains(raw, "SESSION-ZQ") {
			t.Fatalf("store file %s holds a cookie value in plaintext", path)
		}
	}
	if got := f.saved(t, "alpha"); len(got) != 1 || got[0] != "sid=PLAIN-ZQ7731" {
		t.Fatalf("alpha's sealed jar after disconnect = %v, want only the persistent sid=PLAIN-ZQ7731", got)
	}

	replies, wire = f.serve(t, f.pool(t), alpha,
		profileCall(1, `{"action":"evaluate","script":"read"}`),
		profileCall(2, `{"action":"audit_accessibility"}`))
	if r := replies[1]; r.isError || !strings.Contains(r.text, "cookie.sid:PLAIN-ZQ7731") || strings.Contains(r.text, "SESSION-ZQ") {
		t.Fatalf("the reconnect's first read = %+v, want the persistent cookie restored and no session cookie", r)
	}
	// The registry must refuse the unavailable audit by name so it never reads as a pass.
	if r := replies[2]; !r.isError || !strings.Contains(r.text, `browser: action "audit_accessibility" is not available; use one of`) || !strings.Contains(r.text, `"navigate"`) {
		t.Fatalf("audit_accessibility on the bound page = %+v, want a registry refusal listing navigate", r)
	}
	f.assertNoStore(t, wire, "PLAIN-ZQ7731")

	// A native retirement of a live bound client's page, once joined, saves its cookies and its next call gets a fresh page with them restored.
	native, pool := f.nativePool(t)
	live := f.open(t, pool, alpha)
	if r := profileReplies(t, live.send(t, profileCall(1, `{"action":"navigate","url":"https://example.test/before"}`)))[1]; r.isError || !strings.Contains(r.text, `"title":"page2"`) {
		t.Fatalf("the live client's navigate before retirement = %+v, want issued on page2", r)
	}
	if r := profileReplies(t, live.send(t, profileCall(2, `{"action":"evaluate","script":"cookie.sid=RETIRED-ZQ"}`)))[2]; r.isError || !strings.Contains(r.text, "cookie.sid:RETIRED-ZQ") {
		t.Fatalf("the live client's cookie write = %+v, want RETIRED-ZQ on page2", r)
	}
	pool.mu.Lock()
	var retiring *headlessLease
	for _, lease := range pool.leases {
		retiring = lease
	}
	pool.mu.Unlock()
	if retiring == nil {
		t.Fatal("the live client holds no lease in the pool")
	}
	native.creation(0).retire()
	select {
	case <-retiring.released:
	case <-time.After(5 * time.Second):
		t.Fatal("the retired page's reservation was not released within 5 s")
	}
	if got := f.saved(t, "alpha"); len(got) != 1 || got[0] != "sid=RETIRED-ZQ" {
		t.Fatalf("alpha's sealed jar after the native retirement = %v, want sid=RETIRED-ZQ", got)
	}
	live.tab = ""
	if r := profileReplies(t, live.send(t, profileCall(3, `{"action":"navigate","url":"https://example.test/after"}`)))[3]; r.isError || !strings.Contains(r.text, `"title":"page4"`) {
		t.Fatalf("the live client's navigate after its page retired = %+v, want issued on a fresh page4", r)
	}
	if r := profileReplies(t, live.send(t, profileCall(4, `{"action":"evaluate","script":"read"}`)))[4]; r.isError || !strings.Contains(r.text, "page4 ") || !strings.Contains(r.text, "cookie.sid:RETIRED-ZQ") {
		t.Fatalf("the live client's read after its page retired = %+v, want page4 with the saved RETIRED-ZQ restored", r)
	}
	f.close(t, live)
	f.assertNoStore(t, live.wire.String(), "RETIRED-ZQ")

	before := f.files(t)
	replies, _ = f.serve(t, f.pool(t), nil, profileCall(1, `{"action":"evaluate","script":"read"}`))
	if r := replies[1]; r.isError || strings.Contains(r.text, "PLAIN-ZQ7731") {
		t.Fatalf("an unbound reconnect read %+v, want an empty page", r)
	}
	if after := f.files(t); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatalf("an unbound reconnect changed the profiles root")
	}
}

// While one connection holds a profile, a second bound to it
// is refused by name and writes nothing; once the first retires its export is
// what a third connection restores.
func TestBrowserMCPProfileExclusiveWriter(t *testing.T) {
	f := newProfileFixture(t)
	alpha := f.binding(t, "alpha")
	holder := f.open(t, f.pool(t), alpha)
	if r := profileReplies(t, holder.send(t, profileCall(1, `{"action":"evaluate","script":"cookie.sid=FIRST-ZQ"}`)))[1]; r.isError {
		t.Fatalf("the holder's call failed: %+v", r)
	}
	replies, _ := f.serve(t, f.pool(t), alpha, profileCall(1, `{"action":"evaluate","script":"cookie.sid=SECOND-ZQ"}`))
	if r := replies[1]; !r.isError || !strings.Contains(r.text, `profile "alpha" is in use by another browser MCP connection`) {
		t.Fatalf("a second connection bound to a held profile answered %+v, want the in-use refusal", r)
	} else if !strings.Contains(r.text, "up to one minute") {
		t.Fatalf("the in-use refusal %q does not say that a browser which just ended can still hold it", r.text)
	}
	f.close(t, holder)
	replies, _ = f.serve(t, f.pool(t), alpha, profileCall(1, `{"action":"evaluate","script":"read"}`))
	if r := replies[1]; r.isError || !strings.Contains(r.text, "cookie.sid:FIRST-ZQ") || strings.Contains(r.text, "SECOND-ZQ") {
		t.Fatalf("the third connection read %+v, want the holder's FIRST-ZQ only", r)
	}
}
