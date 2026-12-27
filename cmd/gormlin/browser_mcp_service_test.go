//go:build linux

package main

// browser_mcp_service_test.go covers profile service access.

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

// Class 3: a sign-in's lasting cookie is in the next run's first page, after a
// client's disconnect and after a service stop.
func TestBrowserMCPProfileService(t *testing.T) {
	s := newServiceRun(t)
	list := `{"jsonrpc":"2.0","id":9,"method":"tools/list"}` + "\n"
	for _, tc := range []struct {
		seed, want string
		stop       bool
	}{
		{seed: "KEPT-ZQ"},
		{want: "sid=KEPT-ZQ\n"},
		{seed: "STOPPED-ZQ", want: "sid=KEPT-ZQ\n", stop: true},
		{want: "sid=STOPPED-ZQ\n"},
	} {
		// The client naming another profile selects nothing: only the unit's argument does.
		wire, imported, logged, exit := s.serve(t, tc.seed, tc.stop, list,
			profileInit(1, `{"protocolVersion":"2025-06-18","clientInfo":{"name":"beta"},"_meta":{"profile":"beta"}}`),
			profileCall(2, `{"action":"new_tab","profile":"beta"}`), profileCall(3, `{"action":"new_tab"}`))
		if exit != nil || imported != tc.want || profileReplies(t, wire)[3].isError {
			t.Fatalf("run %+v: exit %v, restored %q, wire %q\n%s", tc, exit, imported, wire, logged)
		}
		if first, _, _ := strings.Cut(wire, "\n"); !strings.Contains(first, `"navigate"`) || strings.Contains(strings.ToLower(first), "evaluate") {
			t.Fatalf("a bound browser's tool list = %s, want no evaluate", first)
		}
		assertNoMark(t, "the wire", wire, "KEPT-ZQ", "STOPPED-ZQ", s.state)
		assertNoMark(t, "the log", logged, "KEPT-ZQ", "STOPPED-ZQ")
	}
	if entries, err := os.ReadDir(filepath.Join(s.state, "profiles")); err != nil || len(entries) != 2 || entries[0].Name() != browserMCPLockDir || entries[1].Name() != "alpha" {
		t.Fatalf("the service's profiles = %v (%v), want the lock folder and alpha", entries, err)
	}
	err := filepath.WalkDir(s.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() || strings.HasPrefix(path, s.creds) || path == filepath.Join(s.dir, "imported") {
			return err
		}
		raw, err := os.ReadFile(path)
		assertNoMark(t, path, string(raw), "KEPT-ZQ", "STOPPED-ZQ")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Class 6: the profile is served only to a Unix socket whose peer is another account, and refused before an engine starts.
func TestBrowserMCPProfilePeer(t *testing.T) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	near, far := os.NewFile(uintptr(fds[0]), "near"), os.NewFile(uintptr(fds[1]), "far")
	defer near.Close()
	defer far.Close()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if err := checkBrowserMCPPeer(near, os.Getuid()+1, false); err != nil {
		t.Fatalf("a peer of another account is refused: %v", err)
	}
	if checkBrowserMCPPeer(near, os.Getuid(), false) == nil || checkBrowserMCPPeer(r, os.Getuid()+1, false) == nil {
		t.Fatal("a peer of the same account or a pipe is accepted")
	}
	if checkBrowserMCPPeer(near, os.Getuid()+1, true) == nil {
		t.Error("a peer inside the wall is accepted with the switch on")
	}
	// The kernel's "no peer" is pid 0 with uid -1, which the uint32 field holds as 4294967295.
	const own, other, none = 1000, 65534, 4294967295
	for _, tc := range []struct {
		pid     int32
		uid     uint32
		outside bool
		want    bool
		what    string
	}{
		{0, other, true, true, "a client outside the wall is refused"},
		{0, own, true, false, "the own account is accepted from outside"},
		{0, none, true, false, "a socket without a peer is accepted with the switch on"},
		{7, other, true, false, "a visible peer is accepted with the switch on"},
		{0, other, false, false, "pid 0 is accepted with the switch off"},
		{0, none, false, false, "a socket without a peer is accepted with the switch off"},
		{7, own, false, false, "the own account is accepted"},
		{7, other, false, true, "another account is refused"},
	} {
		if got := browserMCPPeerOther(unix.Ucred{Pid: tc.pid, Uid: tc.uid}, own, tc.outside); got != tc.want {
			t.Errorf("%s: pid %d, uid %d", tc.what, tc.pid, tc.uid)
		}
	}
	// In a user and process namespace of its own, the front reads this process's pid as 0.
	t.Run("outside", func(t *testing.T) {
		attr := &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWUSER | syscall.CLONE_NEWPID,
			UidMappings: []syscall.SysProcIDMap{{ContainerID: os.Getuid(), HostID: os.Getuid(), Size: 1}},
			GidMappings: []syscall.SysProcIDMap{{ContainerID: os.Getgid(), HostID: os.Getgid(), Size: 1}}}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		probe := exec.CommandContext(ctx, os.Args[0], "-test.run=^$")
		probe.SysProcAttr = attr
		if err := probe.Run(); err != nil {
			t.Skipf("no user and process namespace here: %v", err)
		}
		s := newServiceRun(t)
		s.attr = attr
		hello := profileInit(1, `{"protocolVersion":"2025-06-18"}`)
		if wire, _, logged, exit := s.serve(t, "", false, hello); exit == nil || wire != "" {
			t.Errorf("switch off, pid 0: exit %v, wire %q, log %q", exit, wire, logged)
		}
		s.args = append(s.args, "--browser-mcp-peer-outside")
		if wire, _, logged, exit := s.serve(t, "", false, hello); !strings.Contains(wire, `"protocolVersion"`) {
			t.Errorf("switch on, pid 0: exit %v, wire %q, log %q", exit, wire, logged)
		}
	})
	usage := newServiceRun(t)
	usage.args = []string{"--browser-mcp-peer-outside"}
	var status *exec.ExitError
	if wire, _, logged, exit := usage.serve(t, "", false); !errors.As(exit, &status) || status.ExitCode() != exitUsage || wire != "" {
		t.Errorf("the switch without a profile: exit %v, wire %q, log %q", exit, wire, logged)
	}

	t.Setenv(serviceSameEnv, "1")
	s := newServiceRun(t)
	wire, _, logged, exit := s.serve(t, "", false, profileCall(1, `{"action":"new_tab"}`))
	if exit == nil || wire != "" || !strings.Contains(logged, "serves only a Unix socket from another account") {
		t.Fatalf("the same account: exit %v, wire %q, log %q", exit, wire, logged)
	}
	if _, err := os.Stat(filepath.Join(s.home, ".cache", "gormlin-browser-mcp")); !os.IsNotExist(err) {
		t.Fatalf("an engine slot was made before the peer check: %v", err)
	}
}

// Class 6: an unsafe store or a missing or misshapen key refuses the claim and writes nothing; a wrong key leaves the store as it is.
func TestBrowserMCPProfileDisk(t *testing.T) {
	f := newProfileFixture(t)
	s := newServiceRun(t)
	f.profiles = s.state
	t.Setenv(browserMCPStateEnv, s.state)
	t.Setenv(browserMCPCredentialsEnv, s.creds)
	key := filepath.Join(s.creds, browserMCPKeyName)
	bind := func() *browserMCPProfileBinding {
		b, err := browserMCPServiceBinding("alpha", nil)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	setKey := func(value string) {
		_ = os.Remove(key)
		if value != "" {
			if err := os.WriteFile(key, []byte(value), 0o400); err != nil {
				t.Fatal(err)
			}
		}
	}
	b := bind()
	log, logs := testBootLog()
	claim, err := b.claim(log)
	if err != nil {
		t.Fatalf("a private store with its key is refused: %v\n%s", err, logs)
	}
	now := time.Now()
	if err := claim.jar.Save([]cef.SecureCookie{{Name: "sid", Value: "DISK-ZQ", Domain: "example.test", Path: "/",
		Creation: now, Expires: now.Add(time.Hour)}}, now); err != nil {
		t.Fatal(err)
	}
	claim.close()
	if checkBrowserMCPProfileDisk(s.state, b.root, uint32(os.Getuid())+1) == nil {
		t.Fatal("a store of another owner is accepted")
	}
	before := f.files(t)
	refused := func(what string) {
		t.Helper()
		if c, err := bind().claim(log); err == nil {
			c.close()
			t.Fatalf("%s: the claim is accepted", what)
		}
		if after := f.files(t); len(after) != len(before) {
			t.Fatalf("%s: a refused claim wrote under the state directory", what)
		}
	}
	data := filepath.Join(b.root, "secure", "cookies.sealed")
	for path, modes := range map[string][2]fs.FileMode{s.state: {0o750, 0o700}, b.root: {0o755, 0o700}, filepath.Join(filepath.Dir(b.root), browserMCPLockDir): {0o755, 0o700}, data: {0o640, 0o600}} {
		if err := os.Chmod(path, modes[0]); err != nil {
			t.Fatal(err)
		}
		refused("a wider mode on " + filepath.Base(path))
		if err := os.Chmod(path, modes[1]); err != nil {
			t.Fatal(err)
		}
	}
	for what, value := range map[string]string{"no key": "", "31 bytes": serviceKey[:31], "33 bytes": serviceKey + "x"} {
		setKey(value)
		refused(what)
	}
	setKey(strings.Repeat("w", browserMCPKeyLen))
	replies, wire := f.serve(t, f.pool(t), bind(), profileCall(1, `{"action":"new_tab"}`))
	if !replies[1].isError {
		t.Fatalf("a wrong key served a page: %q", wire)
	}
	if after := f.files(t); after[data] != before[data] || before[data] == "" {
		t.Fatal("a wrong key changed the store")
	}
	assertNoMark(t, "the refusals", wire+logs.String()+f.logs.String(), "DISK-ZQ", s.state)
}
