package message

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/provider/anthropic"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// A chat with more pictures than one request carries leaves the oldest out by
// itself: one INFO line with the counts, never WARN. At the default level the
// log file has that line once per chat, not once per request.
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
	log, read := defaultLevelLogFile(t)
	filed := New(Config{Store: newFakeStore(), Classifier: fakeClassifier{}, ImageObjects: store, Logger: log})
	t.Cleanup(filed.Close)
	for _, chat := range []seam.OpaqueID{"chat-a", "chat-a", "chat-b", "chat-a"} {
		req.Command.ConversationID = chat
		if _, _, err := filed.hydrateImages(context.Background(), &anthropic.Adapter{}, req, false); err != nil {
			t.Fatal(err)
		}
	}
	lines := read("message: earlier images omitted from request")
	if len(lines) != 2 || !strings.Contains(lines[0], `"conversation_id":"chat-a"`) || !strings.Contains(lines[1], `"conversation_id":"chat-b"`) ||
		!strings.Contains(lines[0], `"level":"INFO"`) || !strings.Contains(lines[0], `"image_replay_omitted_objects":`) {
		t.Fatalf("the log file must have one line per chat:\n%s", strings.Join(lines, "\n"))
	}
}

type unsavedNoticeStore struct{ *fakeStore }

func (unsavedNoticeStore) ListConversationNotices(context.Context, seam.AttachmentCoordinate) ([]seam.ConversationNotice, error) {
	return nil, nil
}
func (unsavedNoticeStore) RecordConversationNotice(_ context.Context, _ seam.AttachmentCoordinate, notice seam.ConversationNotice, _ seam.OpaqueID) (seam.ConversationNotice, error) {
	return notice, errors.New("disk full")
}

// The chat tells the person that older pictures are left out. When that notice
// could not be saved nothing tells them, so that failure warns with its cause,
// which Diagnostics shows; the trimming itself stays INFO.
func TestUnsavedImageNoticeWarns(t *testing.T) {
	var out bytes.Buffer
	ring := diag.NewRing()
	log := slog.New(diag.New(slog.NewTextHandler(&out, nil), diag.NewRingHandler(ring))).With("module", "message")
	authority := New(Config{Store: unsavedNoticeStore{newFakeStore()}, Classifier: fakeClassifier{}, Logger: log})
	t.Cleanup(authority.Close)
	req := seam.DispatchRequest{Command: seam.SendCommand{ConversationID: "chat", Origin: &seam.AcceptedOrigin{}}}
	authority.reportImageReplay(context.Background(), req, imageTally{omittedObjects: 1}, "context_assembly", log)
	if got := out.String(); strings.Count(got, "level=WARN") != 1 || !strings.Contains(got, "cause=\"disk full\"") ||
		!strings.Contains(got, "level=INFO msg=\"message: earlier images omitted from request\"") {
		t.Fatalf("an unsaved notice must warn beside the INFO trimming line:\n%s", got)
	}
	if rows, _, _, _, _ := ring.Snapshot(0, 10); len(rows) != 1 || rows[0].Cause != "disk full" {
		t.Fatalf("Diagnostics must show why: %+v", rows)
	}
}
