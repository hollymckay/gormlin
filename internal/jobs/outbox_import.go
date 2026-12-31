package jobs

import (
	"context"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// SetLegacyJobWakeImporter connects pre-queue enrollments to the inbox owner.
func (s *Store) SetLegacyJobWakeImporter(importWake func(context.Context, seam.JobResultOutboxRecord) error) {
	s.resolutionMu.Lock()
	s.importWake = importWake
	s.resolutionMu.Unlock()
}

func (s *Store) importLegacyJobWake(ctx context.Context, snapshot body) error {
	s.resolutionMu.RLock()
	restore := s.importWake
	s.resolutionMu.RUnlock()
	if restore == nil {
		return nil
	}
	release := s.claimRebuild(snapshot.Record.JobID)
	if release == nil {
		return nil
	}
	defer release()
	// A concurrent restore may have finished the transfer since the list was captured.
	s.mu.Lock()
	fresh, err := s.loadRetained(snapshot.Record.JobTarget)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if !terminalTransfer(fresh) || !legacyJobWake(fresh.Delivery) {
		return nil
	}
	current, prior := fresh.Delivery, snapshot.Delivery
	if current.ResultID != prior.ResultID || current.Publication.ReceiptID != prior.Publication.ReceiptID ||
		current.Publication.Wake.WorkOriginID != prior.Publication.Wake.WorkOriginID {
		return errStaleOutboxRow
	}
	if err := validateLegacyJobWake(fresh); err != nil {
		return err
	}
	return restore(ctx, *current)
}

// LegacyJobResults returns pre-queue publications for the offline inbox
// upgrade. Use the prepared set in both homes, including archived wakes too
// deep in the transcript for online conversion.
func (s *Store) LegacyJobResults() ([]seam.JobResultOutboxRecord, error) {
	all, err := s.resultRecoveryIDs()
	if err != nil {
		return nil, err
	}
	var rows []seam.JobResultOutboxRecord
	for _, id := range all {
		b, err := s.readRecoveryResult(id)
		if err != nil {
			return nil, err
		}
		if terminalTransfer(b) && legacyJobWake(b.Delivery) {
			if err := validateLegacyJobWake(b); err != nil {
				return nil, err
			}
			rows = append(rows, *b.Delivery)
		}
	}
	return rows, nil
}

func legacyJobWake(d *seam.JobResultOutboxRecord) bool {
	return d != nil && d.State == seam.JobResultEnrolled && d.InboxItemID == "" && d.Publication != nil && d.Publication.Wake.WorkOriginID != ""
}

// Never hand a different command's saved wake to the inbox owner.
func validateLegacyJobWake(b body) error {
	d := b.Delivery
	if d.Result.Source != b.Record.JobTarget || d.Result.SourceReceiptID != b.Record.ReceiptID || d.Result.WaiterID != b.Waiter.WaiterID ||
		d.ResultID == "" || d.Publication.ResultID != d.ResultID || d.Publication.Wake.CommandID != d.ResultID {
		return fmt.Errorf("legacy wake does not match command job %s and its transferred result", b.Record.JobID)
	}
	return nil
}
