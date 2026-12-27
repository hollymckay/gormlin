//go:build linux

package mcpbound

// front_test.go covers engine handoff.

import (
	"bytes"
	"crypto/rand"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Only a front's inherited locked slot and matching credential authorize boot.
func TestBrowserMCPEngineHandoff(t *testing.T) {
	h := t.TempDir()
	for i := range 3 {
		cmd := engine(h)
		var b bytes.Buffer
		cmd.Stderr = &b
		dir, err := admission(fixture(h))
		if err != nil {
			t.Fatal("admission fixture")
		}
		s := slot{dir, 0}
		lock, err := s.lock()
		if err != nil {
			t.Fatal("slot fixture")
		}
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal("pipe fixture")
		}
		if i == 1 {
			other, err := os.CreateTemp(h, "other")
			if err != nil {
				t.Fatal("other fd")
			}
			defer other.Close()
			cmd.ExtraFiles = []*os.File{other, r}
		}
		if i == 2 {
			cmd.ExtraFiles = []*os.File{lock, r}
		}
		if cmd.Start() != nil {
			t.Fatal("engine launch")
		}
		var key [32]byte
		rand.Read(key[:])
		rec := record{identity: identity{"fixture", os.Getpid(), cmd.Process.Pid}, Digest: digest(key[:])}
		saved := s.save(rec)
		if i == 2 {
			key[0] ^= 1
		}
		w.Write(key[:])
		clear(key[:])
		w.Close()
		r.Close()
		err = cmd.Wait()
		lock.Close()
		if saved != nil {
			t.Fatal("record fixture")
		}
		if err == nil || cmd.ProcessState.ExitCode() != 2 || b.String() != denied+"\n" {
			t.Fatal("engine entry did not refuse")
		}
		if _, err := os.Stat(filepath.Join(h, "started")); !os.IsNotExist(err) {
			t.Fatal("boot before admission")
		}
	}
	k := &clock{armed: make(chan chan time.Time, 2)}
	pid(t, launch(t, h, "", k).ask())
}

// A killed front still leaves one disconnect and no live slot.
func TestBrowserMCPStatus(t *testing.T) {
	h := t.TempDir()
	k := &clock{armed: make(chan chan time.Time, 4)}
	for range 2 {
		pid(t, launch(t, h, "", k).ask())
	}
	k.sec.Store(17)
	a := rows(t, h, k)
	if len(a) != 2 || a[0].Owner == a[1].Owner {
		t.Fatal("missing owners")
	}
	for _, v := range a {
		if v.Owner == "" || v.Age != 17 || v.Idle != 17 || v.Count < 1 || v.RSS <= 0 {
			t.Fatal("missing measurements")
		}
	}
	if _, _, e := syscall.Syscall6(syscall.SYS_PRCTL, 36, 1, 0, 0, 0, 0); e != 0 {
		t.Fatal("subreaper")
	}
	defer syscall.Syscall6(syscall.SYS_PRCTL, 36, 0, 0, 0, 0, 0)
	c := launch(t, h, t.TempDir(), nil)
	n := pid(t, c.ask())
	if c.cmd.Process.Kill() != nil {
		t.Fatal("kill front")
	}
	receive(t, c.done)
	c.in.Close()
	c.in = nil
	done := make(chan int, 1)
	go func() { p, _ := syscall.Wait4(n, nil, 0, nil); done <- p }()
	if receive(t, done) != n {
		t.Fatal("engine not reaped")
	}
	if e := exits(t, h); len(e) != 1 || e[0].Reason != "disconnect" || e[0].PID != n || len(rows(t, h, k)) != 2 {
		t.Fatal("lost disconnect")
	}
}
