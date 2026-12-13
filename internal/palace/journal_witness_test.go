package palace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/gob"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func TestNativeMemoryJournalWitness(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	store, err := Open(ctx, dir, "main", slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	waitOpenSweep(t, store)
	legacyView, err := store.AcquireView(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	start, err := store.CurrentGeneration(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	snapshotPath, walPath := filepath.Join(dir, "main.gob"), filepath.Join(dir, "main.gob.wal")
	snapshotBefore, _ := os.ReadFile(snapshotPath)
	walBefore, _ := os.ReadFile(walPath)
	created, err := store.MutateMemory(ctx, seam.PalaceMemoryMutation{CommandID: "journal-save", Database: "main", Action: "save",
		Memory: seam.PalaceMemory{MemoryType: "note", Subject: "journal subject", Content: "journal body"}})
	if err != nil {
		t.Fatal(err)
	}
	committed, err := store.CurrentGeneration(ctx, "main")
	if err != nil || committed.Digest == start.Digest || committed.Sequence <= start.Sequence {
		t.Fatalf("generation did not advance: %+v %v", committed, err)
	}
	current, err := store.AcquireView(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	if current.MemoryCount() != 1 || legacyView.MemoryCount() != 0 {
		t.Fatalf("view boundary changed: current=%d old=%d", current.MemoryCount(), legacyView.MemoryCount())
	}
	current.Release()
	legacyView.Release()
	walAfterSave, _ := os.ReadFile(walPath)
	if bytes.Equal(walBefore, walAfterSave) {
		t.Fatal("save did not append to journal")
	}
	snapshotAfterSave, _ := os.ReadFile(snapshotPath)
	if !bytes.Equal(snapshotBefore, snapshotAfterSave) {
		t.Fatal("ordinary save rewrote snapshot")
	}

	// A separate Store reopens the journal.
	reopened, err := Open(ctx, dir, "main", slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	waitOpenSweep(t, reopened)

	// Seed an existing vector through a checkpoint, then prove a metadata-only
	// per-memory update preserves both vector and model identity in its WAL image.
	reopened.mu.Lock()
	engine, err := reopened.readExistingEngineLocked("main")
	if err != nil {
		reopened.mu.Unlock()
		t.Fatal(err)
	}
	memory := engine.Memories[created.Memory.ID]
	memory.Vector = []float32{0.25, 0.5, 0.75}
	memory.EmbedModel, memory.EmbedModelVersion, memory.EmbedModelDigest = "embed-v1", "v1", "abc123"
	if err := reopened.saveSnapshotLocked("main"); err != nil {
		reopened.mu.Unlock()
		t.Fatal(err)
	}
	lineage := engine.PersistenceLineageID
	checkpointSequence := engine.AppliedWALSequence
	reopened.mu.Unlock()
	checkpointSnapshot, _ := os.ReadFile(snapshotPath)
	_, err = reopened.MutateMemory(ctx, seam.PalaceMemoryMutation{CommandID: "journal-edit", Database: "main", Action: "save",
		Memory: seam.PalaceMemory{ID: created.Memory.ID, MemoryType: "fact", Subject: "journal subject", Content: "journal body"}})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(snapshotPath); !bytes.Equal(checkpointSnapshot, got) {
		t.Fatal("metadata-only edit rewrote snapshot")
	}
	stored, err := reopened.Get(ctx, "main", created.Memory.ID)
	if err != nil || len(stored.Vector) != 3 || stored.EmbedModel != "embed-v1" || stored.EmbedModelVersion != "v1" || stored.EmbedModelDigest != "abc123" {
		t.Fatalf("metadata edit lost embedding identity: %+v %v", stored, err)
	}

	// A non-memory writer (graph, catalog, semantic embed) checkpoints the
	// loaded snapshot through saveSnapshotLocked while retaining the committed
	// WAL lineage/sequence. Keep the old pair to simulate a crash after
	// snapshot rename but before the WAL header reset.
	oldWAL, _ := os.ReadFile(walPath)
	_, _, highestBeforeCheckpoint, _, err := parseJournal(oldWAL)
	if err != nil {
		t.Fatal(err)
	}
	reopened.mu.Lock()
	checkpointErr := reopened.saveSnapshotLocked("main")
	reopened.mu.Unlock()
	if checkpointErr != nil {
		t.Fatalf("non-memory checkpoint: %v", checkpointErr)
	}
	checkpointSnapshot, _ = os.ReadFile(snapshotPath)
	checkpointData, err := decodeSnapshotBytes(checkpointSnapshot)
	if err != nil || checkpointData.PersistenceLineageID != lineage ||
		checkpointData.AppliedWALSequence != highestBeforeCheckpoint || checkpointSequence >= highestBeforeCheckpoint {
		t.Fatalf("non-memory checkpoint lineage/sequence = %q/%d, want %q/%d after %d: %v",
			checkpointData.PersistenceLineageID, checkpointData.AppliedWALSequence, lineage, highestBeforeCheckpoint, checkpointSequence, err)
	}
	crashReplay, _, err := replayJournalArtifacts(checkpointSnapshot, oldWAL, "main")
	if err != nil || crashReplay.Memories[created.Memory.ID] == nil || crashReplay.AppliedWALSequence != highestBeforeCheckpoint ||
		len(crashReplay.Memories[created.Memory.ID].Vector) != 3 {
		t.Fatalf("snapshot-renamed/old-WAL replay = seq %d memory %+v: %v", crashReplay.AppliedWALSequence, crashReplay.Memories[created.Memory.ID], err)
	}
	checkpointReopen, err := Open(ctx, dir, "main", slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	waitOpenSweep(t, checkpointReopen)
	checkpointReadback, err := checkpointReopen.Get(ctx, "main", created.Memory.ID)
	if err != nil || len(checkpointReadback.Vector) != 3 || checkpointReadback.EmbedModelDigest != "abc123" {
		t.Fatalf("non-memory checkpoint reopen lost vector/model identity: %+v %v", checkpointReadback, err)
	}

	_, err = reopened.MutateMemory(ctx, seam.PalaceMemoryMutation{CommandID: "journal-content-edit", Database: "main", Action: "save",
		Memory: seam.PalaceMemory{ID: created.Memory.ID, MemoryType: "fact", Subject: "journal subject", Content: "changed body"}})
	if err != nil {
		t.Fatal(err)
	}
	stored, err = reopened.Get(ctx, "main", created.Memory.ID)
	if err != nil || len(stored.Vector) != 0 || stored.EmbedModel != "" || stored.EmbedModelVersion != "" || stored.EmbedModelDigest != "" {
		t.Fatalf("content edit retained stale embedding identity: %+v %v", stored, err)
	}
	if _, err := reopened.MutateMemory(ctx, seam.PalaceMemoryMutation{CommandID: "journal-delete", Database: "main", Action: "delete",
		Memory: seam.PalaceMemory{ID: created.Memory.ID}}); err != nil {
		t.Fatal(err)
	}
	if view, err := reopened.AcquireView(ctx, "main"); err != nil {
		t.Fatal(err)
	} else if view.MemoryCount() != 0 {
		t.Fatalf("delete not visible through projection view: %d", view.MemoryCount())
	} else {
		view.Release()
	}

	finalSnapshot, _ := os.ReadFile(snapshotPath)
	finalWAL, _ := os.ReadFile(walPath)
	if _, _, err := replayJournalArtifacts(finalSnapshot, append(append([]byte(nil), finalWAL...), 0, 0), "main"); err != nil {
		t.Fatalf("incomplete final frame refused: %v", err)
	}
	f, err := os.OpenFile(walPath, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte{0, 0}); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	recovered, err := Open(ctx, dir, "main", slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	waitOpenSweep(t, recovered)
	if _, err := recovered.Get(ctx, "main", created.Memory.ID); err == nil {
		t.Fatal("deleted memory reappeared after torn-tail recovery")
	}
	if got, _ := os.ReadFile(walPath); !bytes.Equal(got, finalWAL) {
		t.Fatal("reopen did not truncate incomplete final frame")
	}

	// An incomplete payload after a complete, checksummed length header is also
	// a torn final frame and is truncated on reopen.
	tornPayload := append([]byte(nil), finalWAL...)
	var frameLength [4]byte
	binary.BigEndian.PutUint32(frameLength[:], 128)
	tornPayload = append(tornPayload, frameLength[:]...)
	lengthDigest := sha256.Sum256(frameLength[:])
	tornPayload = append(tornPayload, lengthDigest[:]...)
	tornPayload = append(tornPayload, 1, 2, 3)
	if err := os.WriteFile(walPath, tornPayload, 0o600); err != nil {
		t.Fatal(err)
	}
	payloadRecovery, err := Open(ctx, dir, "main", slog.Default())
	if err != nil {
		t.Fatalf("incomplete final payload should recover: %v", err)
	}
	waitOpenSweep(t, payloadRecovery)
	if _, err := payloadRecovery.Get(ctx, "main", created.Memory.ID); err == nil {
		t.Fatal("deleted memory reappeared while recovering incomplete payload")
	}
	if got, _ := os.ReadFile(walPath); !bytes.Equal(got, finalWAL) {
		t.Fatal("reopen did not truncate incomplete final payload")
	}

	// A flipped length bit in a previously complete saved frame must fail closed,
	// even if the changed length would otherwise look like an incomplete tail.
	corruptLength := append([]byte(nil), finalWAL...)
	_, firstFrame, err := decodeJournalHeader(corruptLength)
	if err != nil || firstFrame+4 > len(corruptLength) {
		t.Fatalf("saved journal frame header = %d, %v", firstFrame, err)
	}
	corruptLength[firstFrame+1] ^= 0x10
	declaredLength := binary.BigEndian.Uint32(corruptLength[firstFrame : firstFrame+4])
	remaining := len(corruptLength) - firstFrame - 4 - sha256.Size
	if declaredLength == 0 || declaredLength > 64<<20 || uint64(declaredLength)+sha256.Size <= uint64(remaining) {
		t.Fatalf("corrupted length %d with %d bytes remaining does not model a bounded torn-tail misclassification", declaredLength, remaining)
	}
	if err := os.WriteFile(walPath, corruptLength, 0o600); err != nil {
		t.Fatal(err)
	}
	lengthRecovery, err := Open(ctx, dir, "main", slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	waitOpenSweep(t, lengthRecovery)
	if _, err := lengthRecovery.Get(ctx, "main", created.Memory.ID); err == nil {
		t.Fatal("saved WAL with corrupted frame length opened successfully")
	}
	if got, _ := os.ReadFile(walPath); !bytes.Equal(got, corruptLength) {
		t.Fatal("refusing corrupted frame length modified the saved WAL")
	}
	if err := os.WriteFile(walPath, finalWAL, 0o600); err != nil {
		t.Fatal(err)
	}
	corrupt := append([]byte(nil), finalWAL...)
	corrupt[len(corrupt)-1] ^= 0xff
	if _, _, err := replayJournalArtifacts(finalSnapshot, corrupt, "main"); err == nil {
		t.Fatal("complete bad-checksum frame was accepted")
	}

	// A checkpoint snapshot renamed before WAL rotation must skip already
	// applied frames and preserve the materialized state.
	materialized, _, err := replayJournalArtifacts(finalSnapshot, finalWAL, "main")
	if err != nil {
		t.Fatal(err)
	}
	var checkpoint bytes.Buffer
	if err := gob.NewEncoder(&checkpoint).Encode(materialized); err != nil {
		t.Fatal(err)
	}
	postRename, _, err := replayJournalArtifacts(checkpoint.Bytes(), finalWAL, "main")
	if err != nil || postRename.AppliedWALSequence != materialized.AppliedWALSequence || len(postRename.Memories) != 0 {
		t.Fatalf("snapshot-before-WAL-reset recovery = %+v, %v", postRename, err)
	}

	walEnd, _ := os.Stat(walPath)
	t.Logf("ordinary add/edit/delete wrote WAL bytes only after conversion/checkpoint: snapshot=%d final_wal=%d sequence=%d; conversion snapshot=%d bytes", len(finalSnapshot), walEnd.Size(), materialized.AppliedWALSequence, len(checkpointSnapshot))
}
