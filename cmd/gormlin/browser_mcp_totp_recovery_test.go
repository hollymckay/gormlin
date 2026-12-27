//go:build linux

package main

// browser_mcp_totp_recovery_test.go covers interrupted authenticator writes.

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zalando/go-keyring"
)

// totpParked runs before and after around the real write, so a test can stop an add at either point.
type totpParked struct {
	browserMCPTOTPSealed
	before, after func()
}

func (p totpParked) Write(plain []byte) error {
	p.before()
	err := p.browserMCPTOTPSealed.Write(plain)
	p.after()
	return err
}

const totpChildEnv = "GORMLIN_TEST_TOTP_PARK"

// Class 3: a process killed before or after the record's rename leaves the whole old or the whole new accounts.
func TestBrowserMCPTOTPKill(t *testing.T) {
	if point := os.Getenv(totpChildEnv); point != "" {
		keyring.MockInit() // no path of the child may reach a host secret store
		b := totpBinding(t, "work")
		claim, err := b.claim(slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		store, err := claim.totp()
		if err != nil {
			t.Fatal(err)
		}
		park := func(at string) func() {
			return func() {
				if at == point {
					fmt.Println("totp-parked")
					_, _ = io.Copy(io.Discard, os.Stdin) // ends only by the kill, or with the parent
					os.Exit(3)
				}
			}
		}
		store.file = totpParked{store.file, park("before"), park("after")}
		totpAdd(t, store, "new")
		park("returned")()
		t.Fatal("the add did not park")
	}
	for point, want := range map[string]string{"before": "old", "after": "old new", "returned": "old new"} {
		t.Run(point, func(t *testing.T) {
			f := newTOTPFixture(t)
			claim, store := totpClaim(t, f, "work")
			totpAdd(t, store, "old")
			claim.close()
			child := exec.Command(os.Args[0], "-test.run=^TestBrowserMCPTOTPKill$")
			child.Env = append(os.Environ(), totpChildEnv+"="+point)
			stdin, err := child.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer stdin.Close()
			stdout, err := child.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			parked := make(chan bool, 1)
			go func() {
				lines := bufio.NewScanner(io.LimitReader(stdout, 64<<10))
				for lines.Scan() {
					if lines.Text() == "totp-parked" {
						parked <- true
						return
					}
				}
				parked <- false
			}()
			ok := false
			select {
			case ok = <-parked:
			case <-time.After(5 * time.Second):
			}
			_ = child.Process.Kill()
			_ = child.Wait()
			if !ok {
				t.Fatal("the child did not park in its add")
			}
			_, reopened := totpClaim(t, f, "work")
			if got := totpLabels(t, reopened); got != want {
				t.Errorf("accounts %q, want %q", got, want)
			}
			if point != "returned" {
				return
			}
			if account, err := reopened.lookup(browserMCPTOTPHandle{Issuer: "Site", Label: "new"}); err != nil || account.URI != totpURI("12345678901234567890", "Site", "new", "") {
				t.Errorf("the key after the kill differs: %v", err)
			}
			reopened.claim.close()
			rig := totpRigOn(t, f)
			rig.clock.set(int(time.Now().Unix())) // the child stamped the real time
			if first := rig.connect(t, "work").first; !strings.Contains(first, `issuer "Site" label "new" for site.test, set up less than an hour ago`) {
				t.Errorf("the next connection does not name the account: %q", first)
			}
		})
	}
}

// totpHeld reports whether another connection is refused work's profile.
func totpHeld(t *testing.T) bool {
	t.Helper()
	claim, err := totpBinding(t, "work").claim(slog.New(slog.DiscardHandler))
	if err != nil {
		return true
	}
	claim.close()
	return false
}

// Class 1: a profile closed during an enrolment stays refused until the write ends, whatever other writer ends first.
func TestBrowserMCPTOTPCloseDuringAdd(t *testing.T) {
	f := newTOTPFixture(t)
	claim, store := totpClaim(t, f, "work")
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	store.file = totpParked{store.file, func() { close(entered); <-release }, func() {}}
	go func() {
		_, err := store.add("https://site.test", totpURI("12345678901234567890", "Site", "me", ""))
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the add did not reach its write")
	}
	claim.close()
	if !totpHeld(t) {
		t.Errorf("close freed the profile under a running enrolment")
	}
	claim.writePasskeys() // a passkey writer ending
	if !totpHeld(t) {
		t.Errorf("the passkey writer's end freed the profile under a running enrolment")
	}
	claim.gate <- struct{}{}
	claim.free() // a cookie save ending
	if !totpHeld(t) {
		t.Errorf("a cookie save's end freed the profile under a running enrolment")
	}
	claim.mu.Lock()
	claim.passkeyWriting = true
	claim.mu.Unlock()
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("the admitted enrolment: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the add did not end")
	}
	if !totpHeld(t) {
		t.Errorf("the enrolment's end freed the profile under a running passkey writer")
	}
	claim.writePasskeys()
	if totpHeld(t) {
		t.Errorf("the profile stayed held after its last writer ended")
	}
}

// Class 1: an enrolment after close is refused and writes nothing.
func TestBrowserMCPTOTPAddAfterClose(t *testing.T) {
	f := newTOTPFixture(t)
	claim, store := totpClaim(t, f, "work")
	totpAdd(t, store, "old")
	before := totpSealedBytes(t, f, "work")
	claim.close()
	if _, err := store.add("https://site.test", totpURI("12345678901234567890", "Site", "late", "")); err == nil {
		t.Errorf("an enrolment after close succeeded")
	}
	if !bytes.Equal(before, totpSealedBytes(t, f, "work")) {
		t.Errorf("an enrolment after close wrote the record")
	}
}

// Class 3: an enrolment whose rename cannot be made durable tells the agent not to confirm it at the site.
func TestBrowserMCPTOTPUnsynced(t *testing.T) {
	f := newTOTPFixture(t)
	_, store := totpClaim(t, f, "work")
	secure := filepath.Join(f.binding(t, "work").root, "secure")
	// The folder gone after the write makes its sync fail, under any account.
	store.file = totpParked{store.file, func() {}, func() {
		if err := os.Rename(secure, secure+"-gone"); err != nil {
			t.Error(err)
		}
	}}
	handle, err := store.add("https://site.test", totpURI("12345678901234567890", "Site", "me", ""))
	if !errors.Is(err, errBrowserMCPTOTPUnsynced) || handle.Label != "me" {
		t.Errorf("an account that stands is not told apart: %+v, %v", handle, err)
	}
	if err == nil || !strings.Contains(err.Error(), "may not last") || !strings.Contains(err.Error(), "do not confirm it at the site") {
		t.Errorf("unsynced enrolment: %v", err)
	}
}
