package message

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/provider/anthropic"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// A chat with more pictures than one request carries leaves the oldest out by
// itself: one INFO line with the counts, never WARN.
func TestOmittedEarlierImagesAreInfo(t *testing.T) {
	store := objects.Store{Root: t.TempDir()}
	ref, err := store.Put(context.Background(), witnessPNG(t), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	picture := seam.ContentBlock{Type: seam.ContentBlockImage, URI: store.URI(ref), Size: ref.Size, MediaType: "image/png"}
	req := seam.DispatchRequest{Command: seam.SendCommand{Input: seam.Content{Blocks: []seam.ContentBlock{picture, picture}}}}
	for range 40 {
		req.History.Entries = append(req.History.Entries, seam.TranscriptEntry{Input: seam.Content{Blocks: []seam.ContentBlock{picture}}})
	}
	var out bytes.Buffer
	authority := New(Config{Store: newFakeStore(), Classifier: fakeClassifier{}, ImageObjects: store,
		Logger: slog.New(slog.NewTextHandler(&out, nil))})
	t.Cleanup(authority.Close)
	if _, _, err := authority.hydrateImages(context.Background(), &anthropic.Adapter{}, req, false); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); strings.Contains(got, "level=WARN") || !strings.Contains(got, "level=INFO msg=\"message: earlier images omitted from request\"") ||
		!strings.Contains(got, "image_replay_omitted_objects=") {
		t.Fatalf("omitted images must be one INFO line:\n%s", got)
	}
}
