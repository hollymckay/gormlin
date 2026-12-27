//go:build linux

package mcpbound

// front_bounds_test.go covers idle and request limits.

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Class 2: idle retirement allows a clean stop but a missing record cannot prevent a bounded restart.
func TestBrowserMCPIdleBound(t *testing.T) {
	h := t.TempDir()
	k := &clock{armed: make(chan chan time.Time, 8), stop: make(chan time.Duration, 3), fire: make(chan time.Time, 1)}
	t.Setenv("PARK", "yes")
	c := launch(t, h, "", k)
	for _, p := range [][2]string{{"{", `"code":-32700`}, {`{"jsonrpc":"2.0","id":2,"method":"x"}`, `"code":-32601`}} {
		c.send(p[0])
		s := c.read()
		if !strings.Contains(s, p[1]) || !(strings.Contains(s, "parse error: the line is not JSON") || strings.Contains(s, `method not found: \"x\"`)) {
			t.Fatal("wrong local answer")
		}
	}
	if len(rows(t, h, k)) != 0 {
		t.Fatal("early engine")
	}
	c.send(strings.Replace(call, `"browser"`, `"browser","arguments":"wait"`, 1))
	if !strings.Contains(c.read(), `"ask"`) {
		t.Fatal("lost server request")
	}
	k.sec.Store(130)
	if len(k.armed) != 0 || len(rows(t, h, k)) != 1 {
		t.Fatal("pending call retired")
	}
	c.send(`{"jsonrpc":"2.0","id":7,"result":{}}`)
	old := pid(t, c.read())
	timer := receive(t, k.armed)
	k.sec.Store(1029)
	if a := rows(t, h, k); len(a) != 1 || a[0].Idle != 899 {
		t.Fatal("not live at 899")
	}
	k.sec.Store(1030)
	select {
	case timer <- k.now():
	case <-time.After(5 * time.Second):
		t.Fatal("idle timer not consumed")
	}
	c.send(call)
	if !strings.Contains(c.read(), "stopping") {
		t.Fatal("not stopping")
	}
	duration := receive(t, k.stop)
	if rows(t, h, k)[0].PID != old || syscall.Kill(old, syscall.SIGTERM) != nil {
		t.Fatal("shutdown release")
	}
	s := c.read()
	if !strings.Contains(s, `"content":[{"text":"`+restart) && !strings.Contains(s, `"content":[{"type":"text","text":"`+restart) {
		t.Fatal("restart notice not first")
	}
	if n := pid(t, s); n == old || rows(t, h, k)[0].PID != n || syscall.Kill(old, 0) != syscall.ESRCH {
		t.Fatal("old engine survived")
	}
	if a := exits(t, h); len(a) != 1 || a[0].Reason != "idle" || !a[0].Clean {
		t.Fatal("idle end missing")
	}
	if duration != StopBudget {
		t.Fatalf("stop timer %s, want %s", duration, StopBudget)
	}
	parked := pid(t, s)
	select {
	case receive(t, k.armed) <- k.now():
	case <-time.After(5 * time.Second):
		t.Fatal("second idle timer not consumed")
	}
	if !strings.Contains(c.read(), "stopping") || receive(t, k.stop) != StopBudget {
		t.Fatal("restart did not get the stop budget")
	}
	fd, err := unix.PidfdOpen(parked, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	dir, err := admission(fixture(h))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove((slot{dir, 0}).path(".json")); err != nil {
		t.Fatal(err)
	}
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	if n, err := unix.Poll(fds, 0); err != nil || n != 0 {
		t.Fatal("engine exited before the budget")
	}
	c.send(call)
	k.fire <- k.now()
	until := time.Now().Add(4 * time.Second)
	for {
		n, err := unix.Poll(fds, int(max(0, time.Until(until).Milliseconds())))
		if err == unix.EINTR && time.Now().Before(until) {
			continue
		}
		if err == nil && n == 1 {
			break
		}
		_ = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0)
		t.Fatal("engine survived the budget without its record")
	}
	if next := pid(t, c.read()); next == parked || syscall.Kill(parked, 0) != syscall.ESRCH {
		t.Fatal("restart before the parked engine was reaped")
	}
	c.close()
	if d := receive(t, k.stop); d != StopBudget {
		t.Errorf("disconnect timer %s, want %s", d, StopBudget)
	}
}

// Class 5: a fourth front cannot take a slot until the previous engine's children are gone.
func TestBrowserMCPCountBound(t *testing.T) {
	for _, winner := range []int{2, 3} {
		t.Run(fmt.Sprint(winner), func(t *testing.T) {
			h := t.TempDir()
			k := &clock{armed: make(chan chan time.Time, 8)}
			var c [4]*client
			var live []int
			reaping, drained := make(chan struct{}), make(chan struct{})
			var reaps int
			c[0] = launch(t, h, "", k, func(f *Front) {
				f.Reap = func() error {
					reaps++
					if reaps == 1 {
						close(reaping)
						select {
						case <-drained:
						case <-time.After(5 * time.Second):
							return fmt.Errorf("missing drain release")
						}
					}
					return nil
				}
			})
			c[1] = launch(t, h, "", k)
			for i := range 2 {
				live = append(live, pid(t, c[i].ask()))
			}
			held, release := make(chan bool, 1), make(chan bool, 1)
			c[winner] = launch(t, h, "", k, func(f *Front) {
				command := f.Command
				f.Command = func() *exec.Cmd {
					held <- true
					select {
					case <-release:
					case <-time.After(5 * time.Second):
						t.Error("missing release")
					}
					return command()
				}
			})
			c[5-winner] = launch(t, h, "", k)
			c[winner].send(call)
			receive(t, held)
			loser := c[5-winner]
			reply := loser.ask()
			release <- true
			if !refused(reply) {
				t.Fatal("fourth not refused")
			}
			live = append(live, pid(t, c[winner].read()))
			a := rows(t, h, k)
			if len(a) != 3 || exits(t, h)[0].Reason != "count" {
				t.Fatal("count fact")
			}
			for i, n := range live {
				if a[i].PID != n || syscall.Kill(n, 0) != nil {
					t.Fatal("eviction")
				}
			}
			c[0].in.Close()
			c[0].in = nil
			select {
			case <-reaping:
				reply := loser.ask()
				close(drained)
				if !refused(reply) {
					t.Error("fourth front admitted during reap")
				}
				if err := receive(t, c[0].done); err != nil {
					t.Fatal(err)
				}
			case err := <-c[0].done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("missing retirement")
			}
			if reaps != 1 {
				t.Fatalf("reaps = %d, want 1", reaps)
			}
			pid(t, loser.ask())
		})
	}
	t.Run("cache", func(t *testing.T) {
		h := t.TempDir()
		started := 0
		for range 2 {
			base := t.TempDir()
			for range 3 {
				if s := launch(t, h, base, nil).ask(); !refused(s) {
					pid(t, s)
					started++
				}
			}
		}
		if started != 3 {
			t.Fatalf("engines started: %d, want 3", started)
		}
	})
	for _, link := range []bool{true, false} {
		h := t.TempDir()
		dir := filepath.Join(h, ".cache/gormlin-browser-mcp")
		if os.Mkdir(filepath.Dir(dir), 0700) != nil {
			t.Fatal("cache")
		}
		if link {
			if os.Symlink(h, dir) != nil {
				t.Fatal("link")
			}
		} else {
			if os.Mkdir(dir, 0755) != nil || os.Chmod(dir, 0755) != nil {
				t.Fatal("mode")
			}
		}
		f := Front{Home: fixture(h)}
		if err := f.Run(strings.NewReader(""), io.Discard); err == nil || !strings.Contains(err.Error(), "gormlin-browser-mcp") {
			t.Fatal("unsafe admission not refused")
		}
	}
}
