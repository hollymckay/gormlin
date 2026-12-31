package jobfiles

import (
	"bytes"
	"encoding/json"
)

// matchingSnapshot returns the index entry that is, apart from UpdatedAt, the
// envelope job describes, or nil when the index holds something else for that
// id (or nothing at all). It answers the write path's question "am I rewriting
// what is already on disk?", and its pointer doubles as the identity the write
// rechecks before it skips.
func (s *Store) matchingSnapshot(job Job) *JobSnapshot {
	unlock := s.lockFor("envelope write match " + job.Kind)
	snap, ok := s.active[job.ID]
	unlock()
	if !ok || snap == nil {
		return nil
	}
	have := snap.job
	if have.Kind != job.Kind || have.Title != job.Title || have.State != job.State ||
		have.RecoveryPending != job.RecoveryPending || have.Cause != job.Cause || have.Owner != job.Owner || !have.CreatedAt.Equal(job.CreatedAt) {
		return nil
	}
	// Compare the current file off the root lock. The writer rechecks the
	// snapshot pointer under the lock before skipping the write.
	disk, err := s.readActiveExactIn(KindFolder(job.Kind), job.ID)
	if err != nil || !sameJSON(disk.Body, job.Body) {
		return nil
	}
	return snap
}

// sameJSON compares two bodies by content: a file on disk can hold the
// file's indented form, a caller's body is compact.
func sameJSON(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}
	var ca, cb bytes.Buffer
	if json.Compact(&ca, a) != nil || json.Compact(&cb, b) != nil {
		return false
	}
	return bytes.Equal(ca.Bytes(), cb.Bytes())
}
