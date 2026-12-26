package message

import (
	"bytes"
	"context"

	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/provider/openai"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// The host reads and budgets only the generated images the selected adapter
// sends back as media: on a model whose recorded capabilities take images,
// every earlier generated image whatever made it (Jeff, 2026-12-01 "Go with
// A"); on a model with unknown support, none. A history image whose object is
// missing never refuses the turn: it stays a reference and the adapter sends
// the note (bytes_missing), and the log says so.
func TestGeneratedImageHydrationFollowsTheAdapterPerBlock(t *testing.T) {
	store := objects.Store{Root: t.TempDir()}
	own, err := store.Put(context.Background(), witnessPNG(t), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	binding := seam.BindingCoordinate{ModelBindingID: "mb-openai", AccountID: "acct-openai", RouteInstanceID: "route-openai",
		RouteTypeID: openai.RouteType, VendorModelID: "gpt-6-luna", ExecutionMode: seam.ExecutionModeOrdinary}
	adapter, err := openai.NewAdapter(binding, "https://api.openai.com", &http.Client{}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	missing := "gormlin-objects://sha256/ab/cd/abcd" + strings.Repeat("0", 60)
	image := func(uri string, size int64, item string, media seam.GeneratedMedia) seam.ContentBlock {
		return seam.ContentBlock{Type: seam.ContentBlockImage, URI: uri, Size: size, MediaType: "image/png", ProviderItemID: item, Generated: &media}
	}
	response := &seam.Content{Blocks: []seam.ContentBlock{
		image((objects.Store{}).URI(own), own.Size, "ig_sol", seam.GeneratedMedia{Tool: seam.GeneratedToolOpenAIImageGeneration,
			RouteTypeID: openai.RouteType, AccountID: "acct-openai", Model: "gpt-6.2-sol"}),
		image(missing, 4096, "", seam.GeneratedMedia{Tool: seam.GeneratedToolGeminiInlineData, AccountID: "acct-gemini", Model: "gemini-3.1-flash-image"}),
	}}
	for _, modalities := range [][]string{{"text", "image"}, nil} {
		req := seam.DispatchRequest{Binding: binding,
			History: seam.Transcript{Entries: []seam.TranscriptEntry{{Input: seam.TextContent("draw"), Response: response}}},
			Command: seam.SendCommand{Input: seam.TextContent("again")}}
		if modalities != nil {
			req.RouteModel = &seam.RouteModelCoordinate{Capabilities: &seam.ModelCapabilities{InputModalities: modalities}}
		}
		var log bytes.Buffer
		authority := New(Config{Store: newFakeStore(), Classifier: fakeClassifier{}, ImageObjects: store, MediaObjects: store,
			Logger: slog.New(slog.NewTextHandler(&log, nil))})
		t.Cleanup(authority.Close)
		hydrated, _, err := authority.hydrateImages(context.Background(), adapter, req, false)
		if err != nil {
			t.Fatalf("modalities %v: a history image must never refuse the turn: %v", modalities, err)
		}
		blocks := hydrated.History.Entries[0].Response.Blocks
		takesImages := modalities != nil
		if (len(blocks[0].Data) != 0) != takesImages || len(blocks[1].Data) != 0 {
			t.Fatalf("modalities %v: hydrated sol=%d missing-gemini=%d bytes", modalities, len(blocks[0].Data), len(blocks[1].Data))
		}
		if takesImages != strings.Contains(log.String(), "unread_images=1") {
			t.Fatalf("modalities %v: unread history image not logged as expected: %s", modalities, log.String())
		}
		if len(response.Blocks[0].Data) != 0 {
			t.Fatal("hydration must work on a detached copy, never the canonical transcript")
		}
	}
}
