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
	"github.com/jeffpierce/gormlin/internal/seam"
)

// A chat with 25 screenshots of a 3840 px screen died: Anthropic refuses more
// than 20 images when one is over 2000 px (gormlin_bugs:538). The oldest are
// left out of the first request, and all of them once the provider refused.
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
