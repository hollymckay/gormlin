//go:build unix

package main

// browser_mcp_image_errors_test.go covers image refusal and failure handling.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/provider/codex/managedprocess"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Production's composition, a caller without the grant or a
// trusted session, a forged identity in the arguments, a route that is not
// the configured managed Codex account, a bad count or size, and a corrupt or
// rolled-back day all refuse with nothing charged and nothing dispatched; the
// same trusted, configured fixture with none of these succeeds, and so does one
// whose prepared credential advanced, because its adapter is built from that admission.
func TestBrowserMCPImageRefusals(t *testing.T) {
	valid := map[string]any{"prompt": "a lighthouse"}
	const refusal = "generate_image: GORMLIN_IMAGE_ARTIFACTS_DIR is not set to an absolute directory." + browserMCPImageUncharged
	cases := []struct {
		name   string
		wiring func(*browserMCPImageWiring) *browserMCPImageWiring
		args   any
		quota  string
		want   string
	}{
		{"unset directory", nil, valid, "", refusal},
		{"empty directory", nil, valid, "", refusal},
		{"relative directory", nil, valid, "", refusal},
		{"production composition", func(*browserMCPImageWiring) *browserMCPImageWiring { return nil }, valid, "", "not enabled"},
		{"no allow word", func(w *browserMCPImageWiring) *browserMCPImageWiring { w.Allow = []string{"browser"}; return w }, valid, "", "allow word"},
		{"no session", func(w *browserMCPImageWiring) *browserMCPImageWiring { w.Session = ""; return w }, valid, "", "trusted caller session"},
		{"browser identity session", func(w *browserMCPImageWiring) *browserMCPImageWiring { w.Session = browserMCPIdentity; return w }, valid, "", "trusted caller session"},
		{"browser identity profile", func(w *browserMCPImageWiring) *browserMCPImageWiring { w.Profile = browserMCPIdentity; return w }, valid, "", "profile"},
		{"forged session", nil, map[string]any{"prompt": "x", "session": "session-other"}, "", "no other key"},
		{"path argument", nil, map[string]any{"prompt": "x", "path": "/etc/passwd"}, "", "no other key"},
		{"case-folded key", nil, map[string]any{"Prompt": "x"}, "", "no other key"},
		{"duplicate key", nil, json.RawMessage(`{"prompt":"x","prompt":"y"}`), "", "no other key"},
		{"no codex", func(w *browserMCPImageWiring) *browserMCPImageWiring { w.Codex = nil; return w }, valid, "", "configure"},
		{"home account mismatch", func(w *browserMCPImageWiring) *browserMCPImageWiring {
			w.Codex.Home, _ = seam.NewCodexAccountHomeAffinity("account-other")
			return w
		}, valid, "", "configure"},
		{"credential mismatch", func(w *browserMCPImageWiring) *browserMCPImageWiring {
			w.Codex.Credential = imageFakeCredential{imageProcessCredential{ref: "credential-image", gen: 3, source: "chatgpt-account-other"}}
			return w
		}, valid, "", "configure"},
		{"credential without protocol auth", func(w *browserMCPImageWiring) *browserMCPImageWiring {
			plain := w.Codex.Credential.(imageFakeCredential).imageProcessCredential
			w.Codex.Credential, w.Codex.Prepared.Credential = plain, plain
			return w
		}, valid, "", "configure"},
		{"adapter of another home", func(w *browserMCPImageWiring) *browserMCPImageWiring {
			build := w.Codex.Adapter
			w.Codex.Adapter = func(binding seam.BindingCoordinate, admission managedprocess.Admission, log *slog.Logger) (browserMCPImageAdapter, error) {
				adapter, err := build(binding, admission, log)
				adapter.(*imageManagedAdapter).home, _ = seam.NewCodexAccountHomeAffinity("account-other")
				return adapter, err
			}
			return w
		}, valid, "", "configure"},
		{"adapter of another binding", func(w *browserMCPImageWiring) *browserMCPImageWiring {
			build := w.Codex.Adapter
			w.Codex.Adapter = func(binding seam.BindingCoordinate, admission managedprocess.Admission, log *slog.Logger) (browserMCPImageAdapter, error) {
				adapter, err := build(binding, admission, log)
				adapter.(*imageManagedAdapter).binding = "binding-other"
				return adapter, err
			}
			return w
		}, valid, "", "configure"},
		{"api route", func(w *browserMCPImageWiring) *browserMCPImageWiring {
			w.Codex.Binding.RouteTypeID = "RT-OPENAI-API"
			return w
		}, valid, "", "configure"},
		{"n zero", nil, map[string]any{"prompt": "x", "n": 0}, "", "n must be"},
		{"n five", nil, map[string]any{"prompt": "x", "n": 5}, "", "n must be"},
		{"n fraction", nil, map[string]any{"prompt": "x", "n": 1.5}, "", "n must be"},
		{"n string", nil, map[string]any{"prompt": "x", "n": "2"}, "", "n must be"},
		{"bad size", nil, map[string]any{"prompt": "x", "size": "512x512"}, "", "size must be"},
		{"blank prompt", nil, map[string]any{"prompt": "  "}, "", "prompt must be"},
		{"long prompt", nil, map[string]any{"prompt": strings.Repeat("a", browserMCPImageMaxPrompt+1)}, "", "prompt must be"},
		{"corrupt count", nil, valid, `{"day":"2026-12-18","count":"many"}`, "corrupt"},
		{"count past limit", nil, valid, `{"day":"2026-12-18","count":41}`, "corrupt"},
		{"case-folded count after the full one", nil, valid, `{"day":"2026-12-18","count":40,"Count":0}`, "corrupt"},
		{"count given twice", nil, valid, `{"day":"2026-12-18","count":40,"count":0}`, "corrupt"},
		{"trailing bracket", nil, valid, `{"day":"2026-12-18","count":0}]`, "corrupt"},
		{"clock rolled back", nil, valid, `{"day":"2026-12-19","count":3}`, "clock went back"},
		{"trusted configured fixture", nil, valid, "", ""},
		{"credential generation advanced", func(w *browserMCPImageWiring) *browserMCPImageWiring {
			advanced := imageFakeCredential{imageProcessCredential{ref: "credential-image", gen: 4, source: "chatgpt-account-fixture"}}
			w.Codex.Credential, w.Codex.Prepared.Credential, w.Codex.Prepared.CredentialGeneration = advanced, advanced, 4
			return w
		}, valid, "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newImageFixture(t)
			if c.want == refusal {
				t.Chdir(t.TempDir())
				t.Setenv("GORMLIN_IMAGE_ARTIFACTS_DIR", "")
				switch c.name {
				case "unset directory":
					if err := os.Unsetenv("GORMLIN_IMAGE_ARTIFACTS_DIR"); err != nil {
						t.Fatal(err)
					}
				case "relative directory":
					t.Setenv("GORMLIN_IMAGE_ARTIFACTS_DIR", "relative")
				}
			}
			if c.quota != "" {
				if err := os.MkdirAll(f.dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(f.dir, browserMCPImageQuota), []byte(c.quota), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			script := &imageScript{items: [][]map[string]any{{imageInline("ig_ok", imagePNG(t, 6))}}}
			wiring := f.wiring("session-a", script)
			if c.wiring != nil {
				wiring = c.wiring(wiring)
			}
			replies, _ := f.serve(t, context.Background(), wiring, imageCall(1, c.args))
			reply := replies[1]
			dispatches, _ := script.counts()
			if c.want == refusal {
				entries, err := os.ReadDir(".") // Only the isolated working directory is inspected.
				if err != nil || len(entries) != 0 || !strings.Contains(f.logs.String(), "no_artifact_dir") || !reply.isError || len(reply.texts) != 1 || reply.texts[0] != refusal {
					t.Fatal("invalid artifact directory did not refuse without writing")
				}
			}
			if c.want == "" {
				if reply.isError || dispatches != 1 || f.quota(t) != `{"day":"2026-12-18","count":1}` || len(f.index(t)) != 1 {
					t.Fatalf("%s = %+v, %d dispatches, quota %q; want one published image", c.name, reply, dispatches, f.quota(t))
				}
				return
			}
			if !reply.isError || len(reply.texts) != 1 || !strings.Contains(reply.texts[0], c.want) || dispatches != 0 ||
				f.quota(t) != c.quota || len(f.index(t)) != 0 {
				t.Fatalf("%s = %+v, %d dispatches, quota %q, %d rows; want a refusal naming %q with nothing charged or dispatched",
					c.name, reply, dispatches, f.quota(t), len(f.index(t)), c.want)
			}
		})
	}
}

// What a caller sees when Codex or the store fails. A usage
// limit, a refused or cancelled turn, a text-only turn, an attachment
// reference alone, a bad payload or type, a linked or oversized saved file,
// and a store whose file under the id holds other bytes or is not exactly mode 0600, or
// whose session row names another size, each answer a fixed
// sentence: no success, no row, no staging left, no Codex file removed, and
// no provider text, path or attachment id on the wire or in the log.
func TestBrowserMCPImageFailures(t *testing.T) {
	good := imagePNG(t, 7)
	var jpegBytes bytes.Buffer
	if err := jpeg.Encode(&jpegBytes, image.NewRGBA(image.Rect(0, 0, 2, 2)), nil); err != nil {
		t.Fatal(err)
	}
	codexDir := filepath.Join(t.TempDir(), "codex-saved")
	if err := os.MkdirAll(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	target, link, large := filepath.Join(codexDir, "target.png"), filepath.Join(codexDir, "link.png"), filepath.Join(codexDir, "large.png")
	if err := os.WriteFile(target, good, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	sparse, err := os.Create(large)
	if err != nil {
		t.Fatal(err)
	}
	if err := sparse.Truncate(seam.MaxGeneratedImageBytes + 1); err != nil {
		t.Fatal(err)
	}
	sparse.Close()
	saved := func(path string) map[string]any {
		return map[string]any{"id": "ig_saved", "type": "imageGeneration", "status": "completed", "result": "", "savedPath": path}
	}
	cases := []struct {
		name   string
		items  []map[string]any
		fail   bool
		cancel bool
		plant  string // what the store already holds under the good image's id: other bytes, its bytes at 0644, or its bytes with a row of another size
		want   string
	}{
		{"usage limit", []map[string]any{{"id": "ig_q", "type": "imageGeneration", "status": "failed", "result": "",
			"failure": map[string]any{"type": "usageLimitExceeded", "limitId": "images", "resetsAt": 1792000000}}}, false, false, "", "usage limit"},
		{"unknown failure", []map[string]any{{"id": "ig_u", "type": "imageGeneration", "status": "failed", "result": "",
			"failure": map[string]any{"type": "PROVIDER-SECRET-DETAIL"}}}, false, false, "", "image generation failed"},
		{"refused turn", []map[string]any{}, true, false, "", "failed or was refused"},
		{"cancelled", []map[string]any{imageInline("ig_c", good)}, false, true, "", "ended before Codex finished"},
		{"text only", []map[string]any{{"id": "msg_1", "type": "agentMessage", "text": "PROVIDER-SECRET-DETAIL"}}, false, false, "", "without an image"},
		{"file id only", []map[string]any{{"id": "ig_f", "type": "imageGeneration", "status": "completed", "fileId": "file_secret_fixture"}}, false, false, "", "cannot read"},
		{"bad encoding", []map[string]any{{"id": "ig_e", "type": "imageGeneration", "status": "completed", "result": "%%%not base64"}}, false, false, "", "invalid_image_payload"},
		{"declared type mismatch", []map[string]any{{"id": "ig_m", "type": "imageGeneration", "status": "completed",
			"result": "data:image/png;base64," + base64.StdEncoding.EncodeToString(jpegBytes.Bytes())}}, false, false, "", "image_type_mismatch"},
		{"not an image", []map[string]any{imageInline("ig_n", []byte("plain text, not an image"))}, false, false, "", "not_an_image"},
		{"symlink", []map[string]any{saved(link)}, false, false, "", "cannot read"},
		{"oversized", []map[string]any{saved(large)}, false, false, "", "cannot read"},
		{"store holds other bytes", []map[string]any{imageInline("ig_s", good)}, false, false, "other bytes", "other bytes"},
		{"store file not 0600", []map[string]any{imageInline("ig_s", good)}, false, false, "mode 0644", "mode 0600"},
		{"store file sticky 0600", []map[string]any{imageInline("ig_s", good)}, false, false, "sticky 0600", "mode 0600"},
		{"session row of another size", []map[string]any{imageInline("ig_s", good)}, false, false, "row size", "another size"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newImageFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			script := &imageScript{items: [][]map[string]any{c.items}, failTurn: c.fail}
			if c.cancel {
				script.atTurn = cancel
			}
			id, _ := imageDigest(good)
			planted := filepath.Join(f.dir, id+".png")
			plantedBytes, plantedMode, plantedRows := good, os.FileMode(0o600), []string(nil)
			if c.plant != "" {
				switch c.plant {
				case "other bytes":
					plantedBytes = []byte("other bytes")
				case "mode 0644":
					plantedMode, plantedRows = 0o644, []string{shareRow(good, "session-a", "2026-12-17T09:00:00Z")}
				case "sticky 0600":
					plantedMode, plantedRows = os.ModeSticky|0o600, []string{shareRow(good, "session-a", "2026-12-17T09:00:00Z")}
				case "row size":
					plantedRows = []string{strings.Replace(shareRow(good, "session-a", "2026-12-17T09:00:00Z"),
						fmt.Sprintf(`"size":%d`, len(good)), fmt.Sprintf(`"size":%d`, len(good)+1), 1)}
				}
				if err := os.MkdirAll(f.dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(planted, plantedBytes, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(planted, plantedMode); err != nil {
					t.Fatal(err)
				}
				if plantedRows != nil {
					if err := os.WriteFile(filepath.Join(f.dir, browserMCPArtifactIndex), []byte(plantedRows[0]+"\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			replies, wire := f.serve(t, ctx, f.wiring("session-a", script), imageCall(1, map[string]any{"prompt": "a lighthouse"}))
			// A cancelled run may end before its reply is written; a reply it does write is the refusal.
			if reply, answered := replies[1]; (answered || !c.cancel) && (!reply.isError || len(reply.texts) != 1 || !strings.Contains(reply.texts[0], c.want)) {
				t.Fatalf("%s = %+v (answered %v), want a refusal naming %q", c.name, reply, answered, c.want)
			}
			if rows := f.index(t); strings.Join(rows, "\n") != strings.Join(plantedRows, "\n") || len(f.staging(t)) != 0 || f.quota(t) != `{"day":"2026-12-18","count":1}` {
				t.Fatalf("%s left rows %q, staging %v, quota %q; want only the planted rows %q, none and the kept charge", c.name, rows, f.staging(t), f.quota(t), plantedRows)
			}
			if c.plant != "" {
				kept, _ := os.ReadFile(planted)
				if info, err := os.Lstat(planted); err != nil || !bytes.Equal(kept, plantedBytes) || info.Mode() != plantedMode {
					t.Fatalf("the conflicting file was replaced or changed")
				}
			}
			for _, path := range []string{target, link, large} {
				if _, err := os.Lstat(path); err != nil {
					t.Fatalf("Codex's file %s was removed: %v", path, err)
				}
			}
			assertMetadataOnly(t, wire, f.logs.String(), [][]byte{good}, codexDir, "file_secret_fixture", "plain text, not an image")
		})
	}
}
