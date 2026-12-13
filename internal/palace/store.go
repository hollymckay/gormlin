package palace

import (
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"github.com/jeffpierce/gormlin/internal/seam"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Store struct {
	mu                    sync.RWMutex
	dir, defaultDB        string
	catalog               map[string]*DatabaseMeta
	palaceProfiles        []seam.PalaceProfile
	palaceProfileRevision uint64
	palaceProfilesReady   bool
	engines               map[string]*snapshotData
	embedding             EmbeddingConfig
	embeddingReader       func(context.Context) (EmbeddingConfig, error)
	embeddingGate         chan struct{} // local embedder requests in flight (embedding_config.go)
	remoteEmbeddingGate   chan struct{} // hosted embedder requests in flight
	remoteEmbedder        seam.PalaceRemoteEmbedder
	embeddingPool         embeddingPool // one keep-alive transport to the embedder (embedding_pool.go)
	autoIndex             *IndexService
	log                   *slog.Logger
	// generations orders published projections in memory; receipts live in the snapshot. acquired: last view acquired (projection_diagnostics.go).
	generations, acquired map[string]Generation
	unreadable            projectionUnreadable // per database: from a failed projection read until a good one (projection_unreadable.go)
	agentsWritten         agentsChangeHub      // raised where an agents-database write commits (agents_changes.go)
	// Crosslinks are catalog-owned and never move a database Generation digest.
	crosslinks *crosslinkState
	// labeler is the composition's optional writer-label resolver
	// (writer_wire.go). It is read without the Store lock.
	labeler               atomic.Pointer[WriterLabeler]
	similarityMu          sync.Mutex
	similarityClosed      bool
	similarityProjections map[*SimilarityProjection]struct{}
	similarityPrimary     *SimilarityProjection // most recently registered; graph/recall traversal reads it
	// cite holds citation edge follow-ups still pending and their retry loop
	// (citation_edges_retry.go); guarded by mu.
	cite citationRetryState
	// citeStop is closed by Close and stops the citation retry loop.
	citeStop chan struct{}
	// citeOpenSwept is closed when Open's citation sweep has ended
	// (citation_edges_open_sweep.go).
	citeOpenSwept chan struct{}

	// published records each engine's files and Generation token; reloadCause
	// names why a dropped engine reloads (engine_published.go).
	published   map[string]*publishedEngine
	reloadCause map[string]string
	lockWatch   storeLockWatch  // long store-lock holds (store_lock_watch.go)
	ckpt        checkpointState // size-triggered and Close checkpoints (journal_checkpoint_offlock.go)
	draft       *engineCOW      // the in-flight commit's copy, logged when it publishes (engine_cow.go); guarded by mu
}

func Open(ctx context.Context, dir, defaultDB string, log *slog.Logger) (*Store, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if log == nil {
		log = slog.Default()
	}
	if strings.TrimSpace(dir) == "" || !filepath.IsAbs(dir) {
		return nil, errors.New("palace: database directory must be absolute")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("palace: create database directory: %w", err)
	}
	if !validName(defaultDB) {
		return nil, errors.New("palace: invalid default database name")
	}
	s := &Store{dir: filepath.Clean(dir), defaultDB: defaultDB, catalog: map[string]*DatabaseMeta{}, engines: map[string]*snapshotData{},
		generations: map[string]Generation{}, crosslinks: newCrosslinkState(), log: log, citeStop: make(chan struct{}), citeOpenSwept: make(chan struct{})}
	s.removeStaleTemps() // no checkpoint or journal write can exist before Open returns (store_open_stale_tmp.go)
	if err := s.loadCatalog(filepath.Join(s.dir, "_gormlin-meta.gob")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("palace: decode catalog: %w", err)
	}
	if len(s.catalog) == 0 {
		if err := s.loadLegacyCatalog(filepath.Join(s.dir, "_meta.gob")); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("palace: decode legacy catalog: %w", err)
		}
	}
	s.cite.startClean(time.Now().UTC())
	if _, ok := s.catalog[s.defaultDB]; !ok {
		if err := s.createLocked(s.defaultDB, "Gormlin memory"); err != nil {
			return nil, err
		}
	}
	// Writes since the clean point re-land what a crash lost, and a pending
	// follow-up resumes, after Open returns (citation_edges_open_sweep.go).
	s.cite.running = true
	go s.openCitationSweep(s.citeStop)
	return s, nil
}

func (s *Store) loadCatalog(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var snap catalogSnapshot
	if err := gob.NewDecoder(f).Decode(&snap); err != nil {
		return err
	}
	for name, meta := range snap.Databases {
		if !validName(name) || meta == nil {
			return errors.New("palace: invalid database catalog entry")
		}
		s.catalog[name] = meta
	}
	s.palaceProfiles = seam.ClonePalaceProfiles(snap.PalaceProfiles)
	s.palaceProfileRevision = snap.PalaceProfileRevision
	s.palaceProfilesReady = snap.PalaceProfilesInitialized
	// The crosslink fields are additive on this same file: an
	// older file leaves them at zero and adoption normalizes that to empty
	// state at revision 0. Nothing is backfilled and no byte is rewritten; a
	// class-0 row is classified ON READ through the one shared classifier and an
	// unclassable one stays at class 0, quarantined and reported
	// (crosslink_legacy_import.go).
	started := time.Now()
	state, report, err := adoptCrosslinkCatalog(snap, path)
	if err != nil {
		return err
	}
	s.crosslinks = state
	s.cite.adopt(snap.CitationPending)
	s.cite.adoptClean(snap.CitationCleanAt)
	crosslinkImportDiagnostic(s.log, report, started)
	return nil
}

// saveCatalogLocked is the one writer of `_gormlin-meta.gob`. It carries the
// crosslink fields too, so a catalog write for any other
// reason — a created database, a changed default — can never drop crosslink
// rows, the next handle, the revision or the receipts. The temporary file is
// flushed to disk before the rename, so a replaced catalog is never a partially
// written one.
func (s *Store) saveCatalogLocked() error {
	tmp := filepath.Join(s.dir, "_gormlin-meta.gob.tmp")
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	crosslink := s.crosslinkStateLocked()
	crossEdges, nextCrossID, crosslinkRevision := crosslink.crosslinkCatalogFields()
	err = gob.NewEncoder(f).Encode(catalogSnapshot{Databases: s.catalog, DefaultDatabase: s.defaultDB,
		PalaceProfilesInitialized: s.palaceProfilesReady, PalaceProfileRevision: s.palaceProfileRevision,
		PalaceProfiles: seam.ClonePalaceProfiles(s.palaceProfiles),
		CrossEdges:     crossEdges, NextCrossID: nextCrossID, CrosslinkRevision: crosslinkRevision,
		CrossReceipts: crosslink.legacyReceipts, CrosslinkReplayV2: crosslink.replay, CitationPending: s.cite.rows(),
		CitationCleanAt: s.cite.cleanPoint()})
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, filepath.Join(s.dir, "_gormlin-meta.gob"))
}
func validName(name string) bool {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || trimmed != name || name == "." || name == ".." || strings.HasSuffix(name, ".") || strings.ContainsAny(name, `/\\:`) {
		return false
	}
	base := strings.ToUpper(strings.SplitN(name, ".", 2)[0])
	if base == "_META" || base == "_GORMLIN-META" || base == "CON" || base == "PRN" || base == "AUX" || base == "NUL" {
		return false
	}
	if len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && base[3] >= '1' && base[3] <= '9' {
		return false
	}
	return true
}
func (s *Store) createLocked(name, description string) error {
	if !validName(name) {
		return errors.New("palace: invalid database name")
	}
	if _, ok := s.catalog[name]; ok {
		return nil
	}
	if _, err := os.Stat(filepath.Join(s.dir, name+".gob")); err == nil {
		if _, err := s.loadEngineLocked(name); err != nil {
			return fmt.Errorf("palace: preserve existing database %q: %w", name, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	} else {
		if err := rejectOrphanJournal(s.dir, name); err != nil {
			return err
		}
		s.engines[name] = &snapshotData{Name: name, Memories: map[int64]*Memory{}, NextID: 1, OutEdges: map[int64][]*Edge{}, InEdges: map[int64][]*Edge{}, BrowserImports: map[string]browserAnswerImport{}, InstructionSnapshots: map[string]instructionSnapshot{}, EmbeddingReceipts: map[string]semanticEmbeddingReceipt{}, GraphReceipts: map[string]graphMutationReceipt{}}
		if err := s.checkpointLocked(name, "create"); err != nil {
			return err
		}
	}
	s.catalog[name] = &DatabaseMeta{Name: name, Description: description, CreatedAt: time.Now().UTC()}
	return s.saveCatalogLocked()
}

func (s *Store) loadEngineLocked(name string) (*snapshotData, error) {
	if engine := s.engines[name]; engine != nil {
		return engine, nil
	}
	files, err := statEngineFiles(s.dir, name)
	if errors.Is(err, os.ErrNotExist) {
		if _, walErr := os.Stat(journalPath(s.dir, name)); walErr == nil {
			return nil, errors.New("palace: journal exists without its snapshot")
		} else if !errors.Is(walErr, os.ErrNotExist) {
			return nil, walErr
		}
		engine := &snapshotData{Name: name, Memories: map[int64]*Memory{}, NextID: 1, OutEdges: map[int64][]*Edge{}, InEdges: map[int64][]*Edge{}}
		ensureSnapshotMaps(engine)
		s.engines[name] = engine
		return engine, nil
	}
	if err != nil {
		return nil, err
	}
	p, err := s.loadPublishedLocked(name, files, "not_loaded", "")
	if err != nil {
		return nil, fmt.Errorf("palace: load database %q: %w", name, err)
	}
	return p.snap, nil
}

// saveSnapshotLocked checkpoints name whole. Tests call it; product callers
// name their trigger through checkpointLocked.
func (s *Store) saveSnapshotLocked(name string) error { return s.checkpointLocked(name, "unnamed") }

// checkpointLocked persists name's engine whole under the Store lock; trigger
// names why in the checkpoint INFO (journal_diagnostics.go).
func (s *Store) checkpointLocked(name, trigger string) error {
	engine := s.engines[name]
	if engine == nil {
		return errors.New("palace: database is not loaded")
	}
	if err := s.ensureJournalLineageLocked(name, engine); err != nil {
		return err
	}
	return s.checkpointJournalLocked(name, engine, trigger)
}

func (s *Store) Databases(_ context.Context) ([]seam.PalaceDatabase, string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]seam.PalaceDatabase, 0, len(s.catalog))
	for _, meta := range s.catalog {
		out = append(out, seam.PalaceDatabase{Name: meta.Name, Description: meta.Description, CreatedAt: meta.CreatedAt.UTC().Format(time.RFC3339Nano)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, s.defaultDB, nil
}
func (s *Store) Recent(_ context.Context, database string, limit int) ([]seam.PalaceMemory, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if database == "" {
		database = s.defaultDB
	}
	if _, ok := s.catalog[database]; !ok {
		return nil, fmt.Errorf("palace: database %q not found", database)
	}
	engine, err := s.readExistingEngineLocked(database)
	if err != nil {
		return nil, err
	}
	if limit < 1 || limit > 100 {
		limit = 50
	}
	out := make([]seam.PalaceMemory, 0, len(engine.Memories))
	for _, memory := range engine.Memories {
		if memory == nil {
			continue
		}
		wire := s.memoryToWire(*memory)
		out = append(out, wire)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt > out[j].UpdatedAt })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
