//go:build linux

package main

// browser_mcp_passkey_ceremony_test.go covers native passkey ceremonies.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// passkeyCeremony runs children in order against one profiles root and one isolated keyring file.
type passkeyCeremony struct {
	t                      *testing.T
	root, profiles, cefDir string
	keyring                string
	nativeAuthenticator    bool
}

func (c *passkeyCeremony) child(name, profile string, verify bool, steps ...passkeyStep) passkeyChildResult {
	t := c.t
	t.Helper()
	spec := passkeyChildSpec{Profiles: c.profiles, Data: filepath.Join(c.root, "data-"+name), Profile: profile,
		Keyring: c.keyring, Result: filepath.Join(c.root, "result-"+name+".json"), Verify: verify, Steps: steps,
		NativeAuthenticator: c.nativeAuthenticator}
	if err := os.MkdirAll(spec.Data, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(spec)
	specPath := filepath.Join(c.root, "spec-"+name+".json")
	if err := os.WriteFile(specPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), passkeyChildEnv+"="+specPath, "GORMLIN_CEF_DIR="+c.cefDir)
	// The child's output goes to a file: CEF's helper processes inherit it, and a pipe would hold Wait until the last of them exits.
	outPath := filepath.Join(c.root, "output-"+name+".txt")
	outFile, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = outFile, outFile
	cmd.WaitDelay = 5 * time.Second
	err = cmd.Run()
	outFile.Close()
	output, _ := os.ReadFile(outPath)
	var result passkeyChildResult
	raw, readErr := os.ReadFile(spec.Result)
	if err != nil || readErr != nil || json.Unmarshal(raw, &result) != nil {
		var kept []string
		for _, line := range strings.Split(string(output), "\n") {
			if !strings.Contains(line, "ANGLE") && !strings.Contains(line, "EGL") && !strings.Contains(line, "gl_display") && !strings.Contains(line, "cef-child-entry") && !strings.Contains(line, "dbus") {
				kept = append(kept, line)
			}
		}
		tail := strings.Join(kept, "\n")
		if len(tail) > 4000 {
			tail = tail[len(tail)-4000:]
		}
		t.Fatalf("passkey child %s: exit %v, result %v; output tail:\n%s", name, err, readErr, tail)
	}
	if result.RunError != "" || !result.Retired {
		t.Fatalf("passkey child %s: run error %q, retirement confirmed %v, replies %q", name, result.RunError, result.Retired, result.Texts)
	}
	return result
}

func passkeyCall(arguments string, wait bool) passkeyStep {
	return passkeyStep{Arguments: arguments, Wait: wait}
}

func wantStatus(t *testing.T, name string, r passkeyChildResult, step int, want string) {
	t.Helper()
	if !strings.Contains(r.Statuses[step], want) {
		t.Fatalf("%s step %d: page status %q, want %q (replies %q)", name, step, r.Statuses[step], want, r.Texts)
	}
}

// newPasskeyCeremony is the native child fixture: a fake relying party on its own loopback port and one scratch profiles root and keyring.
func newPasskeyCeremony(t *testing.T) (*passkeyCeremony, *fakeRP, string) {
	t.Helper()
	cefDir, set := os.LookupEnv("GORMLIN_CEF_DIR")
	if !set {
		t.Skip("set GORMLIN_CEF_DIR to the CEF runtime directory to run native page tests")
	}
	if cefDir == "" {
		t.Fatal("GORMLIN_CEF_DIR must name a CEF runtime directory")
	}
	rp, port := newFakeRP(t)
	root := resolvedTempDir(t)
	c := &passkeyCeremony{t: t, root: root, profiles: filepath.Join(root, "profiles"), cefDir: cefDir, keyring: filepath.Join(root, "keyring.json")}
	if err := os.MkdirAll(c.profiles, 0o700); err != nil {
		t.Fatal(err)
	}
	return c, rp, port
}

// A native child reads the loaded page, reports its parked and refused requests at WARN and retires cleanly.
func TestHeadlessNativePageRead(t *testing.T) {
	c, _, port := newPasskeyCeremony(t)
	origin := "http://localhost:" + port
	const key = `{rpId:'localhost',challenge:new Uint8Array(32)}`
	r := c.child("page", "alpha", false, passkeyStep{Native: origin + "/"},
		passkeyCall(`{"action":"evaluate","script":"document.title + ' / ' + document.getElementById('status').textContent"}`, false),
		passkeyCall(`{"action":"evaluate","script":"(window.parked=true, navigator.credentials.get({mediation:'conditional',publicKey:`+key+`}).finally(()=>window.parked=false), true)"}`, false),
		passkeyCall(`{"action":"evaluate","script":"(navigator.credentials.get({publicKey:`+key+`}).catch(e=>document.getElementById('status').textContent=e.name+':'+window.parked), true)"}`, true))
	if r.Errors[2] || r.Errors[3] {
		t.Fatalf("page get evaluations failed: %v", r.Errors)
	}
	if r.Errors[0] || r.Errors[1] || !strings.Contains(r.Texts[1], "Fake relying party / idle") {
		t.Fatalf("the loaded page read %q (errors %v), want its title and idle status", r.Texts, r.Errors)
	}
	checkWebAuthnReceipts(t, r.Log, "lease attached", "refused entry interfaces_missing", "sibling attached", "refused entry interfaces_missing",
		"installed "+origin, "webauthn.get entered "+origin, "webauthn.get parked entry conditional_parked",
		"webauthn.get entered "+origin, "webauthn.get refused entry rp_not_allowed")
	wantStatus(t, "page", r, 3, "NotAllowedError:true")
}

// Through the production AgentCreationTicket
// bridge on a real CEF page, a page bound to a profile whose policy grants
// verification enrols against a loopback relying party that checks every
// signature; after a restart a fresh process's page signs in with a fresh
// challenge under the original key. A denying policy refuses verification
// whatever the client sends; another relying party or another profile cannot
// use the credential; no key or credential id reaches a reply or a log, and
// file:// cannot reach the store.
func TestBrowserMCPPasskeyNativeCeremony(t *testing.T) {
	c, rp, port := newPasskeyCeremony(t)
	c.nativeAuthenticator = true
	// localhost resolves from /etc/hosts and 127.0.0.1 needs no lookup, so the egress check sends no DNS query; any other name would leave the machine.
	alpha, foreignOrigin := "http://localhost:"+port+"/", "http://127.0.0.1:"+port+"/?rp=localhost"
	navigate := func(url string) passkeyStep { return passkeyStep{Native: url} }
	enrol := passkeyCall(`{"action":"type_into_selector","selector":"#account","text":"ada","submit":true}`, true)
	signIn := passkeyCall(`{"action":"type_into_selector","selector":"#signinAccount","text":"ada","submit":true}`, true)
	store := filepath.Join(c.profiles, "alpha", "secure", "passkeys.sealed")

	a := c.child("enrol", "alpha", true, navigate(alpha), enrol,
		passkeyCall(`{"action":"evaluate","script":"window.enterTrusted"}`, false),
		passkeyCall(`{"action":"read_accessibility_tree"}`, false),
		passkeyCall(`{"action":"audit_accessibility"}`, false),
		passkeyCall(`{"action":"navigate","url":"file://`+store+`"}`, false))
	wantStatus(t, "enrol", a, 1, "enrolled")
	if !a.Errors[5] {
		t.Fatalf("a navigate to the store's file:// URL answered %q, want a refusal", a.Texts[5])
	}
	t.Logf("accessibility: keyboard Enter trusted=%s; tree=%.300q; audit=%.300q", a.Texts[2], a.Texts[3], a.Texts[4])
	if got := rp.acceptedNow(); len(got) != 1 || got[0] != "enrolled localhost" {
		t.Fatalf("the relying party accepted %q, want one enrolment at localhost", got)
	}
	passkeyKeyringLoad(c.keyring)
	sealed, err := openBrowserMCPPasskeys(filepath.Join(c.profiles, "alpha"))
	if err != nil {
		t.Fatalf("reopen alpha's sealed passkeys with the same isolated keyring: %v", err)
	}
	saved, err := sealed.Load()
	if err != nil || len(saved) != 1 || saved[0].RPID != "localhost" || !saved[0].Discoverable {
		t.Fatalf("alpha's sealed passkeys after retirement: %d (err %v), want the one discoverable localhost credential", len(saved), err)
	}

	b := c.child("restart", "alpha", true, navigate(alpha), signIn, navigate(foreignOrigin), signIn)
	wantStatus(t, "restart", b, 1, "signed in")
	wantStatus(t, "restart", b, 3, "SecurityError")

	var wg sync.WaitGroup
	var denied, foreign passkeyChildResult
	wg.Add(1)
	go func() {
		defer wg.Done()
		denied = c.child("denied", "alpha", false, passkeyCall(`{"action":"evaluate","script":"1","user_verified":true}`, false),
			navigate(alpha),
			passkeyCall(`{"action":"type_into_selector","selector":"#signinAccount","text":"ada","submit":true,"isUserVerified":true}`, false),
			signIn)
	}()
	foreign = c.child("foreign", "beta", true, navigate(alpha), signIn)
	wg.Wait()
	if !denied.Errors[0] || !denied.Errors[2] {
		t.Fatalf("calls claiming verification answered %q, want both refused", denied.Texts)
	}
	wantStatus(t, "denied", denied, 3, "NotAllowedError")
	wantStatus(t, "foreign", foreign, 1, "NotAllowedError")
	if got := rp.acceptedNow(); len(got) != 2 || got[1] != "signed in localhost" {
		t.Fatalf("the relying party accepted %q, want the enrolment and exactly one sign-in", got)
	}
	after, err := sealed.Load()
	if err != nil || len(after) != 1 || after[0].SignCount <= saved[0].SignCount {
		t.Fatalf("alpha's record after the sign-in: %d passkeys (err %v), want the one credential with its sign count advanced", len(after), err)
	}
	for name, r := range map[string]passkeyChildResult{"enrol": a, "restart": b, "denied": denied, "foreign": foreign} {
		for _, field := range [][]byte{saved[0].PrivateKey, saved[0].CredentialID} {
			for _, form := range []string{base64.StdEncoding.EncodeToString(field), base64.RawURLEncoding.EncodeToString(field), base64.URLEncoding.EncodeToString(field)} {
				if strings.Contains(r.Wire, form) || strings.Contains(r.Log, form) {
					t.Fatalf("child %s's replies or log carry the passkey's key or credential id", name)
				}
			}
		}
		if strings.Contains(r.Wire, "gormsec1") || strings.Contains(r.Log, "gormsec1") || strings.Contains(r.Wire, "WebAuthn.") {
			t.Fatalf("child %s's replies or log carry a key reference or authenticator traffic", name)
		}
	}
	raw, _ := os.ReadFile(store)
	if strings.Contains(string(raw), string(saved[0].PrivateKey)) || strings.Contains(string(raw), base64.StdEncoding.EncodeToString(saved[0].PrivateKey)) {
		t.Fatal("the passkey record holds the private key in plaintext")
	}
}
