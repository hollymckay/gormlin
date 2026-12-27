//go:build linux

package main

// browser_mcp_passkey_child_test.go covers native ceremony subprocess.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/egress"
	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/secretstore"
	"github.com/zalando/go-keyring"
	"log/slog"
)

// The native ceremony runs in re-executed children, because CEF starts once per process and the restart is a new one.
const passkeyChildEnv = "GORMLIN_TEST_PASSKEY_CHILD"

// init keeps a child's main goroutine on the process's main thread, which Bootstrap and the Views loop need.
func init() {
	if os.Getenv(passkeyChildEnv) != "" {
		runtime.LockOSThread()
	}
}

// TestMain runs a native child only after package initialization, because a
// CEF thread's call into Go waits until main's init has finished (go1.26
// runtime/cgocall.go#cgocallbackg1 waits on main_init_done); a child run from
// init stalls every page read and its own shutdown.
func TestMain(m *testing.M) {
	if dir := os.Getenv(serviceChildEnv); dir != "" {
		os.Exit(serviceChild(dir))
	}
	spec := os.Getenv(passkeyChildEnv)
	if spec == "" {
		os.Exit(m.Run())
	}
	rc, err := cef.Bootstrap(os.Getenv("GORMLIN_CEF_DIR"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "passkey child: bootstrap:", err)
		os.Exit(2)
	}
	if rc >= 0 {
		os.Exit(rc)
	}
	code := 2
	if err := cef.RunMainThread(func() error { code = runPasskeyChild(spec); return nil }); err != nil {
		fmt.Fprintln(os.Stderr, "passkey child: main thread:", err)
		code = 2
	}
	fmt.Fprintln(os.Stderr, "passkey child: stage=exit code", code)
	os.Exit(code)
}

// passkeyStep is one tools/call, or with Native a navigation of the session's
// page outside the face: the face's deny_private preflight refuses every
// loopback address by design, and the fake relying party is on loopback.
// wait reads the page's status until its ceremony settles.
type passkeyStep struct {
	Arguments string `json:"arguments"`
	Native    string `json:"native"`
	Wait      bool   `json:"wait"`
}

type passkeyChildSpec struct {
	Profiles, Data, Profile, Keyring, Result string
	Verify                                   bool
	NativeAuthenticator                      bool
	Steps                                    []passkeyStep
}

type passkeyChildResult struct {
	Replies  []profileReply `json:"-"`
	Texts    []string
	Errors   []bool
	Statuses []string
	Wire     string
	Log      string
	Retired  bool
	RunError string
}

// passkeyKeyring is the isolated fake keyring the children share: go-keyring's in-process mock, seeded from and saved to one scratch file.
func passkeyKeyringLoad(path string) {
	keyring.MockInit()
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var items map[string][]byte
	_ = json.Unmarshal(raw, &items)
	for id, secret := range items {
		_ = keyring.Set(secretstore.KeyringService, id, string(secret))
	}
}

func passkeyKeyringSave(path, profiles string) error {
	// []byte values marshal as base64: a raw key is not UTF-8, and a string value would come back with U+FFFD in place of its bytes.
	items := map[string][]byte{}
	keys, _ := filepath.Glob(filepath.Join(profiles, "*", "secure", "*.key"))
	for _, k := range keys {
		raw, err := os.ReadFile(k)
		if err != nil {
			return err
		}
		id := strings.TrimPrefix(strings.TrimSpace(string(raw)), "gormsec1:keyring:")
		if secret, err := keyring.Get(secretstore.KeyringService, id); err == nil {
			items[id] = []byte(secret)
		}
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

type nativeAuthenticatorHook struct{}

func (nativeAuthenticatorHook) Close(context.Context) {}

// runPasskeyChild is one --browser-mcp connection on a real CEF host through
// runBrowserMCP and the production pool, so the page is an AgentCreationTicket
// and its authenticator the production ticket's; it differs from
// cefBrowserMCPWorker in the destination policy, because the fake relying party
// is on loopback, and in the authenticator switch, which passkeyTicketBridge turns on.
func runPasskeyChild(specPath string) int {
	var spec passkeyChildSpec
	raw, err := os.ReadFile(specPath)
	if err != nil || json.Unmarshal(raw, &spec) != nil {
		fmt.Fprintln(os.Stderr, "passkey child: spec unreadable")
		return 2
	}
	passkeyKeyringLoad(spec.Keyring)
	binding, err := newBrowserMCPProfileBinding(spec.Profiles, spec.Profile)
	if err != nil {
		return 2
	}
	binding.userVerification, binding.pageScripts = spec.Verify, true
	log, logs := testBootLog()
	if !spec.NativeAuthenticator {
		handler := diag.New(slog.NewJSONHandler(logs, nil))
		handler.HoldBelowFloor(diag.DefaultBootHoldLimit)
		log = slog.New(handler)
	}
	opened := make(chan *cef.AgentCreationTicket, 1)
	var page *cef.AgentCreationTicket
	compose := func(host headlessHost, dataRoot string, log *slog.Logger) (browserMCPWorker, error) {
		store := &objects.Store{Root: filepath.Join(dataRoot, "objects")}
		wiring := &browserWiring{log: log, readSnaps: newBrowserReadSnapshots(log), egress: &egress.Guard{Log: log,
			Security: func() seam.SecurityConfig { return seam.SecurityConfig{} }}}
		pool := newHeadlessBrowsers(host.(*cef.Host), wiring, store, log)
		pool.passkeys = passkeyTicketBridge
		if spec.NativeAuthenticator {
			// Only the virtual authenticator proof needs native calls because the production shim refuses localhost.
			pool.webauthn = func(headlessCreation) (headlessWebAuthnOpen, bool) {
				return func(context.Context, cef.WebAuthnHelper, func(cef.WebAuthnOutcome)) (headlessWebAuthnHook, error) {
					return nativeAuthenticatorHook{}, nil
				}, true
			}
		}
		open := pool.sibling
		pool.sibling = func(ctx context.Context, parent headlessCreation, url string) headlessCreation {
			creation := open(ctx, parent, url)
			if ticket, ok := creation.(*cef.AgentCreationTicket); ok {
				select {
				case opened <- ticket:
				default: // Only the first tab is driven natively.
				}
			}
			return creation
		}
		return browserMCPWorker{workers: pool, store: store, resolver: browserMCPResultAdapter{}, profile: binding}, nil
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	lines := make(chan string, 64)
	go func() {
		scanner := bufio.NewScanner(outR)
		scanner.Buffer(make([]byte, 0, 64<<10), browserMCPMaxLine)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
		close(lines)
	}()
	result := passkeyChildResult{}
	done := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	go func() {
		done <- runBrowserMCP(ctx, cefHeadlessBrowser(Gate{}), spec.Data, inR, outW, log, compose, func() { result.Retired = true })
		outW.Close()
	}()
	var wire strings.Builder
	id := 0
	exchange := func(arguments string) profileReply {
		id++
		_, _ = io.WriteString(inW, profileCall(id, arguments))
		select {
		case line := <-lines:
			if id != 1 {
				wire.WriteString(line + "\n")
			}
			return passkeyReplyOf(line)
		case <-time.After(20 * time.Second):
			return profileReply{text: "no reply within 20 s", isError: true}
		}
	}
	opening := exchange(`{"action":"new_tab"}`)
	var tab struct {
		ID string `json:"tab_id"`
	}
	if opening.isError || json.Unmarshal([]byte(opening.text), &tab) != nil || tab.ID == "" {
		inW.Close()
		return 2
	}
	call := func(arguments string) profileReply {
		return exchange(strings.Replace(arguments, `{`, `{"tab_id":"`+tab.ID+`",`, 1))
	}
	for i, step := range spec.Steps {
		fmt.Fprintln(os.Stderr, "passkey child: stage=step", i)
		var r profileReply
		if step.Native != "" {
			r = nativeNavigate(&page, opened, step.Native, call)
		} else {
			r = call(step.Arguments)
		}
		result.Texts, result.Errors = append(result.Texts, r.text), append(result.Errors, r.isError)
		status := ""
		if step.Wait {
			// The page's status element is the ceremony's verdict; it is read until it leaves "pending", bounded at 5 s.
			for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
				s := call(`{"action":"evaluate","script":"document.getElementById('status').textContent"}`)
				status = s.text
				if !strings.Contains(status, "pending") && !strings.Contains(status, "idle") {
					break
				}
			}
		}
		result.Statuses = append(result.Statuses, status)
	}
	inW.Close()
	fmt.Fprintln(os.Stderr, "passkey child: stage=disconnected")
	if err := <-done; err != nil {
		result.RunError = err.Error()
	}
	result.Wire, result.Log = wire.String(), logs.String()
	if err := passkeyKeyringSave(spec.Keyring, spec.Profiles); err != nil {
		result.RunError += " keyring: " + err.Error()
	}
	fmt.Fprintln(os.Stderr, "passkey child: stage=run_returned")
	out, _ := json.Marshal(result)
	if os.WriteFile(spec.Result, out, 0o600) != nil {
		return 2
	}
	return 0
}
