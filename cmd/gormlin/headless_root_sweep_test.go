package main

// headless_root_sweep_test.go covers root cleanup and storage.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/browser/cef"
)

// Each
// browser-MCP start makes `headless` owner-only and removes at most 8 roots of
// exited processes, oldest first, and nothing else, so a crashed process's
// profile is reclaimed without touching a live one's or leaving it readable.
func TestHeadlessRootSweep(t *testing.T) {
	log, _ := testBootLog()
	state := t.TempDir()
	parent := filepath.Join(state, "headless")
	// A parent another start left open (mode 0755, or on Windows the temp directory's inherited DACL) must be closed before use.
	if err := os.MkdirAll(parent, 0o700); err != nil || os.Chmod(parent, 0o755) != nil {
		t.Fatal(err)
	}
	if err := verifyHeadlessDirPrivate(parent); err == nil {
		t.Fatal("an open headless parent read back as private")
	}
	reaped := exec.Command(os.Args[0], "-test.run=^$")
	if err := reaped.Run(); err != nil {
		t.Fatalf("run the child whose pid is reaped: %v", err)
	}
	dead, live := reaped.ProcessState.Pid(), os.Getpid()
	suffix := func(i int) string { return fmt.Sprintf("%016x", 0xabc000+i) }
	now := time.Now()
	makeRoot := func(name string, age time.Duration) string {
		path := filepath.Join(parent, name)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "Cookies"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// The live root is the oldest entry, so age alone never selects it.
	liveRoot := makeRoot(fmt.Sprintf("%d-%s", live, suffix(99)), 3*time.Hour)
	var deadRoots []string
	for i := range 9 {
		deadRoots = append(deadRoots, makeRoot(fmt.Sprintf("%d-%s", dead, suffix(i)), time.Duration(120-i)*time.Minute))
	}
	kept := []string{liveRoot}
	for _, name := range []string{"abc", "0-" + suffix(20), "-" + suffix(21), fmt.Sprintf("%d-%s", dead, strings.ToUpper(suffix(22))),
		fmt.Sprintf("%d-%s", dead, suffix(23)[1:]), fmt.Sprintf("%d-%sx", dead, suffix(24)), fmt.Sprintf("+%d-%s", dead, suffix(25))} {
		kept = append(kept, makeRoot(name, 4*time.Hour))
	}
	target := filepath.Join(t.TempDir(), "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(parent, fmt.Sprintf("%d-%s", dead, suffix(30)))
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(parent, fmt.Sprintf("%d-%s", dead, suffix(31)))
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	kept = append(kept, link, file, target)
	exists := func(path string) bool { _, err := os.Lstat(path); return err == nil }

	first, err := openHeadlessRoot(state, log)
	if err != nil {
		t.Fatalf("first start: %v", err)
	}
	assertPrivateMode(t, parent)
	for i, path := range deadRoots[:8] {
		if exists(path) {
			t.Errorf("first start kept dead root %d of the 8 oldest", i)
		}
	}
	if !exists(deadRoots[8]) {
		t.Error("first start removed a ninth dead root past its limit of 8")
	}
	for _, path := range kept {
		if !exists(path) {
			t.Errorf("first start removed %s, which is not a dead root", filepath.Base(path))
		}
	}
	second, err := openHeadlessRoot(state, log)
	if err != nil {
		t.Fatalf("second start: %v", err)
	}
	if exists(deadRoots[8]) {
		t.Error("the next start kept the dead root left over by the first start's limit")
	}
	for _, root := range []*headlessRoot{first, second} {
		info, err := os.Lstat(root.path)
		match := headlessRootName.FindStringSubmatch(filepath.Base(root.path))
		if err != nil || !info.IsDir() || match == nil || match[1] != strconv.Itoa(live) || filepath.Dir(root.path) != parent {
			t.Fatalf("allocated root %s (%v) is not a <pid>-<16 hex> directory of this process under headless", filepath.Base(root.path), err)
		}
		assertPrivateMode(t, root.path)
	}
	if first.path == second.path || !exists(first.path) {
		t.Fatal("the second start reused or removed the live first root")
	}
	// A started run that never confirmed shutdown keeps its root; a confirmed one removes only its own.
	second.awaitConfirmation()
	second.releaser(log)()
	if !exists(second.path) {
		t.Fatal("an unconfirmed shutdown removed its root")
	}
	first.awaitConfirmation()()
	first.releaser(log)()
	if exists(first.path) || !exists(second.path) || !exists(liveRoot) {
		t.Fatalf("confirmed release: own removed=%v, sibling kept=%v, live kept=%v; want true, true, true",
			!exists(first.path), exists(second.path), exists(liveRoot))
	}
}

// A browser-MCP run keeps the browser's NetLog, Keychain item and root
// access inside its private root, because anything kept outside it outlives the
// root's removal or lets another account read the profile.
func TestHeadlessRootBrowserStores(t *testing.T) {
	route := cliFlags{noWindow: true, browserMCP: true}
	t.Setenv(cef.EnvNetLog, filepath.Join(t.TempDir(), "inherited-net.json"))
	if err := applyNetLogFlag(route); err != nil || os.Getenv(cef.EnvNetLog) != "" {
		t.Fatalf("browser-MCP run: applyNetLogFlag = %v, %s = %q; want the inherited NetLog destination cleared", err, cef.EnvNetLog, os.Getenv(cef.EnvNetLog))
	}
	for _, c := range []struct {
		name    string
		flags   cliFlags
		goos    string
		mock    bool
		refused bool
	}{
		{"macOS browser-MCP run", route, "darwin", true, false},
		{"macOS windowed launch", cliFlags{}, "darwin", false, false},
		{"macOS plain headless run", cliFlags{noWindow: true}, "darwin", false, false},
		{"macOS explicit flag", cliFlags{browserMockKeychain: true}, "darwin", true, false},
		{"Linux browser-MCP run", route, "linux", false, false},
		{"Windows browser-MCP run", route, "windows", false, false},
		{"Linux explicit flag", cliFlags{browserMockKeychain: true}, "linux", false, true},
	} {
		mock, err := browserMockKeychain(c.flags, c.goos)
		if mock != c.mock || (err != nil) != c.refused {
			t.Errorf("%s: mock Keychain = %v, %v; want %v, refused %v", c.name, mock, err, c.mock, c.refused)
		}
	}
	const owner, other = "S-1-5-21-1-2-3-1001", "S-1-1-0"
	for _, c := range []struct {
		name               string
		dirOwner           string
		present, protected bool
		aces               []headlessACE
		private            bool
	}{
		{"protected owner-only", owner, true, true, []headlessACE{{true, owner}}, true},
		{"owned by another account", other, true, true, []headlessACE{{true, owner}}, false},
		{"no DACL", owner, false, false, nil, false},
		{"inherited entries", owner, true, false, []headlessACE{{true, owner}}, false},
		{"empty DACL", owner, true, true, nil, false},
		{"another account allowed", owner, true, true, []headlessACE{{true, owner}, {true, other}}, false},
		{"owner entry denies", owner, true, true, []headlessACE{{false, owner}}, false},
	} {
		if err := privateDACL(c.dirOwner, c.present, c.protected, c.aces, owner); (err == nil) != c.private {
			t.Errorf("%s: privateDACL = %v, want private %v", c.name, err, c.private)
		}
	}
}
