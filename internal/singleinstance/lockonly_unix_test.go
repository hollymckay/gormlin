//go:build darwin || linux

package singleinstance

import (
	"bufio"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	lockOnlyRootEnv = "GORMLIN_TEST_LOCK_ROOT"
	lockOnlyDirEnv  = "GORMLIN_TEST_LOCK_DIR"
)

// lockOnlyFolders is a private parent holding a root that exists and a lock folder that does not yet.
func lockOnlyFolders(t *testing.T) (root, lockDir string) {
	t.Helper()
	parent := filepath.Join(t.TempDir(), "profiles")
	root = filepath.Join(parent, "alpha")
	for _, dir := range []string{parent, root} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return root, filepath.Join(parent, ".locks")
}

// Class 1: a claim refuses a second one, from another process with another TMPDIR too, until its holder dies; it takes no name under /tmp.
func TestLockOnlyClaimHeldAcrossProcesses(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	if root := os.Getenv(lockOnlyRootEnv); root != "" {
		holder, err := AcquireLock(root, os.Getenv(lockOnlyDirEnv), log)
		if err != nil || !holder.Primary() {
			t.Fatalf("child claim: %v", err)
		}
		os.Stdout.WriteString("held\n")
		_, _ = io.Copy(io.Discard, io.LimitReader(os.Stdin, 1))
		return
	}
	root, lockDir := lockOnlyFolders(t)
	child := exec.Command(os.Args[0], "-test.run=^TestLockOnlyClaimHeldAcrossProcesses$")
	child.Env = append(os.Environ(), lockOnlyRootEnv+"="+root, lockOnlyDirEnv+"="+lockDir, "TMPDIR="+t.TempDir())
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stdin.Close()
		_ = child.Process.Kill()
		_ = child.Wait()
	})
	lines := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(io.LimitReader(stdout, 1<<12)).ReadString('\n')
		lines <- line
	}()
	select {
	case line := <-lines:
		if strings.TrimSpace(line) != "held" {
			t.Fatalf("the child did not claim: %q", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the child did not claim within 5 s")
	}
	second, err := AcquireLock(root, lockDir, log)
	if err != nil || second.Role() != RoleSecondary {
		t.Fatalf("a claim while another process holds it: role %q, %v", second.Role(), err)
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
	third, err := AcquireLock(root, lockDir, log)
	if err != nil || !third.Primary() {
		t.Fatalf("a claim after the holder was killed: role %q, %v", third.Role(), err)
	}
	defer third.Close()
	names := third.Names()
	if _, err := os.Stat(filepath.Join(lockDir, names.Key+".lock")); err != nil || names.Mutex != "" || names.Pipe != "" {
		t.Fatalf("the claim's names = %+v (%v), want its lock in %s, named to no log, and no socket", names, err, lockDir)
	}
}

// Class 6: a lock folder, or its parent, that is not private to this account refuses the claim and nothing is written.
func TestLockOnlyRefusesUnsafeFolder(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	refused := func(what, root, lockDir, mustStayEmpty string) {
		t.Helper()
		holder, err := AcquireLock(root, lockDir, log)
		if err == nil {
			_ = holder.Close()
			t.Fatalf("%s: the claim is accepted", what)
		}
		if entries, err := os.ReadDir(mustStayEmpty); err != nil || len(entries) != 0 {
			t.Fatalf("%s: the refused claim wrote %v (%v)", what, entries, err)
		}
	}

	root, lockDir := lockOnlyFolders(t)
	if err := os.Mkdir(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(lockDir, 0o755); err != nil {
		t.Fatal(err)
	}
	refused("a lock folder of mode 0755", root, lockDir, lockDir)

	root, lockDir = lockOnlyFolders(t)
	target := t.TempDir()
	if err := os.Chmod(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, lockDir); err != nil {
		t.Fatal(err)
	}
	refused("a lock folder that is a symlink", root, lockDir, target)

	// The root is absent here, so the parent stays empty unless the folder is made.
	parent := filepath.Join(t.TempDir(), "profiles")
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	refused("a parent of mode 0755", filepath.Join(parent, "alpha"), filepath.Join(parent, ".locks"), parent)
}

// Class 1: the root's own lock, which a windowed host takes too, and the lock folder's claim refuse each other on an existing root.
func TestLockOnlyAndRootLockExclude(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	root, lockDir := lockOnlyFolders(t)
	// The builder's /tmp is read-only, so the root's lock file is taken directly, as Acquire takes it.
	rootLock := Names{Mutex: filepath.Join(root, LegacyLockFilename)}
	held, owned, err := lockRoot(rootLock, true)
	if err != nil || !owned {
		t.Fatalf("take the root's lock: owned %v, %v", owned, err)
	}
	holder, err := AcquireLock(root, lockDir, log)
	if err == nil {
		_ = holder.Close()
		t.Fatal("a claim on a root whose own lock is held is accepted")
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	holder, err = AcquireLock(root, lockDir, log)
	if err != nil || !holder.Primary() {
		t.Fatalf("claim after the root's lock was freed: %v", err)
	}
	defer holder.Close()
	if file, owned, err := lockRoot(rootLock, true); err != nil || owned {
		if file != nil {
			_ = file.Close()
		}
		t.Fatalf("the root's lock while the claim is held: owned %v, %v", owned, err)
	}
}
