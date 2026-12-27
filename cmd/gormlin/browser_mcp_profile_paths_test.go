//go:build unix

package main

// browser_mcp_profile_paths_test.go covers profile path and log checks.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A profiles root whose path holds glob
// metacharacters sweeps only its own stale stages: another root that the
// pattern would match keeps its stage, which only that root's lock holder may remove.
func TestBrowserMCPProfileLiteralSweep(t *testing.T) {
	f := newProfileFixture(t)
	parent := resolvedTempDir(t)
	own, other := filepath.Join(parent, "p[ab]"), filepath.Join(parent, "pa")
	ownStage, otherStage := filepath.Join(own, "alpha", "stage-stale"), filepath.Join(other, "alpha", "stage-active")
	for _, dir := range []string{ownStage, otherStage} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	binding, err := newBrowserMCPProfileBinding(own, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	binding.pageScripts = true
	replies, _ := f.serve(t, f.pool(t), binding, profileCall(1, `{"action":"evaluate","script":"read"}`))
	if replies[1].isError {
		t.Fatalf("the call failed: %+v", replies[1])
	}
	if _, err := os.Stat(otherStage); err != nil {
		t.Fatalf("another profiles root's stage %s was removed by a sweep of %s: %v", otherStage, own, err)
	}
	if _, err := os.Stat(ownStage); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the claimed root's stale stage survived its sweep: %v", err)
	}
}

// A profiles root that is a symlink into the
// run's transient data root is refused before any lock or jar is made there,
// because the run's cleanup may delete that root and the jar with it.
func TestBrowserMCPProfileTransientAlias(t *testing.T) {
	f := newProfileFixture(t)
	inside := filepath.Join(f.data, "persist")
	if err := os.Mkdir(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(resolvedTempDir(t), "profiles")
	if err := os.Symlink(inside, alias); err != nil {
		t.Fatal(err)
	}
	binding, err := newBrowserMCPProfileBinding(alias, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = f.run(f.pool(t), binding, strings.NewReader(profileCall(1, `{"action":"evaluate","script":"cookie.sid=ALIAS-ZQ"}`)), io.Discard)
	if err == nil {
		t.Fatal("a profiles root aliased into the transient data root was accepted, want the outside-the-data-root refusal")
	}
	if entries, err := os.ReadDir(inside); err != nil || len(entries) != 0 {
		t.Fatalf("the transient data root holds %d profile entries (%v), want none", len(entries), err)
	}
}

// A profile that cannot be locked or opened is
// refused on the wire, and neither the server log nor the pool log carries
// the store's path from the underlying error, only a fixed failure category.
func TestBrowserMCPProfileFailureLog(t *testing.T) {
	f := newProfileFixture(t)
	for _, tc := range []struct {
		name, cause string
		bind        func(*browserMCPProfileBinding)
	}{
		{"open", "cause=sealed_store_unavailable", func(b *browserMCPProfileBinding) {
			b.open = func(root string) (secureJarStore, error) {
				return nil, fmt.Errorf("open %s: permission denied", filepath.Join(root, "secure", "cookies.key"))
			}
		}},
		{"lock", "cause=lock_unavailable", func(b *browserMCPProfileBinding) {
			if err := os.WriteFile(b.root, []byte("not a directory"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		binding := f.binding(t, "fail-"+tc.name)
		tc.bind(binding)
		pool := f.pool(t)
		poolLog, poolLogs := testBootLog()
		pool.log = poolLog
		replies, wire := f.serve(t, pool, binding, profileCall(1, `{"action":"evaluate","script":"read"}`))
		if r := replies[1]; !r.isError {
			t.Fatalf("%s: a call on an unavailable profile answered %+v, want a refusal", tc.name, r)
		}
		for where, text := range map[string]string{"wire": wire, "server log": f.logs.String(), "pool log": poolLogs.String()} {
			if strings.Contains(text, f.profiles) {
				t.Fatalf("%s: the %s carries the store path", tc.name, where)
			}
		}
		if !strings.Contains(poolLogs.String(), tc.cause) {
			t.Fatalf("%s: the pool log has no %q failure category", tc.name, tc.cause)
		}
	}
}

// resolvedTempDir is t.TempDir with its symlinks resolved, so a temp root under a symlinked /tmp is not itself an alias.
func resolvedTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}
