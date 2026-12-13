package conversation

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// TestMeasureRealTranscriptReads opens a COPY of a real transcript the way the
// app does (read window, first history page, older pages, facts, an append)
// and says how many bytes each step read. It runs only when
// GORMLIN_MEASURE_TRANSCRIPT names the copied file; it fails when any step
// reads the whole file.
func TestMeasureRealTranscriptReads(t *testing.T) {
	path := os.Getenv("GORMLIN_MEASURE_TRANSCRIPT")
	if path == "" {
		t.Skip("GORMLIN_MEASURE_TRANSCRIPT is not set")
	}
	name := filepath.Base(path)
	raw, err := hex.DecodeString(strings.TrimSuffix(strings.TrimPrefix(name, "gen-"), ".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	id := string(raw)
	files, err := NewTranscriptFiles(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	size := info.Size()
	ctx := context.Background()

	began := time.Now()
	unlock := files.lockConv(id, "measure")
	state, _, _, err := files.state(id)
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	windowTook := time.Since(began)
	t.Logf("file %d bytes; read window %d lines in %v", size, len(state.ordered), windowTook)

	began = time.Now()
	first, err := files.captureHistory(ctx, seam.ConversationAttachment{ConversationID: seam.OpaqueID(id)}, historyCursor{}, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("first history page: %d groups, %d bytes read, older cursor at byte %d, head generation %d, %v",
		len(first.groups), first.read.decodedBytes, first.older, first.coordinate.Generation, time.Since(began))
	if first.read.decodedBytes >= size {
		t.Fatalf("the first page read %d bytes of a %d byte file", first.read.decodedBytes, size)
	}
	transcriptID, _ := TranscriptID(id)
	cursor := historyCursor{TranscriptID: transcriptID, BeforeByte: first.older}
	for page := 1; page <= 3 && cursor.BeforeByte > 0; page++ {
		began = time.Now()
		older, err := files.captureHistory(ctx, seam.ConversationAttachment{ConversationID: seam.OpaqueID(id)}, cursor, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("older page %d: %d groups, %d bytes read, next cursor at byte %d, %v", page, len(older.groups), older.read.decodedBytes, older.older, time.Since(began))
		if older.read.decodedBytes >= size {
			t.Fatalf("older page %d read %d bytes of a %d byte file", page, older.read.decodedBytes, size)
		}
		cursor.BeforeByte = older.older
	}

	for _, fact := range []string{factRoot, factMeta, modelChoiceFactName, factHead} {
		var value json.RawMessage
		began = time.Now()
		found, err := files.ReadFact(ctx, id, fact, &value)
		if err != nil {
			t.Fatal(err)
		}
		shown := string(value)
		if len(shown) > 160 {
			shown = shown[:160] + "..."
		}
		t.Logf("fact %s found=%v in %v: %s", fact, found, time.Since(began), shown)
	}

	began = time.Now()
	if err := files.AppendFact(ctx, id, "measure_probe", map[string]string{"at": time.Now().UTC().Format(time.RFC3339Nano)}); err != nil {
		t.Fatal(err)
	}
	t.Logf("append took %v; loads=%d (1 means the window was read once and kept)", time.Since(began), files.loads.Load())
	if files.loads.Load() != 1 {
		t.Fatalf("the window was read %d times", files.loads.Load())
	}
}
