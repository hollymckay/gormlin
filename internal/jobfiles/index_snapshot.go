package jobfiles

import (
	"fmt"
	"sort"

	"github.com/klauspost/compress/s2"
)

// snapshotPackFloor is the smallest body a frozen child snapshot compresses
// at the initial index build. Below it the S2 frame overhead is not worth the
// decode on every listing.
const snapshotPackFloor = 16 << 10

// JobSnapshot is one index entry: an immutable job plus, for a tracked child's
// large body, that body held S2-compressed until someone asks for it. A
// snapshot is never mutated after it is published to the index, is not
// persisted anywhere (the file on disk stays uncompressed), and is always
// handled as a *JobSnapshot so its pointer identity can be compared with the
// map entry that holds it. The zero value is not usable.
type JobSnapshot struct {
	job    Job    // envelope fields, always set; Body is nil when packed is set
	packed []byte // S2-compressed Body, nil when the job keeps its raw body
}

// freezeJob takes over job, body bytes included, and returns the immutable
// snapshot the index should publish. It is called off the store lock on the
// bytes readEnvelopeFile has just returned, so a job is frozen exactly once
// and no other holder of that byte slice survives. Only a tracked child body
// of snapshotPackFloor bytes or more is compressed, and only when the packed
// form is actually smaller; every other job keeps its raw body and costs no
// codec work. job.Body is dropped only when the packed copy replaces it.
func freezeJob(job Job) *JobSnapshot {
	snap := &JobSnapshot{job: job}
	if job.Kind != TrackedChildKind || len(job.Body) < snapshotPackFloor {
		return snap
	}
	encoded := s2.Encode(nil, job.Body)
	if len(encoded) >= len(job.Body) {
		return snap
	}
	// Clone to the exact length: the encoder's buffer usually has spare
	// capacity, and a retained snapshot must not pin it.
	packed := make([]byte, len(encoded))
	copy(packed, encoded)
	job.Body = nil
	snap.job = job
	snap.packed = packed
	return snap
}

// Job returns the snapshot's job with a Body the caller owns: a raw body is
// copied, and a packed one is decoded into fresh bytes. Callers must not edit
// the result's Body in the belief that it reaches the index.
func (j *JobSnapshot) Job() Job {
	job := j.job
	if j.packed == nil {
		return cloneJob(job)
	}
	body, err := s2.Decode(nil, j.packed)
	if err != nil {
		// Nothing outside this package can supply a packed body, so a decode
		// failure is a broken invariant, not a data error to report.
		panic(fmt.Sprintf("jobfiles: snapshot of job %s does not decode: %v", job.ID, err))
	}
	job.Body = body
	return job
}

// sortSnapshots orders snapshots oldest first, exactly as sortJobs orders
// jobs, so a listing of snapshots keeps the order the index always had.
func sortSnapshots(jobs []*JobSnapshot) {
	sort.Slice(jobs, func(a, b int) bool {
		return jobBefore(jobs[a].job, jobs[b].job)
	})
}
