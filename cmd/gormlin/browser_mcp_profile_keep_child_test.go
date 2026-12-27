//go:build unix

package main

// browser_mcp_profile_keep_child_test.go covers interrupted save fixtures.

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

// parkAt is a child's park at a named step: it says so and waits for the kill.
func parkAt(step string) {
	fmt.Println("at " + step)
	<-time.After(time.Minute) // the parent kills this process long before
	os.Exit(3)
}

type parkHandler struct {
	slog.Handler
	msg, step string
}

func (h parkHandler) Handle(_ context.Context, r slog.Record) error {
	if r.Message == h.msg {
		parkAt(h.step)
	}
	return nil
}

// nthPark parks at the nth record with message msg.
type nthPark struct {
	slog.Handler
	msg, step string
	left      *int
}

func (h nthPark) Handle(_ context.Context, r slog.Record) error {
	if r.Message == h.msg {
		if *h.left--; *h.left == 0 {
			parkAt(h.step)
		}
	}
	return nil
}

// killAt runs a child up to step and kills it there.
func killAt(t *testing.T, step, profiles string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestBrowserMCPProfileKill$")
	cmd.Env = append(os.Environ(), keepChildStep+"="+step, keepChildProfiles+"="+profiles)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	at := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(out)
		for scanner.Scan() {
			if step, ok := strings.CutPrefix(scanner.Text(), "at "); ok {
				at <- step
				return
			}
		}
		at <- "exit"
	}()
	var reached string
	select {
	case reached = <-at:
	case <-time.After(10 * time.Second):
		reached = "timeout"
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if reached != step {
		t.Fatalf("the child stopped at %q, want it to reach %q", reached, step)
	}
}

// forgetStore is what seedForgettable stores.
const forgetStore = "NEAR-ZQ=n SID-ZQ=a SUB-ZQ=b"

// seedForgettable stores cookies under one.test and beside it, with a staged copy, a temporary copy and the run's mark.
func seedForgettable(t *testing.T, b *browserMCPProfileBinding) {
	t.Helper()
	jar, err := b.open(b.root)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	var cookies []cef.SecureCookie
	for _, c := range [][3]string{{"SID-ZQ", "a", "one.test"}, {"SUB-ZQ", "b", ".www.one.test"}, {"NEAR-ZQ", "n", "notone.test"}} {
		cookies = append(cookies, cef.SecureCookie{Name: c[0], Value: c[1], Domain: c[2], Path: "/", Creation: now, Expires: now.Add(time.Hour)})
	}
	if err := jar.Save(cookies, now); err != nil {
		t.Fatal(err)
	}
	plantCopies(t, b)
}

// plantCopies leaves what a killed save leaves, and the mark.
func plantCopies(t *testing.T, b *browserMCPProfileBinding) {
	t.Helper()
	sealed := filepath.Join(b.root, "secure", "cookies.sealed")
	raw, err := os.ReadFile(sealed)
	if err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(b.root, browserMCPStagePrefix+"left", "secure")
	if err := os.MkdirAll(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(stage, "cookies.sealed"), sealed + ".tmp-left", filepath.Join(b.root, browserMCPOpenMark)} {
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// left names which of the store, its copies and the mark are on disk.
func left(b *browserMCPProfileBinding) string {
	var out []string
	for _, name := range []string{browserMCPStagePrefix + "*", "secure/cookies.sealed.tmp-*", "secure/cookies.sealed", browserMCPOpenMark} {
		if found, _ := filepath.Glob(filepath.Join(b.root, filepath.FromSlash(name))); len(found) != 0 {
			out = append(out, name)
		}
	}
	return strings.Join(out, " ")
}

// keepChild saves a new cookie while running and parks at its step.
func keepChild(t *testing.T, step string) {
	b := keyedBinding(t, os.Getenv(keepChildProfiles))
	if order, ok := strings.CutPrefix(step, "forget-"); ok {
		site, msg, nth := "one.test", "browser MCP profile save admitted", 1
		if n, all := strings.CutPrefix(order, "all-"); all {
			site, msg, nth = "all", "browser MCP profile forget removed a file", int(n[0]-'0')
		}
		_, _ = b.forget(site, &browserMCPStayed{}, slog.New(nthPark{Handler: slog.NewTextHandler(io.Discard, nil), msg: msg, step: step, left: &nth}))
		parkAt("no-step")
	}
	tick := make(chan time.Time)
	b.tick = tick
	half := func(stage string, next func() error) error {
		switch step {
		case "half":
			if err := os.WriteFile(filepath.Join(stage, "secure", "cookies.sealed"), []byte{1, 2, 3}, 0o600); err != nil {
				return err
			}
			parkAt(step)
		case "written":
			if err := next(); err != nil {
				return err
			}
			parkAt(step)
		}
		return next()
	}
	stageHook(b, half)
	if step == "stage" {
		open := b.open
		b.open = func(root string) (secureJarStore, error) {
			if root != b.root {
				parkAt(step)
			}
			return open(root)
		}
	}
	msg := map[string]string{"admitted": "browser MCP profile save admitted", "saved": "browser MCP profile saved"}[step]
	_, page := begin(t, &profileFixture{exports: make(chan profileExport, 8)}, b, slog.New(parkHandler{
		Handler: slog.NewTextHandler(io.Discard, nil), msg: msg, step: step}))
	page.set("cookie.sid", "NEW-ZQ")
	if !tickTurn(tick) {
		parkAt("no-turn")
	}
	// A second turn is taken only when the first ended without meeting the step.
	if tickTurn(tick) {
		parkAt("no-step")
	}
	<-time.After(time.Minute)
}
