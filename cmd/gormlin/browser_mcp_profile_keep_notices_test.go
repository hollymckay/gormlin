//go:build unix

package main

// browser_mcp_profile_keep_notices_test.go covers profile notices and lock failures.

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/securejar"
	"github.com/jeffpierce/gormlin/internal/singleinstance"
)

// Class 4: the agent is told each loss once, in its case only, and a bound
// browser says how to treat a sign-in; a store that cannot be read is left alone.
func TestBrowserMCPProfileTold(t *testing.T) {
	const signIn = "may already be signed in"
	for _, bound := range []bool{true, false} {
		if got := (&browserMCPServer{bound: bound}).listedTools()[0].Description; strings.Contains(got, signIn) != bound {
			t.Fatalf("bound %v: the tool description is %q", bound, got)
		}
		if got := (&browserMCPServer{bound: bound}).listedTools()[0].Description; strings.Contains(got, "A downloaded file is kept for the user; you cannot open it.") != bound {
			t.Errorf("bound %v: what the description says of a download is wrong: %q", bound, got)
		}
	}
	f := newProfileFixture(t)
	f.seed(t, "alpha", "GOOD-ZQ")
	b := f.binding(t, "alpha")
	tick := make(chan time.Time)
	b.tick = tick
	sealed := filepath.Join(b.root, "secure", "cookies.sealed")
	before := f.files(t)[sealed]
	ask := func(c *profileConn, id int, arguments string) profileReply {
		t.Helper()
		return profileReplies(t, c.exchange(t, profileCall(id, arguments)))[id]
	}
	enter := func(c *profileConn) profileReply {
		t.Helper()
		r := ask(c, 1, `{"action":"new_tab"}`)
		if r.isError {
			t.Fatalf("new_tab = %+v", r)
		}
		first, _, _ := strings.Cut(r.text, "\n")
		c.tab = tabFromReply(t, first)
		return r
	}
	read := func(c *profileConn, id int) string {
		t.Helper()
		return ask(c, id, `{"tab_id":"`+c.tab+`","action":"evaluate","script":"read"}`).text
	}

	native, pool := f.nativePool(t)
	c := f.open(t, pool, b)
	if r := enter(c); strings.Contains(r.text, browserMCPTextUnclean) {
		t.Fatalf("a first run is told %q", r.text)
	}
	holder := keepPage{profileCookies{c: native.creation(0), f: f}}
	for i := 0; i <= securejar.MaxCookies; i++ {
		holder.set(fmt.Sprintf("cookie.n%d", i), "v")
	}
	// The second turn is taken only after the first has ended.
	if !tickTurn(tick) || !tickTurn(tick) {
		t.Fatal("the running browser takes no saving turn")
	}
	if got := read(c, 2); !strings.Contains(got, browserMCPTextSaveFailed) {
		t.Fatal("the reply after a failed save does not say so")
	}
	if got := read(c, 3); strings.Contains(got, browserMCPTextSaveFailed) {
		t.Fatal("the failed save was told twice")
	}
	f.close(t, c)
	if f.files(t)[sealed] != before {
		t.Fatal("a save over the bound replaced the store")
	}

	c = f.open(t, f.pool(t), f.binding(t, "alpha"))
	if r := enter(c); !strings.Contains(r.text, browserMCPTextUnclean) {
		t.Fatalf("the run after a failed last save is told %q", r.text)
	}
	if got := read(c, 2); strings.Contains(got, browserMCPTextUnclean) || !strings.Contains(got, "GOOD-ZQ") {
		t.Fatalf("the second reply = %q, want the old cookie and no repeat", got)
	}
	f.close(t, c)
	c = f.open(t, f.pool(t), f.binding(t, "alpha"))
	if r := enter(c); strings.Contains(r.text, browserMCPTextUnclean) {
		t.Fatalf("the run after an orderly end is told %q", r.text)
	}
	f.close(t, c)

	if err := os.WriteFile(sealed, []byte("not a sealed file at all, and long enough to be read as one"), 0o600); err != nil {
		t.Fatal(err)
	}
	before = f.files(t)[sealed]
	replies, _ := f.serve(t, f.pool(t), f.binding(t, "alpha"), profileCall(1, `{"action":"new_tab"}`))
	if r := replies[1]; !r.isError || !strings.Contains(r.text, "left unchanged") || !strings.Contains(r.text, "the user must decide") ||
		strings.Contains(r.text, "next call opens") {
		t.Fatalf("an unreadable store answers %+v", r)
	}
	if f.files(t)[sealed] != before {
		t.Fatal("an unreadable store was changed")
	}
}

// Class 3: a claim on a root not made yet holds the root's own lock too, so a
// removed lock file beside the roots admits no second claim; a claim makes nothing in /tmp.
func TestBrowserMCPProfileRootLock(t *testing.T) {
	f := newProfileFixture(t)
	b := f.binding(t, "alpha")
	key := singleinstance.RootKey(b.root)
	shared := filepath.Join("/tmp", fmt.Sprintf("gormlin-ownership-%d", os.Getuid()))
	look := func() string {
		var out []string
		for _, path := range []string{shared, filepath.Join(shared, key+".lock"), filepath.Join("/tmp", "gormlin-"+key+".sock")} {
			_, err := os.Lstat(path)
			out = append(out, fmt.Sprint(err == nil))
		}
		return strings.Join(out, " ")
	}
	before := look()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	first, err := b.claim(quiet)
	if err != nil {
		t.Fatal(err)
	}
	defer first.close()
	if after := look(); after != before {
		t.Fatalf("a claim changed /tmp: %s, was %s", after, before)
	}
	if err := os.Remove(filepath.Join(f.profiles, browserMCPLockDir, key+".lock")); err != nil {
		t.Fatal(err)
	}
	if second, err := b.claim(quiet); err == nil {
		second.close()
		t.Fatal("a second claim got a held profile after its lock file beside the roots was removed")
	}
}
