//go:build !palacescale

package palace

// cjoin_close_unopened_test.go - Close over several databases this session
// never opened (c_close on the joined code). A session writes save, edit and
// delete frames into three databases, each state frame kind into a database of
// its own (embed, auto_embed, index_run, graph) and all four into main, then is
// killed. The files are stamped older than the catalog's clean point, so the
// next Open loads nothing. That Store's Close must decode no payload of a
// save/delete-only journal, fold every state frame kind, and leave each
// database exactly as the killed session had it.
//
// With GORMLIN_CJOIN_CLOSE_FIXTURE=<empty dir> it also writes the rollback
// fixture: <dir>/crash (as killed), <dir>/clean (after this Close),
// <dir>/manifest.txt (main, the graphframes witness format) and
// <dir>/manifest-<db>.txt (memories, the wave 2 witness format) for every
// database. The witnesses are testdata/walframes_review_wave2_witness.go.txt and
// testdata/graphframes_rollback_witness.go.txt, run in a 61309bc1d worktree.

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

var (
	joinLegacyDBs = []string{"legacy1", "legacy2", "legacy3"}
	joinStateDBs  = []string{"main", "st_auto", "st_embed", "st_graph", "st_index"}
)

type joinSession struct {
	t     *testing.T
	ctx   context.Context
	store *Store
	n     int
}

func (s *joinSession) mutate(m seam.PalaceMemoryMutation) int64 {
	s.t.Helper()
	s.n++
	m.CommandID = fmt.Sprintf("join-%d", s.n)
	receipt, err := s.store.MutateMemory(s.ctx, m)
	if err != nil {
		s.t.Fatalf("%s %s: %v", m.Action, m.Database, err)
	}
	return receipt.Memory.ID
}

func (s *joinSession) save(db string, k int) []int64 {
	var ids []int64
	for i := 0; i < k; i++ {
		ids = append(ids, s.mutate(seam.PalaceMemoryMutation{Database: db, Action: "save", Memory: seam.PalaceMemory{MemoryType: "note",
			Subject: fmt.Sprintf("%s %d", db, s.n), Content: fmt.Sprintf("entry %d of %s, (marker %d)", i, db, s.n)}}))
	}
	return ids
}

func (s *joinSession) embed(db string, id int64) {
	s.n++
	if _, err := s.store.EmbedMemory(s.ctx, seam.PalaceEmbedRequest{CommandID: fmt.Sprintf("join-%d", s.n), Database: db, MemoryID: id}); err != nil {
		s.t.Fatalf("embed %s/%d: %v", db, id, err)
	}
}

// settleFailed appends one auto_embed frame: id's queued job settles failed.
func (s *joinSession) settleFailed(db string, id int64) {
	published, _ := publishedNow(s.store, db)
	if _, err := newIndexService(s.ctx, s.store).settleAuto(db, id, published.AutoEmbeds[id], "failed", "test_failure"); err != nil {
		s.t.Fatal(err)
	}
}

func (s *joinSession) graph(db string, action seam.PalaceGraphAction, source, target int64, relation string) {
	s.n++
	m := seam.PalaceGraphMutation{CommandID: fmt.Sprintf("join-%d", s.n), Database: db, Action: action, SourceID: source, TargetID: target, RelationType: relation}
	if action == "link" {
		strength := 0.7
		m.Strength = &strength
	}
	if _, err := s.store.MutateGraph(s.ctx, m); err != nil {
		s.t.Fatalf("graph %s %s: %v", action, db, err)
	}
}

// indexRuns runs one index run per database and waits for the workers. The
// fold each run's end schedules (foldAfterIndexRunLocked) is held off by a
// retry delay, so the run's frames stay in the journal for Close to fold.
func (s *joinSession) indexRuns(dbs ...string) {
	holdOffRunFolds(s.store, dbs...)
	owner := NewIndexService(s.ctx, s.store)
	defer owner.Close()
	for _, db := range dbs {
		if _, err := owner.StartIndex(s.ctx, seam.PalaceIndexStart{CommandID: "join-index-" + db, Database: db, Archive: "all", Mode: "all"}); err != nil {
			s.t.Fatal(err)
		}
	}
	if err := cowIdle(owner, 20*time.Second); err != nil {
		s.t.Fatal(err)
	}
}

// joinManifest is every memory and graph row of db as this build reads it.
func joinManifest(t *testing.T, store *Store, db string) (string, string) {
	t.Helper()
	store.mu.Lock()
	engine, err := store.readExistingEngineLocked(db)
	store.mu.Unlock()
	if err != nil {
		t.Fatalf("read %s: %v", db, err)
	}
	return fixtureManifest(engine), graphManifest(engine)
}

func TestJoinCloseFoldsEveryFrameKindInUnopenedDatabases(t *testing.T) {
	store, dir, _ := stateTestStore(t)
	s := &joinSession{t: t, ctx: context.Background(), store: store}
	for _, db := range append(append([]string{}, joinLegacyDBs...), joinStateDBs[1:]...) {
		if _, err := store.CreateDatabase(s.ctx, seam.PalaceDatabaseCreate{CommandID: "mk-" + db, Name: db}); err != nil {
			t.Fatal(err)
		}
	}
	s.save("main", 3)
	s.save("st_index", 3)
	s.indexRuns("main", "st_index") // index_run frames (and the run's embed frames)
	for _, db := range joinLegacyDBs {
		ids := s.save(db, 4)
		replace := "revised"
		s.mutate(seam.PalaceMemoryMutation{Database: db, Action: "edit", Memory: seam.PalaceMemory{ID: ids[1]},
			Edits: []seam.PalaceMemoryEdit{{Search: "marker", Replace: &replace}}})
		s.mutate(seam.PalaceMemoryMutation{Database: db, Action: "delete", Memory: seam.PalaceMemory{ID: ids[2]}})
	}
	for _, db := range []string{"main", "st_embed"} {
		s.embed(db, s.save(db, 2)[0])
	}
	for _, db := range []string{"main", "st_auto"} {
		s.settleFailed(db, s.save(db, 2)[1])
	}
	for _, db := range []string{"main", "st_graph"} {
		ids := s.save(db, 3)
		s.graph(db, "link", ids[0], ids[1], "evolves_to")
		s.graph(db, "link", ids[1], ids[2], "relates_to")
		s.graph(db, "unlink", ids[0], ids[1], "evolves_to")
		s.graph(db, "link", ids[2], ids[0], "depends_on")
	}
	want := map[string][2]string{}
	for _, db := range append(append([]string{}, joinLegacyDBs...), joinStateDBs...) {
		memories, graph := joinManifest(t, store, db)
		want[db] = [2]string{memories, graph}
		actions := walActions(t, journalPath(dir, db))
		t.Logf("killed session: %-8s journal frames %v", db, actions)
		if legacy := strings.HasPrefix(db, "legacy"); legacy != (actions[frameKindEmbed]+actions[frameKindAutoEmbed]+actions[frameKindIndexRun]+actions[frameKindGraph] == 0) {
			t.Fatalf("%s journal frames %v", db, actions)
		}
	}
	crashed := crashCopy(t, dir)
	long := time.Now().Add(-time.Hour) // idle since the citation sweep's clean point: Open loads nothing
	entries, _ := os.ReadDir(crashed)
	for _, e := range entries {
		if err := os.Chtimes(filepath.Join(crashed, e.Name()), long, long); err != nil {
			t.Fatal(err)
		}
	}
	root := os.Getenv("GORMLIN_CJOIN_CLOSE_FIXTURE")
	if root != "" {
		copyDirFiles(t, crashed, filepath.Join(root, "crash"))
	}
	legacyJournals := map[string][]byte{}
	for _, db := range joinLegacyDBs {
		legacyJournals[db], _ = os.ReadFile(journalPath(crashed, db))
	}
	var logs syncBuffer
	second, err := Open(s.ctx, crashed, "main", slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}
	for db := range want {
		if engine, _ := publishedNow(second, db); engine != nil {
			t.Fatalf("%s was loaded at Open; the witness needs it unopened:\n%s", db, logs.String())
		}
	}
	opened := len(logs.String())
	if err := second.Close(); err != nil {
		t.Fatalf("Close: %v\n%s", err, logs.String())
	}
	closing := logs.String()[opened:]
	if strings.Contains(logs.String(), "level=ERROR") {
		t.Fatalf("an ERROR was logged:\n%s", logs.String())
	}
	for _, db := range joinLegacyDBs {
		scan := logLines(closing, "palace close scanned a journal for state frames", "database="+db+" ")
		if len(scan) != 1 || !strings.Contains(scan[0], "state_frames=0") || !strings.Contains(scan[0], "decoded_bytes=0 ") {
			t.Fatalf("%s: want one scan line with state_frames=0 decoded_bytes=0, got %v", db, scan)
		}
		if loads := logLines(logs.String(), "palace engine loaded from disk", "database="+db+" "); len(loads) != 0 {
			t.Fatalf("%s was decoded this session: %v", db, loads)
		}
		if got, _ := os.ReadFile(journalPath(crashed, db)); !bytes.Equal(got, legacyJournals[db]) {
			t.Fatalf("Close rewrote %s's save/delete-only journal", db)
		}
		t.Logf("close: %s", scan[0])
	}
	for _, db := range joinStateDBs {
		scan := logLines(closing, "palace close scanned a journal for state frames", "database="+db+" ")
		folded := logLines(closing, `msg="palace checkpoint"`, "database="+db+" ", "trigger=close")
		if len(scan) == 0 || strings.Contains(scan[0], "state_frames=0") || len(folded) != 1 {
			t.Fatalf("%s: scan %v, close checkpoint %v", db, scan, folded)
		}
		if actions := walActions(t, journalPath(crashed, db)); len(actions) != 0 {
			t.Fatalf("Close left frames in %s's journal: %v", db, actions)
		}
		t.Logf("close: %s", scan[0])
		t.Logf("close: %s", folded[0])
	}
	if root != "" {
		copyDirFiles(t, crashed, filepath.Join(root, "clean"))
		if err := os.WriteFile(filepath.Join(root, "manifest.txt"), []byte(want["main"][0]+want["main"][1]), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	third, err := Open(s.ctx, crashed, "main", slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer third.Close()
	for db, w := range want {
		memories, graph := joinManifest(t, third, db)
		if memories != w[0] || graph != w[1] {
			t.Fatalf("%s after Close differs from the killed session:\n%s%s\nwant\n%s%s", db, memories, graph, w[0], w[1])
		}
		if root != "" {
			if err := os.WriteFile(filepath.Join(root, "manifest-"+db+".txt"), []byte(w[0]), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}
