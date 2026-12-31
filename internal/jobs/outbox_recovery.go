package jobs

import (
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// LegacyRecoveryPending classifies one command during offline recovery-set
// preparation. Interrupted is terminal for commands: even retained process
// evidence is not a running operation. Only an owed result needs recovery.
func LegacyRecoveryPending(job jobfiles.Job) (bool, error) {
	b, err := decodeBody(job, seam.JobTarget{})
	if err != nil {
		return false, err
	}
	return resultRecoveryPending(b), nil
}

// LegacyArchivedHold selects only final parent checks. An archived job
// is never admitted for a fresh publication or a pre-queue import.
func LegacyArchivedHold(job jobfiles.Job) (bool, error) {
	b, err := decodeBody(job, seam.JobTarget{})
	if err != nil {
		return false, err
	}
	return finalResultHold(b.Delivery), nil
}

// resultRecoveryPending is written with the terminal record and recomputed on
// every subsequent write. Final holds owe a parent check, not a second wake.
// Pre-queue enrollments still owe an inbox import despite the saved publication.
func resultRecoveryPending(b body) bool {
	if b.Record.State != seam.JobTerminal {
		return false
	}
	w := b.Waiter
	return finalResultHold(b.Delivery) || (w != nil && w.State == seam.JobWaiterTerminal && w.TransferCommandID != "" &&
		(!deliverySettled(b.Delivery) || legacyJobWake(b.Delivery)))
}

func finalResultHold(d *seam.JobResultOutboxRecord) bool {
	return d != nil && d.State == seam.JobResultHeld && JobResultHoldIsFinal(d.ReasonCode)
}

// resultRecoveryIDs preserves the envelope order (oldest first). Only flagged
// terminal jobs have result work; running commands belong to process recovery.
func (s *Store) resultRecoveryIDs() ([]string, error) {
	envelopes, err := s.jobs.ListRecoveryEnvelopes(Kind)
	if err != nil {
		return nil, storeErr("list command recovery envelopes", err)
	}
	var ids []string
	for _, job := range envelopes {
		if job.RecoveryPending {
			ids = append(ids, job.ID)
		}
	}
	s.log.Debug("command job result recovery selected", "source", "recovery_envelopes", "envelopes", len(envelopes), "pending", len(ids))
	return ids, nil
}

// Read the current file, not a projection. A concurrent delete is not a read
// failure. A move to the archive still permits a final hold's parent check.
func (s *Store) readRecoveryResult(id string) (body, error) {
	job, archived, err := s.jobs.ReadRetained(id)
	if jobfiles.IsMissing(err) {
		return body{}, nil
	}
	if err != nil {
		return body{}, storeErr("read command result recovery candidate", err)
	}
	b, err := decodeBody(job, seam.JobTarget{})
	b.archivedHome = archived
	return b, err
}
