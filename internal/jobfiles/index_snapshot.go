package jobfiles

import "sort"

// JobSnapshot contains only the envelope and the kind owner's list fields.
// No bytes of the file, compressed or otherwise, live in the index.
type JobSnapshot struct {
	job Job
	row any
}

var projectors = map[string]func(Job) any{}

// DeclareIndex is called at package initialization by the owner of a kind.
// The owner supplies a pure projection, used both on a cold read and when a
// replacement is published, and gets the typed accessor for its listings.
// Projections are immutable and must not retain the body or call the store.
func DeclareIndex[T any](kind string, project func(Job) T) func(*JobSnapshot) T {
	projectors[kind] = func(job Job) any { return project(job) }
	return func(snap *JobSnapshot) T { return snap.row.(T) }
}

func freezeJob(job Job) *JobSnapshot {
	var row any
	if project := projectors[job.Kind]; project != nil {
		row = project(job)
	}
	job.Body = nil
	return &JobSnapshot{job: job, row: row}
}

func (j *JobSnapshot) Envelope() Job { return j.job }

func sortSnapshots(jobs []*JobSnapshot) {
	sort.Slice(jobs, func(a, b int) bool { return jobBefore(jobs[a].job, jobs[b].job) })
}
