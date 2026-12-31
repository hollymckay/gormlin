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
	perKind       map[string]*migrateTally
	leftovers     int // files moved without a matching envelope
	leftoverBytes int64
	readMS        int64 // reading the envelopes' kinds
	movesMS       int64 // the single-file moves
	resumed       bool  // a pass interrupted earlier was finished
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

func (r *migrateReceipt) log(log *slog.Logger, inv *layoutInventory, elapsed time.Duration) {
	kinds := make([]string, 0, len(r.perKind))
	moved, envelopes, total := r.leftovers+len(inv.nonJobs), 0, r.leftoverBytes+inv.nonJobBytes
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
	if r.leftovers > 0 {
		log.Info("jobs layout migration preserved leftover files", "module", "jobs", "receipt", true, "files", r.leftovers, "bytes", r.leftoverBytes,
			"cause", "no retained envelope", "folders", leftoverFolders, "effect", "visible under Archived jobs for explicit deletion")
	}
	log.Info("jobs layout migration finished", "module", "jobs", "receipt", true, "flat_files", inv.flat,
		"moved", moved, "envelopes", envelopes, "bytes", total, "kinds", strings.Join(kinds, ","),
		"failed", 0, "leftovers", r.leftovers, "non_job_files", len(inv.nonJobs), "resumed", r.resumed,
		"read_kinds_ms", r.readMS, "file_moves_ms", r.movesMS, "elapsed_ms", elapsed.Milliseconds())
}
