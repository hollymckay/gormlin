//go:build unix

package main

// browser_mcp_profile_keep_kill_test.go covers profile crash recovery.

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Class 3: a kill at each write of a running save leaves the old store up to the
// rename and the new one after it, whole, with no stage, and the next run says it once.
func TestBrowserMCPProfileKill(t *testing.T) {
	if step := os.Getenv(keepChildStep); step != "" {
		keepChild(t, step)
		return
	}
	for _, tc := range []struct{ step, want string }{
		{"stage", "OLD-ZQ"}, {"half", "OLD-ZQ"}, {"written", "OLD-ZQ"}, {"admitted", "OLD-ZQ"}, {"saved", "NEW-ZQ"},
	} {
		t.Run(tc.step, func(t *testing.T) {
			f := newProfileFixture(t)
			b := keyedBinding(t, f.profiles)
			claim, page := begin(t, f, b, slog.New(slog.NewTextHandler(io.Discard, nil)))
			page.set("cookie.sid", "OLD-ZQ")
			end(claim, page)

			killAt(t, tc.step, f.profiles)

			claim, page = begin(t, f, b, slog.New(slog.NewTextHandler(io.Discard, nil)))
			defer claim.close()
			if got := page.get("cookie.sid"); got != tc.want {
				t.Fatalf("after a kill at %s the next run holds %q, want %q", tc.step, got, tc.want)
			}
			if stages, _ := filepath.Glob(filepath.Join(b.root, browserMCPStagePrefix+"*")); len(stages) != 0 {
				t.Fatalf("stages remain after the next claim: %v", stages)
			}
			if got := claim.notices(true); len(got) != 1 || got[0] != browserMCPTextUnclean {
				t.Fatalf("the run after a kill is told %q, want the unclean text", got)
			}
			if got := claim.notices(true); len(got) != 0 {
				t.Fatalf("the unclean text was told twice: %q", got)
			}
		})
	}
	// A kill during forget leaves the store whole or gone, and a second order finishes it.
	for _, tc := range []struct {
		step, site, atKill, after, kept string
	}{
		{"forget-site", "one.test", "stage-* secure/cookies.sealed open", "secure/cookies.sealed open", "NEAR-ZQ=n"},
		{"forget-all-1", "all", "secure/cookies.sealed.tmp-* secure/cookies.sealed open", "", ""},
		{"forget-all-2", "all", "secure/cookies.sealed open", "", ""},
		{"forget-all-3", "all", "open", "", ""},
	} {
		t.Run(tc.step, func(t *testing.T) {
			f := newProfileFixture(t)
			b := keyedBinding(t, f.profiles)
			seedForgettable(t, b)
			killAt(t, tc.step, f.profiles)
			if got := left(b); got != tc.atKill {
				t.Fatalf("after the kill the disk holds %q, want %q", got, tc.atKill)
			}
			if strings.Contains(tc.atKill, "secure/cookies.sealed ") {
				if got := f.keptAt(t, b, time.Now()); got != forgetStore {
					t.Fatalf("after the kill the store holds %q", got)
				}
			}
			if _, err := b.forget(tc.site, &browserMCPStayed{}, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
				t.Fatalf("the second order: %v", err)
			}
			if got := left(b); got != tc.after {
				t.Fatalf("after the second order the disk holds %q, want %q", got, tc.after)
			}
			if got := f.keptAt(t, b, time.Now()); got != tc.kept {
				t.Fatalf("after the second order the store holds %q, want %q", got, tc.kept)
			}
		})
	}
}
