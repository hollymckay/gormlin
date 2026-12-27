//go:build unix

package main

// browser_mcp_image_fixture_test.go covers image server fixtures.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/credentialauthority"
	"github.com/jeffpierce/gormlin/internal/provider/codex/managedprocess"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// imageFixture is one scratch artifact root, a fixed clock and the server log.
type imageFixture struct {
	dir  string
	now  time.Time
	logs *imageLogs
	log  *slog.Logger
}

func newImageFixture(t *testing.T) *imageFixture {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "artifacts")
	t.Setenv(browserMCPArtifactsEnv, dir)
	logs := &imageLogs{}
	return &imageFixture{dir: dir, now: time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC), logs: logs,
		log: slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}
}

// wiring is a trusted, configured caller of session whose Codex turns follow script.
func (f *imageFixture) wiring(session string, script *imageScript) *browserMCPImageWiring {
	binding := seam.BindingCoordinate{ModelBindingID: "binding-image", AccountID: "account-chatgpt", RouteInstanceID: "route-image",
		RouteTypeID: browserMCPImageRouteType, RouteGeneration: 1, VendorModelID: "gpt-image-fixture", ExecutionMode: seam.ExecutionModeNativeAgent}
	home, _ := seam.NewCodexAccountHomeAffinity("account-chatgpt")
	credential := imageFakeCredential{imageProcessCredential{ref: "credential-image", gen: 3, source: "chatgpt-account-fixture"}}
	return &browserMCPImageWiring{Session: session, Profile: "profile-a", Allow: []string{"browser", browserMCPImageAllowWord},
		Now: func() time.Time { return f.now },
		Codex: &browserMCPImageCodex{Binding: binding, Home: home, Credential: credential,
			Prepared: credentialauthority.PreparedBindingView{CredentialReference: "credential-image", CredentialGeneration: 3,
				ExpectedAuthClass: seam.AuthClassSubscriptionOAuth, Credential: credential},
			// The fake admits only the prepared credential it is given, as codex.ManagedAdapter admits its admission's.
			Adapter: func(binding seam.BindingCoordinate, admission managedprocess.Admission, log *slog.Logger) (browserMCPImageAdapter, error) {
				prepared, _ := admission.Binding.Credential.(imageFakeCredential)
				return &imageManagedAdapter{binding: binding.ModelBindingID, home: home, prepared: prepared, script: script, log: log}, nil
			}}}
}

type imageFakeHost struct{}

func (imageFakeHost) Shutdown(context.Context) error { return nil }

// imageReply is one tools/call answer as the client reads it.
type imageReply struct {
	isError bool
	texts   []string
}

// serve runs one --browser-mcp client through runBrowserMCP, whose compose
// hands it wiring, and returns its replies by id and the whole of stdout.
func (f *imageFixture) serve(t *testing.T, ctx context.Context, wiring *browserMCPImageWiring, requests ...string) (map[int]imageReply, string) {
	t.Helper()
	_, pool := newFakeHeadlessPool(t)
	compose := func(headlessHost, string, *slog.Logger) (browserMCPWorker, error) {
		return browserMCPWorker{workers: pool, store: pool.objects, image: wiring}, nil
	}
	browser := headlessBrowser{start: func(context.Context, cef.Options) (headlessHost, error) { return imageFakeHost{}, nil }}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var out bytes.Buffer
	if err := runBrowserMCP(ctx, browser, t.TempDir(), strings.NewReader(strings.Join(requests, "")), &out, f.log, compose, func() {}); err != nil {
		t.Fatalf("runBrowserMCP = %v, want nil", err)
	}
	replies := map[int]imageReply{}
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var reply struct {
			ID     int `json:"id"`
			Result *struct {
				Content []map[string]json.RawMessage `json:"content"`
				IsError bool                         `json:"isError"`
			} `json:"result"`
		}
		if line == "" || json.Unmarshal([]byte(line), &reply) != nil || reply.Result == nil {
			continue
		}
		var texts []string
		for _, item := range reply.Result.Content {
			var kind, text string
			_ = json.Unmarshal(item["type"], &kind)
			_ = json.Unmarshal(item["text"], &text)
			if kind != "text" || len(item) != 2 {
				t.Fatalf("reply %d carries a non-text item %v", reply.ID, item)
			}
			texts = append(texts, text)
		}
		replies[reply.ID] = imageReply{isError: reply.Result.IsError, texts: texts}
	}
	return replies, out.String()
}

func imageCall(id int, arguments any) string {
	encoded, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/call",
		"params": map[string]any{"name": browserMCPImageToolName, "arguments": arguments}})
	return string(encoded) + "\n"
}

// quota reads .image-quota.json as written; "" when it is absent.
func (f *imageFixture) quota(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, browserMCPImageQuota))
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (f *imageFixture) index(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, browserMCPArtifactIndex))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// staging lists every .tmp- name left in the root.
func (f *imageFixture) staging(t *testing.T) []string {
	t.Helper()
	entries, _ := os.ReadDir(f.dir)
	var left []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), browserMCPArtifactTemp) {
			left = append(left, entry.Name())
		}
	}
	return left
}

func imagePNG(t *testing.T, shade uint8) []byte {
	t.Helper()
	picture := image.NewRGBA(image.Rect(0, 0, 2, 2))
	picture.Set(0, 0, color.RGBA{R: shade, G: 7, B: 9, A: 255})
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, picture); err != nil {
		t.Fatal(err)
	}
	return encoded.Bytes()
}

func imageInline(id string, data []byte) map[string]any {
	return map[string]any{"id": id, "type": "imageGeneration", "status": "completed", "revisedPrompt": "REVISED-PROMPT-TEXT",
		"result": base64.StdEncoding.EncodeToString(data)}
}

func imageDigest(data []byte) (string, string) {
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	return digest[:16], digest
}

// shareRow is the exact index line the store reads for a generated PNG.
func shareRow(data []byte, session, stamp string) string {
	id, digest := imageDigest(data)
	return fmt.Sprintf(`{"id":"%s","time":"%s","source":"share","session":"%s","name":"generated-%s.png","size":%d,"sha256":"%s","mime":"image/png"}`,
		id, stamp, session, id, len(data), digest)
}

// assertMetadataOnly fails when stdout or the server log carries image bytes, a provider path, prompt or detail.
func assertMetadataOnly(t *testing.T, wire, logs string, images [][]byte, secrets ...string) {
	t.Helper()
	for _, data := range images {
		if encoded := base64.StdEncoding.EncodeToString(data); strings.Contains(wire, encoded[:24]) || strings.Contains(logs, encoded[:24]) {
			t.Fatalf("image bytes reached the wire or the log")
		}
	}
	for _, secret := range append(secrets, "REVISED-PROMPT-TEXT", "PROVIDER-SECRET-DETAIL", `"mimeType"`, `"data"`) {
		if strings.Contains(wire, secret) {
			t.Fatalf("stdout carries %q: %s", secret, wire)
		}
		if strings.Contains(logs, secret) && secret != `"data"` {
			t.Fatalf("the server log carries %q", secret)
		}
	}
}
