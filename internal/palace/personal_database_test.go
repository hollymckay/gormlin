package palace

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func personalWriter(ctx context.Context, agent, operation string) context.Context {
	return seam.WithWriter(ctx, seam.WriterStamp{Kind: seam.WriterKindWork, Principal: agent, OperationID: operation})
}

func TestEnsurePersonalDatabaseCreatesAndReplaysAsExisting(t *testing.T) {
	store, err := Open(t.Context(), t.TempDir(), "gormlin", nil)
	if err != nil {
		t.Fatal(err)
	}
	waitOpenSweep(t, store)
	agent := seam.OpaqueID("agent:prime:main")
	first, err := store.EnsurePersonalDatabase(personalWriter(t.Context(), string(agent), "op-1"), agent)
	if err != nil || !first.Created || first.Database != personalDatabaseName(agent) || len(first.Database) != 62 {
		t.Fatalf("first ensure = %+v, %v", first, err)
	}
	second, err := store.EnsurePersonalDatabase(personalWriter(t.Context(), string(agent), "op-2"), agent)
	if err != nil || second.Created || second.Database != first.Database {
		t.Fatalf("second ensure = %+v, %v", second, err)
	}
}

func TestEnsurePersonalDatabaseSerializesConcurrentFirstUse(t *testing.T) {
	store, err := Open(t.Context(), t.TempDir(), "gormlin", nil)
	if err != nil {
		t.Fatal(err)
	}
	waitOpenSweep(t, store)
	const count = 8
	results := make(chan seam.PalacePersonalDatabase, count)
	errors := make(chan error, count)
	var group sync.WaitGroup
	for i := 0; i < count; i++ {
		group.Add(1)
		go func(i int) {
			defer group.Done()
			agent := seam.OpaqueID("agent:clock")
			result, err := store.EnsurePersonalDatabase(personalWriter(t.Context(), string(agent), string(rune('a'+i))), agent)
			results <- result
			errors <- err
		}(i)
	}
	group.Wait()
	close(results)
	close(errors)
	created := 0
	name := ""
	for result := range results {
		if result.Created {
			created++
		}
		if name == "" {
			name = result.Database
		} else if result.Database != name {
			t.Fatalf("concurrent results differ: %q / %q", name, result.Database)
		}
	}
	for err := range errors {
		if err != nil {
			t.Fatal(err)
		}
	}
	if created != 1 {
		t.Fatalf("created count = %d, want exactly one", created)
	}
}

func TestEnsurePersonalDatabaseReturnsTargetAndRefusesCorruptExisting(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(t.Context(), dir, "gormlin", nil)
	if err != nil {
		t.Fatal(err)
	}
	waitOpenSweep(t, store)
	agent := seam.OpaqueID("agent:writer")
	name := personalDatabaseName(agent)
	if got, err := store.EnsurePersonalDatabase(t.Context(), agent); err != nil || got.Database != name || !got.Created {
		t.Fatalf("first ensure = %+v, %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".gob"), []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := store.EnsurePersonalDatabase(personalWriter(t.Context(), string(agent), "op-2"), agent)
	if err == nil || got.Database != name || got.Created {
		t.Fatalf("corrupt existing database was replaced or hidden: %+v, %v", got, err)
	}
	bytes, readErr := os.ReadFile(filepath.Join(dir, name+".gob"))
	if readErr != nil || string(bytes) != "corrupt" {
		t.Fatalf("existing corrupt bytes changed: %q, %v", bytes, readErr)
	}
}
