//go:build !palacescale

package palace

// journal_checkpoint_offlock_test.go — the off-lock checkpoint: a crash at any
// stage leaves files that reopen exactly, and writes made while it encodes are
// carried into the rebased journal, never lost and never applied twice.

import (
	"context"

	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func stateTestEmbed(t *testing.T, store *Store, command string, id int64) {
	t.Helper()
	if _, err := store.EmbedMemory(context.Background(), seam.PalaceEmbedRequest{CommandID: command, Database: "main", MemoryID: id}); err != nil {
		t.Fatalf("embed %s: %v", command, err)
	}
}

var carriedFrames = regexp.MustCompile(`trigger=wal_size .*carried_frames=(\d+)`)

// TestOffLockCheckpointKeepsWritesMadeDuringItsEncode holds a size-triggered
// checkpoint after its encode while saves and embeds land: it carries them.
// It holds a second one while an on-lock checkpoint (a copy_forward; graph
// links are frames since gormlin_bugs:582) lands: it is abandoned. Then
// checkpoints run free under four concurrent writers.
// Every write is in the published engine and the files reopen to exactly it.
func TestOffLockCheckpointKeepsWritesMadeDuringItsEncode(t *testing.T) {
	store, dir, logs := stateTestStore(t)
	held, release := make(chan struct{}), make(chan struct{})
	var holdNext atomic.Bool
	holdNext.Store(true)
	store.mu.Lock()
	store.ckpt.floor = 1 // the limit becomes a quarter of the snapshot
	store.ckpt.hook = func(at, _ string) error {
		if at == "encoded" && holdNext.CompareAndSwap(true, false) {
			held <- struct{}{}
			<-release
		}
		return nil
	}
	store.mu.Unlock()
	ids := []int64{}
	saveUntilHeld := func(prefix string) {
		for i := 0; ; i++ {
			ids = append(ids, engineTestSave(t, store, fmt.Sprintf("%s-%d", prefix, i), prefix, fmt.Sprintf("%s body %d", prefix, i)))
			select {
			case <-held:
				return
			default:
			}
		}
	}
	saveUntilHeld("seed")
	const during = 6
	for i := 0; i < during/2; i++ {
		id := engineTestSave(t, store, fmt.Sprintf("during-%d", i), fmt.Sprintf("during %d", i), "written while the checkpoint encodes")
		stateTestEmbed(t, store, fmt.Sprintf("during-embed-%d", i), id)
		ids = append(ids, id)
	}
	release <- struct{}{}
	store.ckpt.wg.Wait()
	match := carriedFrames.FindStringSubmatch(logs.String())
	if match == nil {
		t.Fatalf("the held checkpoint did not commit:\n%s", logs.String())
	}
	if n, _ := strconv.Atoi(match[1]); n < during {
		t.Fatalf("the held checkpoint carried %d frames, %d were written during its encode", n, during)
	}

	holdNext.Store(true)
	saveUntilHeld("second")
	copied, err := store.MutateMemory(context.Background(), seam.PalaceMemoryMutation{CommandID: "copy", Database: "main", Action: "copy_forward",
		Memory: seam.PalaceMemory{ID: ids[0]}})
	if err != nil {
		t.Fatal(err)
	}
	ids = append(ids, copied.Memory.ID)
	release <- struct{}{}
	store.ckpt.wg.Wait()
	if !strings.Contains(logs.String(), `msg="palace checkpoint abandoned"`) || !strings.Contains(logs.String(), "cause=journal_rewritten") {
		t.Fatalf("a checkpoint encoded across an on-lock checkpoint was not abandoned:\n%s", logs.String())
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	errs := []error{}
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 12; i++ {
				receipt, err := store.MutateMemory(context.Background(), seam.PalaceMemoryMutation{CommandID: fmt.Sprintf("w%d-%d", w, i),
					Database: "main", Action: "save", Memory: seam.PalaceMemory{MemoryType: "note", Subject: fmt.Sprintf("w%d %d", w, i), Content: "concurrent body"}})
				if err == nil {
					_, err = store.EmbedMemory(context.Background(), seam.PalaceEmbedRequest{CommandID: fmt.Sprintf("w%d-e%d", w, i), Database: "main", MemoryID: receipt.Memory.ID})
				}
				mu.Lock()
				if err != nil {
					errs = append(errs, err)
				} else {
					ids = append(ids, receipt.Memory.ID)
				}
				mu.Unlock()
			}
		}(w)
	}
	wg.Wait()

	store.ckpt.wg.Wait()
	if len(errs) > 0 {
		t.Fatalf("concurrent writes failed: %v", errs)
	}
	published, _ := publishedNow(store, "main")
	want := engineImage(t, published)
	for _, id := range ids {
		if want.Memories[id] == nil {
			t.Fatalf("memory %d written during checkpoints is missing", id)
		}
	}
	if len(want.Memories) != len(ids) {
		t.Fatalf("the engine has %d memories, %d were written", len(want.Memories), len(ids))
	}
	if got, _ := reopenImage(t, crashCopy(t, dir)); !reflect.DeepEqual(got, want) {
		t.Fatalf("after concurrent checkpoints the files reopen differently: %s differs", firstEngineDifference(got, want))
	}
}
