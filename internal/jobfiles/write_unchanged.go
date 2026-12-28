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
//
// Only the index read holds the jobs-home mutex. The header comparison and
// sameJSON run off it, because comparing a packed child's body decodes it and
// no codec work belongs under the root lock. A published snapshot is never
// mutated and a replaced one stays valid through this pointer, so the
// comparison needs no second lock; the caller's later identity check is what
// notices a replacement. The caller must not hold s.mu.
func (s *Store) matchingSnapshot(job Job) *JobSnapshot {
	unlock := s.lockFor("envelope write match " + job.Kind)
	snap, ok := s.active[job.ID]
	unlock()
	if !ok || snap == nil {
		return nil
	}
	have := snap.job
	if have.Kind != job.Kind || have.Title != job.Title || have.State != job.State ||
		have.Cause != job.Cause || have.Owner != job.Owner || !have.CreatedAt.Equal(job.CreatedAt) {
		return nil
	}
	if snap.packed != nil {
		// A packed snapshot keeps no raw body; decode it into bytes this
		// comparison owns. The snapshot itself is never edited.
		have = snap.Job()
	}
	if !sameJSON(have.Body, job.Body) {
		return nil
	}
	return snap
}

// sameJSON compares two bodies by content: an index built from disk holds the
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
