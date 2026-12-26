//go:build !palacescale

package palace

// walframes_review_kill_test.go — walframes review (gormlin_bugs:580 cost 3):
// a real process kill, not a fault hook. A child copy of this test binary
// writes every state frame kind, then is killed (TerminateProcess on Windows)
// right after an acknowledged append of each kind, and at each stage of an
// off-lock checkpoint. At the kill point the child holds the Store lock, so
// nothing changes after it writes the image of the engine it had published;
// the parent reopens the files the dead process left and wants exactly that.

import (
	"bytes"
	"context"
	"encoding/gob"
	"fmt"
	"log/slog"
	"os"

	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// TestWalframesReviewKillChild is the child: it runs only with
// WFREVIEW_CHILD_DIR set, and never returns on its own once it reaches its
// kill point.
func TestWalframesReviewKillChild(t *testing.T) {
	dir := os.Getenv("WFREVIEW_CHILD_DIR")
	if dir == "" {
		t.Skip("parent process")
	}
	mode, expected := os.Getenv("WFREVIEW_CHILD_MODE"), os.Getenv("WFREVIEW_CHILD_EXPECTED")
	ctx := context.Background()
	store, err := Open(ctx, dir, "main", slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})))
	if err != nil {
		t.Fatal(err)
	}
	closeOnCleanup(t, store)
	store.ConfigureEmbedding(EmbeddingConfig{Revision: 1, OllamaURL: engineTestServer(t).URL, Model: "test-embed:latest", TimeoutSeconds: 10})
	// freeze runs with store.mu held: it writes the published engine's image,
	// says where it is, and keeps the lock until the parent kills it.
	freeze := func(label string) {
		engine := store.engines["main"]
		var buf bytes.Buffer
		if err := gob.NewEncoder(&buf).Encode(engine); err != nil {
			panic(err)
		}
		if err := os.WriteFile(expected, buf.Bytes(), 0o644); err != nil {
			panic(err)
		}
		fmt.Printf("WFREVIEW-AT %s seq=%d memories=%d\n", label, engine.AppliedWALSequence, len(engine.Memories))
		_ = os.Stdout.Sync()
		for {
			time.Sleep(time.Hour)
		}
	}
	ack := func(kind string) {
		if mode == "append:"+kind {
			store.mu.Lock()
			freeze(mode)
		}
	}
	a := engineTestSave(t, store, "a", "alpha", "alpha body")
	b := engineTestSave(t, store, "b", "beta", "beta body")
	c := engineTestSave(t, store, "c", "gamma", "gamma body")
	stateTestEmbed(t, store, "embed-a", a)
	ack("embed")
	published, _ := publishedNow(store, "main")
	if _, err := newIndexService(ctx, store).settleAuto("main", c, published.AutoEmbeds[c], "failed", "review_failure"); err != nil {
		t.Fatal(err)
	}
	ack("auto_embed")
	if err := engineTestIndexRun(ctx, store); err != nil {
		t.Fatal(err)
	}
	ack("index_run")
	strength := 0.5 // graph frames (gormlin_bugs:582): a bidirectional link, a link, an unlink
	for _, m := range []seam.PalaceGraphMutation{
		{CommandID: "link-ab", Database: "main", Action: "link", SourceID: a, TargetID: b, RelationType: "relates_to", Strength: &strength, Bidirectional: true},
		{CommandID: "link-ac", Database: "main", Action: "link", SourceID: a, TargetID: c, RelationType: "depends_on", Strength: &strength},
		{CommandID: "unlink-ab", Database: "main", Action: "unlink", SourceID: a, TargetID: b, RelationType: "relates_to", Bidirectional: true},
	} {
		if _, err := store.MutateGraph(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	ack("graph")
	stage := strings.TrimPrefix(mode, "checkpoint:")
	store.mu.Lock()
	store.ckpt.floor = 1 // the limit becomes a quarter of the snapshot: the next append schedules a checkpoint
	store.ckpt.hook = func(at, _ string) error {
		switch {
		case at == "encoded" && stage != "encoded":
			time.Sleep(300 * time.Millisecond) // writes land during the encode; the swap must carry them
		case at == stage && at == "renamed":
			freeze(mode) // the swap holds the lock here
		case at == stage:
			store.mu.Lock()
			freeze(mode)
		}
		return nil
	}
	store.mu.Unlock()
	for i := 0; ; i++ {
		id := engineTestSave(t, store, fmt.Sprintf("w-%d", i), fmt.Sprintf("written %d", i), "written while a checkpoint may run")
		stateTestEmbed(t, store, fmt.Sprintf("we-%d", i), id)
	}
}
