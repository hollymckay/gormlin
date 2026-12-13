package palace

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func createTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := Open(t.Context(), dir, "gormlin", slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	waitOpenSweep(t, store)
	return store, dir
}

func requireDatabaseCode(t *testing.T, err error, want seam.Code) {
	t.Helper()
	var typed seam.TypedError
	if !errors.As(err, &typed) || typed.Code != want {
		t.Fatalf("got %v, want typed %s", err, want)
	}
}

func TestCreateDatabaseReopensWithoutLosingCatalogFields(t *testing.T) {
	store, dir := createTestStore(t)
	store.mu.Lock()
	store.crosslinks.revision = 7
	if err := store.saveCatalogLocked(); err != nil {
		store.mu.Unlock()
		t.Fatal(err)
	}
	store.mu.Unlock()
	request := seam.PalaceDatabaseCreate{CommandID: "create-agents-1", Name: "agents", Description: "Agent instruction sources"}
	first, err := store.CreateDatabase(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if first.Database.Name != "agents" || first.Database.Description != request.Description || first.Database.CreatedAt == "" || first.SavedAt == "" {
		t.Fatalf("incomplete applied receipt: %+v", first)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(t.Context(), dir, "gormlin", slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	waitOpenSweep(t, reopened)
	if reopened.crosslinks.revision != 7 {
		t.Fatalf("crosslink revision lost: %d", reopened.crosslinks.revision)
	}
	items, _, err := reopened.Databases(t.Context())
	if err != nil || len(items) != 2 || items[0].Name != "agents" || items[1].Name != "gormlin" {
		t.Fatalf("cold catalog read: %+v, %v", items, err)
	}
	if _, err := reopened.readExistingEngineLocked("agents"); err != nil {
		t.Fatalf("created snapshot unavailable: %v", err)
	}
	_, err = reopened.CreateDatabase(t.Context(), request)
	requireDatabaseCode(t, err, seam.CodeCommitConflict)
	_, err = reopened.CreateDatabase(t.Context(), seam.PalaceDatabaseCreate{CommandID: "create-agents-2", Name: request.Name, Description: request.Description})
	requireDatabaseCode(t, err, seam.CodeCommitConflict)
	_, err = reopened.CreateDatabase(t.Context(), seam.PalaceDatabaseCreate{CommandID: "bad", Name: "../agents"})
	requireDatabaseCode(t, err, seam.CodeProtocolUnqualified)
}

func TestCreateDatabaseCatalogFailureLeavesNoPublishedGhostAndRetryWorks(t *testing.T) {
	store, dir := createTestStore(t)
	// This blocks only the catalog temporary file; the new snapshot can be
	// written, so the failure happens at the second half of the operation.
	block := filepath.Join(dir, "_gormlin-meta.gob.tmp")
	if err := os.Mkdir(block, 0o700); err != nil {
		t.Fatal(err)
	}
	request := seam.PalaceDatabaseCreate{CommandID: "create-agents-failure", Name: "agents"}
	_, err := store.CreateDatabase(t.Context(), request)
	requireDatabaseCode(t, err, seam.CodeRouteUnavailable)
	if _, ok := store.catalog[request.Name]; ok {
		t.Fatal("failed creation published catalog entry in memory")
	}
	if _, ok := store.engines[request.Name]; ok {
		t.Fatal("failed creation retained engine in memory")
	}
	if err := os.Remove(block); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(t.Context(), dir, "gormlin", slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	waitOpenSweep(t, reopened)
	items, _, err := reopened.Databases(t.Context())
	if err != nil || len(items) != 1 || items[0].Name != "gormlin" {
		t.Fatalf("failed create leaked into cold catalog: %+v, %v", items, err)
	}
	receipt, err := reopened.CreateDatabase(t.Context(), request)
	if err != nil || receipt.Database.Name != "agents" {
		t.Fatalf("retry after failure = %+v, %v", receipt, err)
	}
}

func TestCreateDatabaseRecoversOnlyAnEmptyUncataloguedSnapshot(t *testing.T) {
	store, dir := createTestStore(t)
	path := filepath.Join(dir, "agents.gob")
	store.mu.Lock()
	created, err := store.prepareDatabaseSnapshotLocked("agents", path)
	store.mu.Unlock()
	if err != nil || !created {
		t.Fatalf("prepare interrupted snapshot: created=%t err=%v", created, err)
	}
	// Simulate a crash before the catalog flush by reopening this directory.
	reopened, err := Open(t.Context(), dir, "gormlin", slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	waitOpenSweep(t, reopened)
	receipt, err := reopened.CreateDatabase(t.Context(), seam.PalaceDatabaseCreate{CommandID: "recover-orphan", Name: "agents"})
	if err != nil || receipt.Database.Name != "agents" {
		t.Fatalf("empty orphan recovery = %+v, %v", receipt, err)
	}
	// An uncatalogued snapshot with data is not an empty crashed create.
	unsafePath := filepath.Join(dir, "uncatalogued.gob")
	reopened.engines["uncatalogued"] = &snapshotData{Name: "uncatalogued", NextID: 2,
		Memories: map[int64]*Memory{1: {ID: 1, Content: "existing data"}}}
	if err := reopened.saveSnapshotLocked("uncatalogued"); err != nil {
		t.Fatal(err)
	}
	delete(reopened.engines, "uncatalogued")
	_, err = reopened.CreateDatabase(t.Context(), seam.PalaceDatabaseCreate{CommandID: "unsafe-orphan", Name: "uncatalogued"})
	requireDatabaseCode(t, err, seam.CodeRouteUnavailable)
	if _, err := os.Stat(unsafePath); err != nil {
		t.Fatalf("existing orphan was removed: %v", err)
	}
}
