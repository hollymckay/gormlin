package message

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"testing"

	"github.com/jeffpierce/gormlin/internal/imageprep"
	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/provider/anthropic"
	"github.com/jeffpierce/gormlin/internal/provider/gemini"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// A chat with 25 screenshots of a 3840 px screen died: Anthropic refuses more
// than 20 images when one is over 2000 px (gormlin_bugs:538). The oldest are
// left out of the first request, and all of them once the provider refused.
// A provider without that limit gets every image, and objects that Anthropic
// gets as text do not count to it.
func TestManyLargeImagesFitTheRequest(t *testing.T) {
	store := objects.Store{Root: t.TempDir()}
	picture := func(data []byte) seam.ContentBlock {
		ref, err := store.Put(context.Background(), data, "image/png")
		if err != nil {
			t.Fatal(err)
		}
		return seam.ContentBlock{Type: seam.ContentBlockImage, URI: store.URI(ref), Size: ref.Size, MediaType: "image/png"}
	}
	var screen bytes.Buffer
	if err := png.Encode(&screen, image.NewGray(image.Rect(0, 0, 3840, 2160))); err != nil {
		t.Fatal(err)
	}
	large := picture(screen.Bytes())
	req := seam.DispatchRequest{Command: seam.SendCommand{Input: seam.Content{Blocks: []seam.ContentBlock{picture(witnessPNG(t))}}}}
	for range 25 {
		req.History.Entries = append(req.History.Entries, seam.TranscriptEntry{Input: seam.Content{Blocks: []seam.ContentBlock{large}}})
	}
	authority := New(Config{Store: newFakeStore(), Classifier: fakeClassifier{}, ImageObjects: &store})
	t.Cleanup(authority.Close)

	for _, refused := range []bool{false, true} {
		ctx := withLargeImagesRefused(context.Background(), refused)
		hydrated, _, err := authority.hydrateImages(ctx, &anthropic.Adapter{}, req, false)
		if err != nil {
			t.Fatal(err)
		}
		if sentImageSide(t, hydrated.Command.Input.Blocks[0]) == 0 {
			t.Fatalf("refused=%v: the newest message lost its image", refused)
		}
		sent, oversized := 1, 0
		for i, entry := range hydrated.History.Entries {
			side := sentImageSide(t, entry.Input.Blocks[0])
			if side == 0 {
				continue
			}
			if i < 5 {
				t.Fatalf("refused=%v: old image %d was sent and a newer one left out", refused, i)
			}
			sent++
			if side > imageprep.MaxSide {
				oversized++
			}
		}
		if (sent > 20 && oversized > 0) || (refused && oversized > 0) || (!refused && sent != 20) {
			t.Fatalf("refused=%v: %d images sent, %d of them over %d px", refused, sent, oversized, imageprep.MaxSide)
		}
	}

	earlierSent := func(adapter seam.ProviderAdapter, req seam.DispatchRequest) int {
		t.Helper()
		hydrated, _, err := authority.hydrateImages(context.Background(), adapter, req, false)
		if err != nil {
			t.Fatal(err)
		}
		sent := 0
		for _, entry := range hydrated.History.Entries {
			if sentImageSide(t, entry.Input.Blocks[0]) > 0 {
				sent++
			}
		}
		return sent
	}
	if sent := earlierSent(&gemini.Adapter{}, req); sent != 25 {
		t.Fatalf("Gemini has no such limit, but got %d of 25 earlier images", sent)
	}

	object := func(kind seam.ContentBlockType, mediaType string) seam.ContentBlock {
		ref, err := store.Put(context.Background(), []byte("bytes of "+mediaType), mediaType)
		if err != nil {
			t.Fatal(err)
		}
		return seam.ContentBlock{Type: kind, URI: store.URI(ref), Size: ref.Size, MediaType: mediaType}
	}
	result := func(isError bool, blocks ...seam.ContentBlock) seam.TranscriptEntry {
		return seam.TranscriptEntry{Input: seam.Content{Blocks: []seam.ContentBlock{{Type: seam.ContentBlockToolResult,
			ToolResult: &seam.ToolResult{ToolCallID: "call", IsError: isError, Content: seam.Content{Blocks: blocks}}}}}}
	}
	audio, resource := object(seam.ContentBlockAudio, "audio/wav"), object(seam.ContentBlockResource, "application/zip")
	req.History.Entries = append(req.History.Entries[:18:18], result(false, audio, resource, audio), result(true, large, large))
	if sent := earlierSent(&anthropic.Adapter{}, req); sent != 18 {
		t.Fatalf("19 images and 5 objects sent as text: Anthropic got %d of 18 earlier images", sent)
	}
	pdf := object(seam.ContentBlockDocument, "application/pdf")
	req.Command.Input.Blocks = append(req.Command.Input.Blocks, pdf, pdf)
	if sent := earlierSent(&anthropic.Adapter{}, req); sent != 17 {
		t.Fatalf("19 images and 2 PDFs: Anthropic got %d of 18 earlier images, want 17", sent)
	}
}

// sentImageSide is the longest side of the image a block sends, 0 for none.
func sentImageSide(t *testing.T, block seam.ContentBlock) int {
	t.Helper()
	if block.Type != seam.ContentBlockImage {
		return 0
	}
	var sent struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(block.Data, &sent); err != nil {
		t.Fatal(err)
	}
	data, err := base64.StdEncoding.DecodeString(sent.Data)
	if err != nil {
		t.Fatal(err)
	}
	width, height, err := imageprep.HeaderSize(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return max(width, height)
}
