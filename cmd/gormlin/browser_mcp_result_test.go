package main

// browser_mcp_result_test.go covers screenshot responses.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// An MCP client's screenshot arrives as one
// image whose bytes are the stored JPEG, with every other block kept in order,
// and the producer's own result stays object-backed. Duplicate action keys
// select the screenshot exactly when the family dispatches one, so a captured
// screenshot is never answered as text-only success.
func TestBrowserMCPResultScreenshotWire(t *testing.T) {
	for _, arguments := range []string{`{"action":"screenshot"}`, `{"action":1,"action":"screenshot"}`} {
		t.Run(arguments, func(t *testing.T) {
			store := browserMCPResultStore(t, 0)
			want := browserMCPResultJPEG(t)
			produced, _ := browserMCPProducerShot(t, store, want)
			server := browserMCPResultServer(store, browserMCPResultAdapter{}, func(context.Context, tools.ToolCall) (tools.ToolResult, error) {
				return produced, nil
			})

			reply := browserMCPResultCall(t, server, arguments)

			if reply.Result.IsError {
				t.Fatalf("screenshot reply is an error: %s", browserMCPReplyShape(reply))
			}
			var kinds []string
			for _, item := range reply.Result.Content {
				kinds = append(kinds, item.Type+":"+item.Text)
			}
			wantKinds := []string{"text:captured", "text:untrusted page image", "image:", "text:" + produced.Blocks[2].Text}
			if strings.Join(kinds, "|") != strings.Join(wantKinds, "|") {
				t.Fatalf("reply %s, want text(%dB) text(%dB) image text(%dB) in that order",
					browserMCPReplyShape(reply), len("captured"), len("untrusted page image"), len(produced.Blocks[2].Text))
			}
			if got := reply.Result.Content[2]; !bytes.Equal(got.Data, want) || got.MIMEType != "image/jpeg" {
				t.Errorf("decoded image is %d bytes (equal %v) with mime %s/%dB, want the stored %d-byte JPEG as image/jpeg",
					len(got.Data), bytes.Equal(got.Data, want), browserMCPMIMELabel(got.MIMEType), len(got.MIMEType), len(want))
			}
			if produced.Blocks[1].Data != nil {
				t.Errorf("the producer's image block now holds %d bytes; it must stay object-backed", len(produced.Blocks[1].Data))
			}
		})
	}
}

// Only the producer's own canonical, verified,
// bounded object becomes image bytes; every other block shape, reference,
// object or context yields a text-only error naming no URI, path or cause.
func TestBrowserMCPResultScreenshotRefuses(t *testing.T) {
	shot := browserMCPResultJPEG(t)
	type fixture struct {
		store  *objects.Store
		result tools.ToolResult
		ctx    context.Context
	}
	produce := func(t *testing.T) (fixture, objects.Ref) {
		store := browserMCPResultStore(t, 0)
		result, ref := browserMCPProducerShot(t, store, shot)
		return fixture{store: store, result: result, ctx: context.Background()}, ref
	}
	t.Run("stalled capture", func(t *testing.T) {
		f, _ := produce(t)
		started, release := make(chan struct{}), make(chan struct{})
		defer close(release)
		var first atomic.Bool
		server := browserMCPResultServer(f.store, browserMCPResultAdapter{}, func(context.Context, tools.ToolCall) (tools.ToolResult, error) {
			if first.CompareAndSwap(false, true) {
				close(started)
				<-release
			}
			return f.result, nil
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		const args = `{"action":"screenshot","tab_id":"first"}`
		done := make(chan struct{})
		go func() {
			server.call(ctx, []byte(args))
			close(done)
		}()
		wantClosed(t, started, "held screenshot")
		if r := server.call(t.Context(), []byte(args)); !r.IsError || !strings.Contains(r.Content[0].Text, "on this tab") {
			t.Error("same tab did not report its busy screenshot")
		}
		cancel()
		wantClosed(t, done, "cancelled screenshot")
		if server.call(t.Context(), []byte(`{"action":"screenshot","tab_id":"second"}`)).IsError {
			t.Fatal("another tab's capture was refused")
		}
	})
	cases := map[string]func(t *testing.T) fixture{
		"missing store": func(t *testing.T) fixture {
			f, _ := produce(t)
			f.store = nil
			return f
		},
		"missing object": func(t *testing.T) fixture {
			f, _ := produce(t)
			other := append([]byte("absent"), shot...)
			sum := sha256.Sum256(other)
			ref := objects.Ref{Digest: hex.EncodeToString(sum[:]), MediaType: browserMCPScreenshotMIME, Size: int64(len(other))}
			f.result.Blocks[1].URI, f.result.Blocks[1].Size = f.store.URI(ref), ref.Size
			return f
		},
		"same-size corruption": func(t *testing.T) fixture {
			f, ref := produce(t)
			path, err := f.store.Path(ref)
			if err != nil {
				t.Fatal(err)
			}
			corrupt := append([]byte(nil), shot...)
			corrupt[len(corrupt)/2] ^= 0xff
			if err := os.Chmod(path, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, corrupt, 0o600); err != nil {
				t.Fatal(err)
			}
			return f
		},
		"size mismatch": func(t *testing.T) fixture {
			f, _ := produce(t)
			f.result.Blocks[1].Size++
			return f
		},
		"oversize in a store that permits it": func(t *testing.T) fixture {
			// Store.Put verifies every write against objects.MaxSize, so the oversize object is written at its canonical path.
			store := browserMCPResultStore(t, 2*objects.MaxSize)
			result, _ := browserMCPProducerShot(t, store, shot)
			big := make([]byte, objects.MaxSize+1)
			sum := sha256.Sum256(big)
			ref := objects.Ref{Digest: hex.EncodeToString(sum[:]), MediaType: browserMCPScreenshotMIME, Size: int64(len(big))}
			path, err := store.Path(ref)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, big, 0o600); err != nil {
				t.Fatal(err)
			}
			result.Blocks[1].URI, result.Blocks[1].Size = store.URI(ref), ref.Size
			return fixture{store: store, result: result, ctx: context.Background()}
		},
		"malformed uri": func(t *testing.T) fixture {
			f, _ := produce(t)
			f.result.Blocks[1].URI = "gormlin-objects://sha256/zz/zz/zz"
			return f
		},
		"foreign uri to the object's file": func(t *testing.T) fixture {
			f, ref := produce(t)
			path, err := f.store.Path(ref)
			if err != nil {
				t.Fatal(err)
			}
			f.result.Blocks[1].URI = "file://" + path
			return f
		},
		"wrong shard prefix": func(t *testing.T) fixture {
			f, ref := produce(t)
			shard := "00/00/"
			if strings.HasPrefix(ref.Digest, "0000") {
				shard = "ff/ff/"
			}
			f.result.Blocks[1].URI = "gormlin-objects://sha256/" + shard + ref.Digest
			return f
		},
		"wrong mime": func(t *testing.T) fixture {
			f, _ := produce(t)
			f.result.Blocks[1].MediaType = "image/png"
			return f
		},
		"inline data": func(t *testing.T) fixture {
			f, _ := produce(t)
			f.result.Blocks[1].Data = shot
			return f
		},
		"missing image": func(t *testing.T) fixture {
			f, _ := produce(t)
			f.result.Blocks = append(f.result.Blocks[:1:1], f.result.Blocks[2:]...)
			return f
		},
		"extra image": func(t *testing.T) fixture {
			f, _ := produce(t)
			f.result.Blocks = append(f.result.Blocks, f.result.Blocks[1])
			return f
		},
		"cancelled context": func(t *testing.T) fixture {
			f, _ := produce(t)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			f.ctx = ctx
			return f
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			f := build(t)
			resolver := browserMCPResolverOf(browserMCPResultAdapter{})
			if resolver == nil {
				t.Fatal("browserMCPResultAdapter has no resolveScreenshot")
			}
			resolved, err := resolver.resolveScreenshot(f.ctx, f.store, f.result)
			if err == nil {
				t.Fatalf("resolved %d blocks, want a refusal", len(resolved.Blocks))
			}
			if f.ctx.Err() != nil {
				return // a cancelled call is answered by the seam before the resolver; this checks the resolver alone
			}
			server := browserMCPResultServer(f.store, browserMCPResultAdapter{}, func(context.Context, tools.ToolCall) (tools.ToolResult, error) {
				return f.result, nil
			})
			reply := browserMCPResultCall(t, server, `{"action":"screenshot"}`)
			content := reply.Result.Content
			if !reply.Result.IsError || len(content) != 1 || content[0].Type != "text" || content[0].Data != nil || content[0].MIMEType != "" {
				t.Fatalf("reply %s, want isError and one text item with no image data", browserMCPReplyShape(reply))
			}
			if text := content[0].Text; text != browserMCPUndelivered {
				t.Errorf("refusal text is %d bytes, want exactly browserMCPUndelivered (%d bytes)", len(text), len(browserMCPUndelivered))
			}
		})
	}
}
