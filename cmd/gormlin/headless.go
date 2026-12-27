package main

// headless.go covers headless execution.

import (
	"context"
	"errors"
	"fmt"
	"github.com/jeffpierce/gormlin/internal/providerhost"
	"io"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/homes"
	palacestore "github.com/jeffpierce/gormlin/internal/palace"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/singleinstance"
	toolspalacebackup "github.com/jeffpierce/gormlin/internal/tools/palacebackup"
	toolspalacebootstrap "github.com/jeffpierce/gormlin/internal/tools/palacebootstrap"
	toolspalacecitations "github.com/jeffpierce/gormlin/internal/tools/palacecitations"
	toolspalacemaintenance "github.com/jeffpierce/gormlin/internal/tools/palacemaintenance"
	toolspalacerecall "github.com/jeffpierce/gormlin/internal/tools/palacerecall"
	toolspalacesimilarity "github.com/jeffpierce/gormlin/internal/tools/palacesimilarity"
	"github.com/jeffpierce/gormlin/internal/usage"
)

// headlessPalace is the Palace side of a windowless run: the store, the index
// service, the recall/whiff and crosslink surfaces, and the configuration
// snapshot they were built under. It exists so runHeadless can hand exactly the
// same inputs to startToolFace that window_normal.go hands it — one face
// construction, two boot paths, no second copy (toolface.go, faceComposition).
type headlessPalace struct {
	store       *palacestore.Store
	index       *palacestore.IndexService
	surfaces    palaceSurfaces
	maintenance palaceMaintenanceWiring
	// similarity and backup are the two surfaces this round added
	// (palace_similarity.go, palace_backup.go). They are carried HERE, on the
	// headless side, because the tool face is the only consumer either has without
	// a window: a headless run builds no bridge at all, so the two similarity
	// queries and the three backup verbs are unreachable on this path and the
	// families are what the witness exercises. Both are nil-safe.
	similarity palaceSimilarityWiring
	backup     palaceBackupWiring
	// citations and bootstrap are the two surfaces the citations/bootstrap step
	// added (palace_citations.go, palace_bootstrap.go), carried HERE for the same
	// reason the two above are: a headless run builds no bridge, so the citations
	// query and the bootstrap query are unreachable on this path and the two tool
	// families are what the witness exercises. Both are nil-safe.
	citations palaceCitationsWiring
	bootstrap palaceBootstrapWiring
	revision  uint64
	dataRoot  string
	// storedFace is this revision's palace_tool_faces list, carried even
	// when no Palace directory is configured: a hook-only face is still a face,
	// and the stored list is what a boot with no --tool-face flag reads.
	storedFace []seam.FaceConfig
}

func runHeadless(ctx context.Context, flags cliFlags, stdout io.Writer, db *homes.Homes, usageStore *usage.Store, authority *config.Authority, startConfig func() error, conversationID string, rootOwner *singleinstance.Holder, log *slog.Logger) (err error) {
	reason := "no-window"
	if flags.dumpTranscript {
		reason = "dump-transcript"
	} else {
		providers, openErr := startHeadlessProviders(ctx, authority, db, usageStore, flags, log, startConfig)
		if openErr != nil {
			return openErr
		}
		defer func() { err = errors.Join(err, closeHostProviders(providers, log)) }()
		mcpClients := newExternalMCPClients(ctx, authority, log, authority.Current().Config.DataRoot)
		defer func() { err = errors.Join(err, mcpClients.Close()) }()
		side, closePalace, palaceErr := openHeadlessPalace(ctx, authority, rootOwner, log)
		if palaceErr != nil {
			return palaceErr
		}
		defer func() { err = errors.Join(err, closePalace()) }()
		if side.store != nil && providers != nil {
			side.store.SetRemoteEmbedder(providerhost.NewPalaceEmbedder(authority, providers, log))
		}
		// The receipt an operator reads to know the headless host can answer a
		// recall and serve a whiff, without reading source: recall_wired says the
		// service exists, whiff_databases says which explicitly named databases
		// the involuntary channel may read.
		log.Info("boot receipt", "module", string(seam.ModulePalaceRecall), "receipt", true,
			"stage", "palace-recall", "recall_wired", side.surfaces.recall.Service != nil,
			"whiff_wired", side.surfaces.recall.whiffService() != nil,
			"whiff_databases", side.surfaces.recall.Whiff.Databases(),
			"crosslink_wired", side.surfaces.crosslink != nil,
			"graph_context_wired", side.surfaces.graphContext != nil,
			"maintenance_wired", side.maintenance.maintenance != nil,
			"index_coverage_wired", side.maintenance.coverage != nil,
			// The two flags this round adds. similarity_coverage_wired is reported
			// beside similarity_wired because they are different facts: the first says
			// a neighbors read can be answered at all, the second says its four
			// cohort-coverage counts are the index-coverage projection's and not the
			// seam's documented zeros (palace_similarity.go).
			"similarity_wired", side.similarity.service != nil,
			"similarity_coverage_wired", side.similarity.coverageWired,
			"backup_wired", side.backup.backupService() != nil,
			// The two flags the citations/bootstrap step adds. bootstrap_profiles_wired
			// is reported beside bootstrap_wired because they are different facts: the
			// first says an explicit `scope` call can be answered at all, the second says
			// a `profile` name has a registry to be looked up in — and a host without one
			// must refuse `profile` by name rather than treat it as an empty match.
			"citations_wired", side.citations.citationsService() != nil,
			"bootstrap_wired", side.bootstrap.bootstrapService() != nil,
			"bootstrap_profiles_wired", side.bootstrap.profilesWired)
		// The tool face, through the SAME startToolFace the windowed path calls
		// (toolface.go). `--tool-face` therefore binds with no window, which is
		// what the Claude Code hook and the headless witness need; before this
		// call the flags parsed, validated and then bound nothing.
		//
		// This defer is registered AFTER closePalace's, so LIFO stops the face
		// before the store it serves closes — the same order closePalaceOwners
		// uses on the windowed path, and the order `--exit-after-seconds` takes
		// on its way out. Runtime.Close logs the stop receipt.
		// stored and configAuthority are the palace.tool_face half: the stored
		// selection this boot reads when no --tool-face flag was given, and the
		// authority whose later live edit reaches the running face through
		// Rebind (toolface_config.go). Passed here so the HEADLESS path can
		// witness a rebind — the windowed path gets the same two through
		// windowFace.
		face := startToolFace(faceComposition{flags: flags, revision: side.revision, dataRoot: side.dataRoot,
			stored: side.storedFace, configAuthority: authority,
			readPermissionTier: facePermissionTierReader(authority),
			palace:             side.store, index: side.index, surfaces: side.surfaces, maintenance: side.maintenance,
			similarity: side.similarity, backup: side.backup,
			citations: side.citations, bootstrap: side.bootstrap}, log)
		defer face.Close()
		if face != nil {
			// Without any debug selection: what an operator (or the witness) needs
			// in order to call this face — the EFFECTIVE address, the families
			// actually mounted, and the ones that were named and are not serving.
			// One receipt per face, each with its own id, active access and cause: a
			// sibling that failed to bind never hides behind one that serves.
			for _, state := range face.States() {
				log.Info("boot receipt", "module", string(seam.ModulePalaceToolFace), "receipt", true,
					"stage", "palace-tool-face", "face_id", state.ID, "serving", state.Serving, "address", state.Address,
					"configured_listen", state.Listen, "label", state.Label, "families", state.Families,
					"access", state.Access, "unavailable", state.Unavailable, "hook", state.HookEnabled,
					"source", state.Source, "config_revision", state.ConfigRevision, "cause", state.Cause)
			}
		}
	}
	log.Info("boot receipt", "module", "cli", "receipt", true, "stage", "message-authority", "status", "not-constructed", "reason", reason)
	if flags.dumpTranscript {
		return dumpTranscript(ctx, stdout, db, conversationID)
	}
	reason = waitForExit(ctx, log, flags.exitAfterSeconds)
	log.Info("boot receipt", "module", "cli", "receipt", true, "stage", "run-complete", "reason", reason)
	return nil
}

// openHeadlessPalace gives the headless path the SAME Palace store and the same
// recall/whiff wiring the windowed path owns (window_normal.go), because the
// diagnostic and hook consumers of recall are not window-scoped: the tool face
// serves the Claude Code hook with no window at all, and until this call existed
// `--no-window` had no palace.Store to serve it from.
//
// It is deliberately the same three steps window_normal.go takes, in the same
// order — Open, ConfigureEmbedding, SetEmbeddingConfigReader — so a later live
// configuration edit reaches the headless store exactly as it reaches the
// windowed one, and one path cannot drift into reading a stale embedding profile
// the other rejects. Dump-transcript does not open it: that path reads the
// transcript and touches no Palace byte.
//
// The face is started by runHeadless from what this call returns, through the
// one shared startToolFace; nothing about the face is constructed here.
func openHeadlessPalace(ctx context.Context, authority *config.Authority, rootOwner *singleinstance.Holder, log *slog.Logger) (headlessPalace, func() error, error) {
	snapshot := authority.Current()
	cfg := snapshot.Config
	// Carried even when there is no Palace: a hook-only face still reports the
	// revision it came up under and still spills under the real data root.
	side := headlessPalace{revision: snapshot.Revision, dataRoot: cfg.DataRoot,
		storedFace: cfg.PalaceToolFaces}
	if cfg.MemoryDatabaseDirectory == "" {
		// Not a failure: a data root with no Palace directory configured is a
		// host with no Palace, and saying so is better than inventing a path.
		log.Info("boot receipt", "module", string(seam.ModulePalaceRecall), "receipt", true,
			"stage", "palace-open", "status", "not-configured", "reason", "no-memory-database-directory")
		return side, func() error { return nil }, nil
	}
	palace, _, err := openOwnedPalace(ctx, cfg, rootOwner, log)
	if err != nil {
		return side, func() error { return nil }, fmt.Errorf("open private palace store: %w", err)
	}
	if err := palace.EnsureAgentsDatabase(ctx); err != nil {
		return side, func() error { return nil }, errors.Join(err, palace.Close())
	}
	migrateRetiredRoleTools(ctx, palace, log)
	palace.ConfigureEmbedding(palacestore.EmbeddingConfig{OllamaURL: cfg.MemoryEmbeddingOllamaURL,
		Model: cfg.MemoryEmbeddingModel, KeepAlive: cfg.MemoryEmbeddingKeepAlive,
		TimeoutSeconds: cfg.MemoryEmbeddingTimeout,
		AccountID:      cfg.MemoryEmbeddingAccountID, ContextTokens: cfg.MemoryEmbeddingContextTokens})
	palace.SetEmbeddingConfigReader(func(readCtx context.Context) (palacestore.EmbeddingConfig, error) {
		live, readErr := authority.Read(readCtx)
		liveCfg := live.Config
		return palacestore.EmbeddingConfig{Revision: live.Revision, OllamaURL: liveCfg.MemoryEmbeddingOllamaURL,
			Model: liveCfg.MemoryEmbeddingModel, KeepAlive: liveCfg.MemoryEmbeddingKeepAlive,
			TimeoutSeconds: liveCfg.MemoryEmbeddingTimeout,
			AccountID:      liveCfg.MemoryEmbeddingAccountID, ContextTokens: liveCfg.MemoryEmbeddingContextTokens}, readErr
	})
	// The index service the palace_index family mounts on, with the headless run's
	// own lifetime, exactly as window_normal.go builds it with the window's.
	index := palacestore.NewIndexService(ctx, palace)
	log.Info("boot receipt", "module", string(seam.ModulePalaceRecall), "receipt", true,
		"stage", "palace-open", "status", "open", "database", cfg.MemoryDefaultDatabase,
		"config_revision", snapshot.Revision)
	side.store, side.index = palace, index
	// nil registry: the headless path has no agent tool registry of its own, so the
	// tool face mounts the crosslink family per face from FamilyDeps instead
	// (palace_crosslink.go says so at the parameter).
	side.surfaces = composePalaceSurfaces(nil, palace, cfg.MemoryDefaultDatabase, log)
	// nil Deps, honestly: a headless run builds no bridge at all, so the receipt
	// reports bridge_routes_mounted=false and bridge_present=false rather than
	// implying the five crosslink/graph routes are reachable here. The graph context
	// service still reaches palace_graph's `context`/`expand` actions through the
	// tool face's FamilyDeps (toolface.go, familyDeps), which is the other flag on
	// the same line.
	logPalaceCrosslinkReceipt(side.surfaces, log)
	// The audit/repair service and the index-coverage projection, over the SAME
	// AuthorityProjection recall built above — the windowed path's wiring exactly
	// (palace_maintenance.go). Without this, a headless boot served
	// gormlin.palace.maintenance.audit.v1 as ERR-ROUTE-UNAVAILABLE and any audit
	// that did reach it reported coverage_unavailable=index_coverage_unwired.
	side.maintenance = composePalaceMaintenance(palace, side.surfaces.recall.Authority,
		cfg.MemoryEmbeddingModel, snapshot.Revision, configEmbeddingPin(authority), log)
	side.maintenance.bindRecallCoverage(side.surfaces.recall, log)
	// Similarity takes the SAME index-coverage service the audit and palace_index's
	// `coverage` action read, so the four cohort-coverage fields cannot report
	// different numbers for one snapshot (palace_similarity.go, "THE COVERAGE
	// FIELDS"). It is built AFTER maintenance for exactly that reason — the windowed
	// path orders it the same way, in composeWindowPalace.
	side.similarity = composePalaceSimilarity(palace, side.maintenance.coverage, authority,
		cfg.MemoryEmbeddingModel, snapshot.Revision, log)
	// Backup holds the Store itself as seam.PalaceBackupService; there is no second
	// writer to construct (palace_backup.go). Until this line
	// internal/palace/backup.go had zero runtime consumer, which is what blocked the
	// contract's rehearsal witness and the repair gate's backup receipt.
	side.backup = composePalaceBackup(palace, log)
	// Citations reads the Store as a ProjectionSource and nothing else. Until this
	// line internal/palace's NewCitationsService had zero callers outside its own
	// package, which is the whole of what the 2f palace-citations verdict recorded:
	// "entirely unwired ... no composition-root caller of NewCitationsService".
	side.citations = composePalaceCitations(palace, log)
	// Bootstrap reads the native Palace profile registry; config edits project to
	// that registry through the same binding as the windowed composition.
	side.bootstrap = composePalaceBootstrap(palace, authority, log)
	// The palace_recall and palace_maintenance families reach this path through
	// toolface.FamilyDeps.Recall/.Maintenance (toolface.go, familyDeps), NOT through
	// an agent registry: a headless run owns none, which is the same reason
	// composePalaceSurfaces was handed nil above. The receipt reports that state
	// rather than leaving a reader to infer it from the absence of a line — each
	// family's service is wired or it is not, and agent_registry=false says why no
	// agent-tool registration happened here.
	log.Info("boot receipt", "module", string(seam.ModulePalaceRecall), "receipt", true,
		"stage", "palace-agent-tools", "agent_registry", false,
		"recall_service_wired", side.surfaces.recall.recallService() != nil,
		"maintenance_service_wired", side.maintenance.maintenance != nil,
		"similarity_service_wired", side.similarity.service != nil,
		"backup_service_wired", side.backup.backupService() != nil,
		"citations_service_wired", side.citations.citationsService() != nil,
		"bootstrap_service_wired", side.bootstrap.bootstrapService() != nil,
		"face_families", toolspalacerecall.FamilyName+","+toolspalacemaintenance.FamilyName+
			","+toolspalacesimilarity.FamilyName+","+toolspalacebackup.FamilyName+
			","+toolspalacecitations.FamilyName+","+toolspalacebootstrap.FamilyName)
	// Index service before store, the dependency order closePalaceOwners uses.
	return side, func() error {
		side.bootstrap.close()
		return errors.Join(index.Close(), palace.Close())
	}, nil
}
