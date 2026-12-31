package jobfiles

import (
	"fmt"
	"time"
)

// Before kind folders, every job lived directly in jobs/ or jobs/archive/.
// Only offline preparation may change this layout. active.pending covers the
// whole upgrade; layout-migration.json additionally records folder renames
// until the files of every other kind have reached their own folders.
//
// On Windows it is much faster to rename a large flat folder whole for its
// most common kind, then move the exceptions one by one. Each rename stays
// on one volume and never replaces another copy.
const bulkMinimum = 200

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
	plan, err := s.readLayoutPlan()
	if err != nil {
		return err
	}
	if plan != nil {
		// A whole home might still be parked outside the inventory.
		receipt.resumed = true
		if err := s.runBulk(plan, receipt); err != nil {
			return err
		}
	}
	flat, err := listFlat(s)
	if err != nil {
		return err
	}
	readStarted := time.Now()
	files, err := s.layoutFiles(flat)
	if err != nil {
		return err
	}
	kindOf, err := s.readFlatKinds(files)
	if err != nil {
		return err
	}
	receipt.readMS = time.Since(readStarted).Milliseconds()
	if plan == nil {
		plan, err = s.planBulk(flat, kindOf)
		if err != nil {
			return err
		}
		if plan != nil {
			if err := s.runBulk(plan, receipt); err != nil {
				return err
			}
			// The whole-folder moves changed the source paths of just the
			// direct files. Any existing kind folders stayed in place.
			for i := range flat {
				f := &files[i]
				kind := plan.ActiveKind
				if f.archived {
					kind = plan.ArchiveKind
				}
				if kind != "" {
					f.folder = homeFor(kind, f.archived)
					if kindOf[f.id] == kind {
						receipt.moved(kind, *f)
					}
				}
			}
		}
	}
	movesStarted := time.Now()
	if err := s.placeLayoutFiles(files, kindOf, receipt); err != nil {
		return err
	}
	// The owner scans only visit kind folders. Never certify the profile
	// or discard the rename plan with a job file still outside their reach.
	if left, err := listFlat(s); err != nil {
		return err
	} else if len(left) != 0 {
		return fmt.Errorf("%d files remain in the old jobs layout, including %s", len(left), flatRel(left[0]))
	}
	if plan != nil {
		if err := s.files.Remove(layoutPlanFile); err != nil {
			return err
		}
	}
	receipt.movesMS = time.Since(movesStarted).Milliseconds()
	receipt.log(s.log, len(flat), time.Since(started))
	return nil
}

func (s *Store) placeLayoutFiles(files []flatFile, kindOf map[string]string, receipt *migrateReceipt) error {
	// A previous pass could move the envelope before its sidecars, and a
	// subsequent archive pass could even have filed it into a month already.
	var monthly map[string]string
	for _, f := range files {
		kind := kindOf[f.id]
		to := homeFor(kind, f.archived)
		if kind == "" {
			if monthly == nil {
				var err error
				monthly, err = s.monthlyOwners()
				if err != nil {
					return err
				}
			}
			home := monthly[f.id]
			if home == "" {
				if f.folder == Folder || f.folder == ArchiveFolder {
					return fmt.Errorf("cannot place %s: no envelope in either home; file preserved", flatRel(f))
				}
				continue // already in a kind folder, visible to ListOrphanSidecars
			}
			kind = homeKind(home)
			to = KindFolder(kind)
			if f.archived {
				to = home
			}
		}
		if f.folder == to {
			continue
		}
		if err := s.migrateMove(f, to+"/"+f.name); err != nil {
			return fmt.Errorf("move %s to %s: %w", flatRel(f), to, err)
		}
		receipt.moved(kind, f)
	}
	return nil
}

// A source missing after the listing is an error under the exclusive claim.
func (s *Store) migrateMove(f flatFile, to string) error {
	if ok, err := s.layoutExists(to); err != nil {
		return err
	} else if ok {
		return errTargetExists(to)
	}
	var err error
	for attempt := 0; attempt < 4; attempt++ { // an external reader can hold a file briefly
		if err = s.files.Move(flatRel(f), to); err == nil || IsMissing(err) {
			break
		}
		time.Sleep(time.Duration(5<<attempt) * time.Millisecond)
	}
	return err
}
