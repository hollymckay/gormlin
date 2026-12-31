package conversation

import (
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// The record that already settles a child assignment loaded at start, read
// from the assignment's own job file. Such a child is not written at start.
const (
	RestartSettledAtStart     = "settled_at_start"     // an earlier start settled it (childRestartSettlement)
	RestartSettledPublication = "publication_settled"  // each result's publication is recorded
	RestartSettledAbandon     = "local_abandon"        // a result was a local abandon, which never reaches a parent
	RestartSettledQuiet       = "recorded_quiet"       // a result was recorded without a wake by the fan-in rule
	RestartSettledReview      = "left_for_review"      // a result's publication was closed by an earlier version
	RestartSettledAfterStop   = "stopped_after_result" // results settled, then a later Stop rewrote the job state
	RestartTaskOpen           = "task_open"            // stopped between two turns of a Jobs task, which goes on (ResumeOpenTask)
)

// Why a child loaded at start is settled now: the cause its settlement records.
const (
	RestartLeftUnfinished   = "unfinished"    // the job was running or held when Gormlin stopped
	RestartLeftNoResult     = "no_result"     // the job ended without a captured result
	RestartLeftDeliveryOwed = "delivery_owed" // a captured result's publication or accounting was not recorded as done
)

// startSettledBy names the record that already settles a child loaded at
// start, or why it is settled now. A child is already settled when an earlier
// start settled it, or when its job ended with a captured result and every
// captured result's disposition is recorded: nothing of it is owed.
func startSettledBy(job jobfiles.Job, rec childOriginRecord) (evidence, cause string) {
	if rec.RestartSettled != nil {
		if startInterruptionOwed(job.State, rec) {
			return "", RestartLeftUnfinished
		}
		return RestartSettledAtStart, ""
	}
	if !childJobStateFinished(job.State) {
		return "", RestartLeftUnfinished
	}
	latest := latestStateResult(rec.Results)
	if latest == nil {
		return "", RestartLeftNoResult
	}
	if openTurnRow(latest) && job.State == jobStateForOutcome(latest.Outcome) {
		return RestartTaskOpen, ""
	}
	evidence = RestartSettledPublication
	for _, obs := range rec.Results {
		found, ok := resultSettledEvidence(rec, obs)
		if !ok {
			return "", RestartLeftDeliveryOwed
		}
		if restartEvidenceRank[found] > restartEvidenceRank[evidence] {
			evidence = found
		}
	}
	if job.State != jobStateForOutcome(latest.Outcome) {
		evidence = RestartSettledAfterStop
	}
	return evidence, ""
}

// childStartEvidence is startSettledBy for the child as its job file has it now.
func (s *Store) childStartEvidence(origin seam.OpaqueID) (string, error) {
	job, archived, err := s.homes.Jobs.ReadRetained(string(origin))
	if err != nil || archived {
		return "", err
	}
	rec, err := decodeChildAssignment(job)
	if err != nil {
		return "", err
	}
	rec.collapseResultRows()
	evidence, _ := startSettledBy(job, rec)
	return evidence, nil
}

var restartEvidenceRank = map[string]int{RestartSettledPublication: 0, RestartSettledAbandon: 1, RestartSettledQuiet: 2, RestartSettledReview: 3}

// resultSettledEvidence reads one captured result's durable disposition as it
// is written. A publication receipt without progress, written by an earlier
// version, records the publication.
func resultSettledEvidence(rec childOriginRecord, obs seam.ChildResultObservation) (string, bool) {
	if obs.Source.Kind == childSourceNativeAbandon || obs.Source.Kind == childSourceOrdinaryAbandon {
		return RestartSettledAbandon, true
	}
	for _, p := range rec.PublicationProgress {
		if p.Publication.ResultID != obs.ResultID {
			continue
		}
		switch {
		case p.HookPending:
			return "", false
		case p.Phase == "settled":
			return RestartSettledPublication, true
		case p.Phase == "review":
			return RestartSettledReview, true
		}
		return "", false
	}
	for _, q := range rec.Quiet {
		if q.ResultID == obs.ResultID && !q.HookPending {
			return RestartSettledQuiet, true
		}
	}
	for _, pub := range rec.Publications {
		if pub.ResultID == obs.ResultID {
			return RestartSettledPublication, true
		}
	}
	return "", false
}

// latestStateResult is the newest captured result that sets the job's state.
// An admission decision describes an earlier dispatch and never sets it.
func latestStateResult(results []seam.ChildResultObservation) *seam.ChildResultObservation {
	var latest *seam.ChildResultObservation
	for i := range results {
		if results[i].Source.Kind == childSourceAdmission {
			continue
		}
		if latest == nil || results[i].ResultSequence > latest.ResultSequence {
			latest = &results[i]
		}
	}
	return latest
}

// childJobStateFinished reports a child job state that only a captured result
// or a Stop writes: the child's work has ended.
func childJobStateFinished(state string) bool {
	return state == jobfiles.StateDone || state == jobfiles.StateFailed || state == jobfiles.StateCancelled
}

// childLoadedAtStart reports whether a roster assignment predates this process
// (including cold records never put in the runtime books). Its assignment
// is its whole record unless ResumeOpenTask has enrolled it here.
func (s *Store) childLoadedAtStart(origin seam.OpaqueID) bool {
	st, err := s.children()
	if err != nil {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	_, boot := st.bootOrigins[origin]
	_, current := st.origins[origin]
	return boot || !current
}
