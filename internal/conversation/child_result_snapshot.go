package conversation

import (
	"encoding/json"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// A result captured by an earlier process used to be projected at load with
// its whole run (hundreds of KB) held in memory for the life of this process,
// a second copy of what the child's job file already keeps. Such a result is
// now held as a childResultSnapshot: the small observation this process uses
// for identity and delivery, plus the retained immutable job snapshot that
// still holds the run. The run is reconstructed from that snapshot only when a
// reader asks for the uncut result, and never under st.mu.
//
// A result captured by THIS process is held whole in st.results, as before, and
// has no backing snapshot: the earlier store is for earlier process rows only.
// Nothing here reads files: the backing is a snapshot the loader already read.

// childResultSnapshot is one in-process result observation with, for a row an
// earlier process captured, the retained job snapshot its run can be read from.
type childResultSnapshot struct {
	obs     seam.ChildResultObservation
	backing *jobfiles.JobSnapshot
}

// snapshotLocked captures obs and its backing snapshot under st.mu. The caller
// holds st.mu. It copies nothing: the observation is a value, and the backing
// is an immutable snapshot.
func (st *childState) snapshotLocked(obs seam.ChildResultObservation) childResultSnapshot {
	return childResultSnapshot{obs: obs, backing: st.runs[obs.ResultID]}
}

// full returns the result as a reader uses it. A result that was never cut
// comes back as it is. An earlier process row comes back with its whole run in
// Response, read from its retained snapshot: the snapshot's job is decoded into
// a child record, collapsed, and the SAME row is located by its identity
// fields. Only Response is taken from the row; the observation's own closeout
// marker (which a later write may have stamped) is kept.
//
// It takes no lock and does no I/O. A row that no longer matches the captured
// identity, lost its run, or no longer decodes is an explicit error pointing at
// the cause: the reader is never handed a projected nil in place of an uncut
// run.
func (v childResultSnapshot) full() (seam.ChildResultObservation, error) {
	if v.backing == nil {
		return v.obs, nil
	}
	job := v.backing.Job()
	var rec childOriginRecord
	if err := json.Unmarshal(job.Body, &rec); err != nil {
		return seam.ChildResultObservation{}, fmt.Errorf(
			"conversation: decoding the earlier child result %s of job %s: %w", v.obs.ResultID, v.obs.ChildWorkOriginID, err)
	}
	rec.collapseResultRows()
	for _, row := range rec.Results {
		if !sameChildResultIdentity(row, v.obs) {
			continue
		}
		if row.Response == nil || row.ResponseKept != nil {
			return seam.ChildResultObservation{}, admissionProtocol("child_result_earlier_run_gone",
				"The earlier process's copy of this result no longer holds its run; it was not substituted.")
		}
		out := v.obs
		out.Response = row.Response
		return out, nil
	}
	return seam.ChildResultObservation{}, admissionProtocol("child_result_earlier_missing",
		"The earlier process's copy of this result is no longer in its job; it was not substituted.")
}

// setResultLocked makes obs the in-process result and drops any earlier
// snapshot backing it, which no longer describes the result now held. The
// caller holds st.mu. st.earlier is not touched: a result of an earlier process
// stays one.
func (st *childState) setResultLocked(obs seam.ChildResultObservation) {
	delete(st.runs, obs.ResultID)
	st.results[obs.ResultID] = obs
}

// sameChildResultIdentity reports whether two observations are the same
// captured result of the same child: the identity a durable write or a replay
// must match before it replaces anything.
func sameChildResultIdentity(a, b seam.ChildResultObservation) bool {
	return a.ResultID == b.ResultID &&
		a.ReceiptID == b.ReceiptID &&
		a.ChildWorkOriginID == b.ChildWorkOriginID &&
		a.ResultSequence == b.ResultSequence &&
		a.Child == b.Child &&
		a.Source == b.Source &&
		a.Producer == b.Producer
}

// sameRun reports whether two observations describe the same run of the same
// child, which is what a slimming decision is made about. It compares the
// captured identity including Child and the source operation, kind and
// receipt, plus the final assistant report by value (its fields are not
// comparable as a struct).
func sameRun(a, b seam.ChildResultObservation) bool {
	return sameChildResultIdentity(a, b) && sameAssistantReport(a.FinalAssistantReport, b.FinalAssistantReport)
}

// sameAssistantReport compares two assistant report references by value.
func sameAssistantReport(a, b *seam.AssistantReportReference) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if a.Kind != b.Kind || (a.WorkingTurnSequence == nil) != (b.WorkingTurnSequence == nil) {
		return false
	}
	if a.WorkingTurnSequence != nil && *a.WorkingTurnSequence != *b.WorkingTurnSequence {
		return false
	}
	if len(a.ProviderItemIDs) != len(b.ProviderItemIDs) {
		return false
	}
	for i, id := range a.ProviderItemIDs {
		if b.ProviderItemIDs[i] != id {
			return false
		}
	}
	return true
}
