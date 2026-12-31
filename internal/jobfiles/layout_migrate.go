package jobfiles

import (
	"fmt"
	"os"
	"strings"
	"time"
)

// Under the exclusive offline claim, active.pending covers the whole pass.
// Do not start any more whole-folder moves. A single rename leaves each job
// file at its source or destination, both inventoried on the next pass.
func migrateFlatLayout(s *Store) (err error) {
	started := time.Now()
	receipt := newMigrateReceipt()
	defer func() {
		if err != nil {
			s.log.Error("jobs layout migration stopped", "module", "jobs", "receipt", true, "cause", err.Error(),
				"resumed", receipt.resumed, "elapsed_ms", time.Since(started).Milliseconds(),
				"effect", "recovery preparation remains pending; correct the cause and repeat offline preparation")
		}
	}()
	plan, err := s.legacyLayoutPlan()
	if err != nil {
		return err
	}
	receipt.resumed = plan
	var inv layoutInventory
	if err := s.layoutFiles(&inv); err != nil {
		return err
	}
	receipt.resumed = plan || len(inv.staged) != 0
	if receipt.resumed {
		s.log.Info("jobs layout migration recovering interrupted folder moves", "module", "jobs", "receipt", true,
			"plan_present", plan, "staged_folders", len(inv.staged), "sample", inv.staged[:min(len(inv.staged), 5)])
	}
	readStarted := time.Now()
	owners, err := s.readLayoutOwners(inv.files)
	if err != nil {
		return err
	}
	receipt.readMS = time.Since(readStarted).Milliseconds()
	movesStarted := time.Now()
	if err := s.placeLayoutFiles(inv.files, owners, receipt); err != nil {
		return err
	}
	if err := s.preserveStagedNonJobs(&inv); err != nil {
		return err
	}
	for _, folder := range inv.staged {
		if err := s.files.Remove(folder); err != nil { // never recursive
			return fmt.Errorf("retire interrupted jobs folder %s: %w", folder, err)
		}
	}
	if err := s.verifyFlatCleared(); err != nil {
		return err
	}
	if plan {
		if err := s.files.Remove(layoutPlanFile); err != nil {
			return err
		}
	}
	receipt.movesMS = time.Since(movesStarted).Milliseconds()
	receipt.log(s.log, &inv, time.Since(started))
	return nil
}

func (s *Store) placeLayoutFiles(files []flatFile, owners map[string]layoutOwner, receipt *migrateReceipt) error {
	for _, f := range files {
		owner, known := owners[strings.ToLower(f.id)]
		to := homeFor(owner.kind, f.archived)
		switch {
		case !known:
			if f.kind != "" && !f.staged {
				continue // already visible to ListOrphanSidecars
			}
			to = leftoverFolder(f.archived)
		case f.month != "":
			// The folder is authoritative, even for a month move interrupted
			// between the sidecar and envelope renames.
			to = KindArchiveMonthFolder(owner.kind, f.month)
		case f.archived && owner.month != "":
			to = KindArchiveMonthFolder(owner.kind, owner.month)
		}
		if f.folder == to {
			continue
		}
		if err := s.migrateMove(flatRel(f), to+"/"+f.name); err != nil {
			return fmt.Errorf("move %s to %s: %w", flatRel(f), to, err)
		}
		if known {
			receipt.moved(owner.kind, f)
		} else {
			receipt.leftovers++
			receipt.leftoverBytes += f.size
		}
	}
	return nil
}

// Owner scans only visit kind folders. Don't retire the plan with a job
// file still at either root or an interrupted move still parked beside it.
func (s *Store) verifyFlatCleared() error {
	if err := s.requireAbsent(activeBulk, archiveBulk); err != nil {
		return err
	}
	for _, folder := range []string{Folder, ArchiveFolder} {
		abs, err := s.files.Path(folder)
		if err != nil {
			return err
		}
		entries, err := os.ReadDir(abs)
		if IsMissing(err) {
			continue
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if f, ok := flatEntry(layoutDir{folder: folder}, entry); ok {
				return fmt.Errorf("file remains in the old jobs layout: %s", flatRel(f))
			}
		}
	}
	return nil
}

// A source missing after the listing is an error under the exclusive claim.
func (s *Store) migrateMove(from, to string) error {
	var err error
	for attempt := 0; attempt < 4; attempt++ { // an external reader can hold a file briefly
		if ok, err := s.layoutExists(to); err != nil {
			return err
		} else if ok {
			return errTargetExists(to)
		}
		if err = s.files.Move(from, to); err == nil || IsMissing(err) {
			break
		}
		time.Sleep(time.Duration(5<<attempt) * time.Millisecond)
	}
	return err
}
