//go:build linux

package main

// browser_mcp_service_fixture_test.go covers service subprocess fixtures.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/browser/mcpbound"
	"github.com/jeffpierce/gormlin/internal/objects"
)

const (
	serviceChildEnv = "GORMLIN_TEST_SERVICE_CHILD"
	serviceSeedEnv  = "GORMLIN_TEST_SERVICE_SEED"
	serviceSameEnv  = "GORMLIN_TEST_SERVICE_SAME_UID"
	// serviceKey is a marked 32-byte profile key, so any reply or log that carries it is found.
	serviceKey = "KEYMARK-ZQ-0123456789-abcdefghij"
)

// serviceCookies is the child's fake cookie bridge: it records what each run restored, and seeds what the page would set.
type serviceCookies struct {
	c         *fakeHeadlessCreation
	dir, seed string
}

func (s serviceCookies) ImportCookies(_ context.Context, cookies []cef.SecureCookie) error {
	var lines strings.Builder
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	// The marker comes by a call of its own and is not one of the profile's cookies.
	if len(cookies) == 1 && cookies[0].Domain == browserMCPMarkerDomain {
		s.c.state["marker."+cookies[0].Name] = cookies[0].Value
		return nil
	}
	for _, c := range cookies {
		s.c.state["cookie."+c.Name] = c.Value
		lines.WriteString(c.Name + "=" + c.Value + "\n")
	}
	return os.WriteFile(filepath.Join(s.dir, "imported"), []byte(lines.String()), 0o600)
}

func (s serviceCookies) ExportCookies(context.Context) ([]cef.SecureCookie, error) {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	if s.seed != "" {
		s.c.state["cookie.sid"] = s.seed
	}
	now := time.Now()
	var out []cef.SecureCookie
	for key, value := range s.c.state {
		if name, ok := strings.CutPrefix(key, "cookie."); ok {
			out = append(out, cef.SecureCookie{Name: name, Value: value, Domain: "example.test", Path: "/", Secure: true,
				Creation: now, Expires: now.Add(24 * time.Hour)})
		} else if name, ok := strings.CutPrefix(key, "marker."); ok {
			out = append(out, cef.SecureCookie{Name: name, Value: value, Domain: browserMCPMarkerDomain, Path: "/", Secure: true})
		}
	}
	return out, nil
}

// serviceChild is the service's process, front or engine, with production's entry and composition and a fake CEF.
func serviceChild(dir string) int {
	accountHome = func(int) (string, error) { return os.Getenv("HOME"), nil }
	if os.Getenv(serviceSameEnv) == "" {
		browserMCPSelfUID = func() int { return os.Getuid() + 1 }
	}
	browserMCPEngine = func(Gate) (headlessBrowser, browserMCPCompose) {
		start := func(context.Context, cef.Options) (headlessHost, error) { return imageFakeHost{}, nil }
		return headlessBrowser{start: start}, func(_ headlessHost, dataRoot string, log *slog.Logger) (browserMCPWorker, error) {
			native := &fakeHeadlessNative{opened: make(chan *fakeHeadlessCreation, 2*headlessMaxBrowsers)}
			store := &objects.Store{Root: filepath.Join(dataRoot, "objects")}
			pool := newHeadlessBrowsers(nil, browserMCPWiring(log), store, log)
			pool.open, pool.page = native.open, native.page
			// A real creation ticket has the WebAuthn hook that a bound page needs.
			recordWebAuthnPages(pool)
			pool.sibling = func(ctx context.Context, parent headlessCreation, url string) headlessCreation {
				c := native.open(ctx, url).(*fakeHeadlessCreation)
				c.state = parent.(*fakeHeadlessCreation).state
				return c
			}
			pool.cookies = func(creation headlessCreation) (headlessCookieBridge, bool) {
				return serviceCookies{c: creation.(*fakeHeadlessCreation), dir: dir, seed: os.Getenv(serviceSeedEnv)}, true
			}
			return browserMCPWorker{workers: pool, store: store}, nil
		}
	}
	if len(os.Args) > 1 && os.Args[1] == "--browser-mcp-engine" {
		end, err := mcpbound.Accept(accountHome)
		if err != nil {
			return exitUsage
		}
		admittedEngine = true
		code := run(os.Args[2:], os.Stdout, os.Stderr, Gate{}, nil)
		end(code == exitOK)
		return code
	}
	code, _ := browserLinuxEntry(os.Stdout, os.Stderr)
	return code
}

// serviceRun is one service's folders, all made by the test, its own arguments and its process attributes.
type serviceRun struct {
	dir, home, state, creds string
	args                    []string
	attr                    *syscall.SysProcAttr
}

func newServiceRun(t *testing.T) serviceRun {
	t.Helper()
	dir := resolvedTempDir(t)
	s := serviceRun{dir: dir, home: filepath.Join(dir, "home"), state: filepath.Join(dir, "state-dir"), creds: filepath.Join(dir, "creds"),
		args: []string{"--browser-mcp-profile=alpha"}}
	for _, d := range []string{s.home, s.state, s.creds} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(s.creds, browserMCPKeyName), []byte(serviceKey), 0o400); err != nil {
		t.Fatal(err)
	}
	return s
}

// serve is one connection through the launch guard and the front over a socket, as
// the socket unit starts it: the replies, what the first page restored, everything
// logged and the exit. stop sends SIGTERM to the front alone in place of the end of input.
func (s serviceRun) serve(t *testing.T, seed string, stop bool, requests ...string) (wire, imported, logged string, exit error) {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	mine, theirs := os.NewFile(uintptr(fds[0]), "client"), os.NewFile(uintptr(fds[1]), "service")
	conn, err := net.FileConn(mine)
	mine.Close()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = os.Remove(filepath.Join(s.dir, "imported"))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"--no-window", "--browser-mcp", "--browser-mcp-dir=" + s.home}, s.args...)...)
	cmd.SysProcAttr = s.attr
	bus := browserMCPBusDisabled
	cmd.Env = append(browserMCPChildEnv(s.dir, &bus), serviceChildEnv+"="+s.dir, serviceSeedEnv+"="+seed,
		browserMCPStateEnv+"="+s.state, browserMCPCredentialsEnv+"="+s.creds)
	var stderr bytes.Buffer
	cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = s.home, theirs, theirs, &stderr, 5*time.Second
	err = cmd.Start()
	theirs.Close()
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	replies := bufio.NewReader(conn)
	for _, r := range requests {
		if _, err := io.WriteString(conn, r); err != nil {
			break
		}
		line, err := replies.ReadString('\n')
		wire += line
		if err != nil {
			break
		}
	}
	if stop {
		_ = cmd.Process.Signal(syscall.SIGTERM)
	} else {
		_ = conn.(*net.UnixConn).CloseWrite()
	}
	rest, _ := io.ReadAll(io.LimitReader(replies, 1<<20))
	exit = cmd.Wait()
	raw, _ := os.ReadFile(filepath.Join(s.dir, "imported"))
	return wire + string(rest), string(raw), stderr.String(), exit
}

// assertNoMark fails when text carries the marked key in any common encoding, or one of the other marks.
func assertNoMark(t *testing.T, where, text string, marks ...string) {
	t.Helper()
	for _, mark := range append(marks, serviceKey, base64.StdEncoding.EncodeToString([]byte(serviceKey)), hex.EncodeToString([]byte(serviceKey))) {
		if strings.Contains(text, mark) {
			t.Fatalf("%s carries %q", where, mark)
		}
	}
}
