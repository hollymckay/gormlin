package main

// browser_mcp_session_screenshot_test.go covers screenshot resolution.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// fakeStoreResolver stands in for the resolver cmd/gormlin/browser_mcp_result.go
// adds: it reads each image block's object back from the store it is given, so
// a wrong store or a missing object fails the read rather than passing bytes through.
type fakeStoreResolver struct {
	calls  atomic.Int32
	mu     sync.Mutex
	store  *objects.Store
	inline bool   // an image block arrived already carrying bytes
	read   []byte // the verified object bytes
}

func (r *fakeStoreResolver) resolveScreenshot(ctx context.Context, store *objects.Store, result tools.ToolResult) (tools.ToolResult, error) {
	r.calls.Add(1)
	blocks := append([]tools.Block(nil), result.Blocks...)
	for i, block := range blocks {
		if block.Type != tools.BlockTypeImage {
			continue
		}
		if !strings.HasPrefix(block.URI, "gormlin-objects://sha256/") {
			return tools.ToolResult{}, fmt.Errorf("image block URI %q is not an object URI", block.URI)
		}
		data, err := store.Read(ctx, objects.Ref{Digest: path.Base(block.URI), MediaType: block.MediaType, Size: block.Size})
		if err != nil {
			return tools.ToolResult{}, err
		}
		r.mu.Lock()
		r.store, r.inline, r.read = store, r.inline || block.Data != nil, data
		r.mu.Unlock()
		blocks[i].Data = data
	}
	result.Blocks = blocks
	return result, nil
}

// An on-time screenshot through a client's
// session reaches it on the wire as one JPEG image item carrying the bytes the
// producer stored, read back from the pool's own store; the producer's result stays object-backed.
func TestBrowserMCPSessionScreenshotImage(t *testing.T) {
	native, pool := newFakeHeadlessPool(t)
	client := newFakeMCPClient(t, pool)
	resolver := &fakeStoreResolver{}
	client.server.store, client.server.resolver = pool.objects, resolver
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var out bytes.Buffer
	client.tab = client.openTab(t)
	in := profileCall(1, `{"action":"screenshot","tab_id":"`+client.tab+`"}`)
	if err := client.server.serve(ctx, strings.NewReader(in), &out); err != nil {
		t.Fatalf("serve returned %v at the end of input, want nil", err)
	}
	var reply struct {
		ID     int             `json:"id"`
		Error  json.RawMessage `json:"error"`
		Result *struct {
			Content []map[string]json.RawMessage `json:"content"`
			IsError bool                         `json:"isError"`
		} `json:"result"`
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 1 || json.Unmarshal([]byte(lines[0]), &reply) != nil || reply.ID != 1 || reply.Error != nil || reply.Result == nil {
		t.Fatalf("stdout = %q, want one tools/call result for id 1", out.String())
	}
	var images [][]byte
	var texts []string
	for _, item := range reply.Result.Content {
		var kind, text, data, mime string
		_ = json.Unmarshal(item["type"], &kind)
		if kind != "image" {
			_ = json.Unmarshal(item["text"], &text)
			texts = append(texts, text)
			if item["data"] != nil || item["mimeType"] != nil {
				t.Fatalf("a %q item carries image fields: %v", kind, item)
			}
			continue
		}
		_ = json.Unmarshal(item["data"], &data)
		_ = json.Unmarshal(item["mimeType"], &mime)
		decoded, err := base64.StdEncoding.DecodeString(data)
		if err != nil || mime != "image/jpeg" || len(item) != 3 {
			t.Fatalf("image item: %d decoded bytes (%v), mimeType %q, keys %d; want base64 JPEG bytes with only type, data and mimeType", len(decoded), err, mime, len(item))
		}
		images = append(images, decoded)
	}
	if reply.Result.IsError || len(images) != 1 {
		t.Fatalf("screenshot reply = isError %v with %d image items, texts %q; want one image", reply.Result.IsError, len(images), texts)
	}
	if config, err := jpeg.DecodeConfig(bytes.NewReader(images[0])); err != nil || config.Width != 2 || config.Height != 2 {
		t.Fatalf("image item decodes as JPEG %dx%d (%v), want the page's 2x2 capture", config.Width, config.Height, err)
	}
	resolver.mu.Lock()
	defer resolver.mu.Unlock()
	if n := resolver.calls.Load(); n != 1 || resolver.store != pool.objects || resolver.inline || !bytes.Equal(images[0], resolver.read) {
		t.Fatalf("resolver calls %d, store is the pool's %v, inline bytes %v, wire bytes are the stored object %v; want 1, true, false, true",
			n, resolver.store == pool.objects, resolver.inline, bytes.Equal(images[0], resolver.read))
	}
	if creations, pages := native.counts(); creations != 2 || pages != 2 {
		t.Fatalf("the screenshot made %d creations and %d pages, want the holder and tab", creations, pages)
	}
}
