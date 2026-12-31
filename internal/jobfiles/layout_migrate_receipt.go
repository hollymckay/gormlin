package jobfiles

import (
	"log/slog"
	"sort"
	"strings"
	"time"
)

type migrateTally struct {
	envelopes, files int
	bytes            int64
}

// migrateReceipt is what one migration pass did. It is filled by one goroutine (moves are sequential).
type migrateReceipt struct {
	perKind map[string]*migrateTally
	bulk    []string // "jobs -> jobs/command"
	readMS  int64    // reading the envelopes' kinds
	bulkMS  int64    // the folder renames
	movesMS int64    // the single-file moves
	resumed bool     // a pass interrupted earlier was finished
}

func newMigrateReceipt() *migrateReceipt { return &migrateReceipt{perKind: map[string]*migrateTally{}} }

func (r *migrateReceipt) moved(kind string, f flatFile) {
	t := r.perKind[kind]
	if t == nil {
		t = &migrateTally{}
		r.perKind[kind] = t
	}
	t.files++
	t.bytes += f.size
	if f.ext == "" {
		t.envelopes++
	}
}

func (r *migrateReceipt) log(log *slog.Logger, flat int, elapsed time.Duration) {
	kinds := make([]string, 0, len(r.perKind))
	moved, envelopes, total := 0, 0, int64(0)
	for kind, t := range r.perKind {
		kinds = append(kinds, kind)
		moved, envelopes, total = moved+t.files, envelopes+t.envelopes, total+t.bytes
	}
	sort.Strings(kinds)
	for _, kind := range kinds {
		t := r.perKind[kind]
		log.Info("jobs layout migration moved a kind", "module", "jobs", "receipt", true, "kind", kind,
			"envelopes", t.envelopes, "files", t.files, "bytes", t.bytes, "to", KindFolder(kind)+" and "+KindArchiveFolder(kind))
	}
	log.Info("jobs layout migration finished", "module", "jobs", "receipt", true, "flat_files", flat,
		"moved", moved, "envelopes", envelopes, "bytes", total, "kinds", strings.Join(kinds, ","), "folder_renames", strings.Join(r.bulk, "; "),
		"failed", 0, "left_unknown", 0, "resumed", r.resumed,
		"read_kinds_ms", r.readMS, "folder_renames_ms", r.bulkMS, "file_moves_ms", r.movesMS, "elapsed_ms", elapsed.Milliseconds())
}
