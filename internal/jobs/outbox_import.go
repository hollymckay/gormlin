package jobs

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// SetLegacyJobWakeImporter connects pre-queue enrollments to the inbox owner.
func (s *Store) SetLegacyJobWakeImporter(importWake func(context.Context, seam.JobResultOutboxRecord) error) {
	s.resolutionMu.Lock()
	s.importWake = importWake
	s.resolutionMu.Unlock()
}

func (s *Store) importLegacyJobWake(ctx context.Context, row seam.JobResultOutboxRecord) error {
	s.resolutionMu.RLock()
	restore := s.importWake
	s.resolutionMu.RUnlock()
	if restore == nil {
		return nil
	}
	release := s.claimRebuild(row.Result.Source.JobID)
	if release == nil {
		return nil
	}
	defer release()
	// A concurrent restore may have finished the transfer since the list was captured.
	s.mu.Lock()
	_, current, err := s.retainedOutboxRow(row)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if current.InboxItemID != "" || current.State != seam.JobResultEnrolled {
		return nil
	}
	return restore(ctx, current)
}

// LegacyJobResults returns pre-queue publications for the offline inbox
// upgrade. The result ID, receipt and original item are already assigned.
func (s *Store) LegacyJobResults() ([]seam.JobResultOutboxRecord, error) {
	all, err := s.commandRows()
	if err != nil {
		return nil, err
	}
	var rows []seam.JobResultOutboxRecord
	for _, row := range all {
		if !row.legacy {
			continue
		}
		b, err := s.load(seam.JobTarget{JobID: row.key.id})
		if err != nil {
			return nil, err
		}
		if legacyJobWake(b.Delivery) {
			rows = append(rows, *b.Delivery)
		}
	}
	return rows, nil
}

func legacyJobWake(d *seam.JobResultOutboxRecord) bool {
	return d != nil && d.State == seam.JobResultEnrolled && d.InboxItemID == "" && d.Publication != nil && d.Publication.Wake.WorkOriginID != ""
}
