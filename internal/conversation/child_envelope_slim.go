package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Children finished before results were stored small still carry their whole
// run, and the brief they were started with, in their job files (hundreds of
// MB on a long-used profile). slimChildEnvelope cuts one such file down, and
// only when the child's own transcript still holds exactly what is cut:
//
//   - each result's run is replaced by a reference to it (child_result_slim.go);
//   - the command's input is replaced by a stub with its size and digest
//     (child_command_match.go), once the child has run.
//
// It never touches a child that is not finished (done, failed or cancelled), an
// archived job, or a result whose delivery to its parent is still owed.

// Skip reasons, as counted in the pass's log line.
const (
	slimSkipArchived      = "archived"
	slimSkipNotFinished   = "not_finished"
	slimSkipNotDelivered  = "result_not_delivered_yet"
	slimSkipRunNotKept    = "transcript_does_not_hold_run"
	slimSkipBriefNotKept  = "transcript_does_not_hold_brief"
	slimSkipNothingToCut  = "nothing_to_cut"
	slimSkipFileChanged   = "job_changed_while_cutting"
	childInputSlimMinSize = 8 << 10
)

// childEnvelopeSlimmed is what one envelope's cut did.
type childEnvelopeSlimmed struct {
	Results, Briefs int
	BytesBefore     int
	BytesAfter      int
	Skip            string // why nothing was cut, when nothing was
}

func childResultSettledLocked(st *childState, obs seam.ChildResultObservation) bool {
	if obs.Source.Kind == childSourceNativeAbandon || obs.Source.Kind == childSourceOrdinaryAbandon || childPublicationSettled(st, obs.ResultID) {
		return true
	}
	quiet, ok := st.quiet[obs.ResultID]
	return ok && !quiet.HookPending
}

// slimChildEnvelope cuts one finished child's job file. view is a throwaway
// view of the transcripts folder (TranscriptFiles.detachedView).
func (s *Store) slimChildEnvelope(ctx context.Context, view *TranscriptFiles, st *childState, origin seam.OpaqueID) (childEnvelopeSlimmed, error) {
	var out childEnvelopeSlimmed
	job, archived, err := s.homes.Jobs.ReadRetained(string(origin))
	if err != nil {
		return out, fmt.Errorf("read child job %s: %w", origin, err)
	}
	switch {
	case archived:
		out.Skip = slimSkipArchived
		return out, nil
	case job.Kind != childJobKind || (job.State != jobfiles.StateDone && job.State != jobfiles.StateFailed && job.State != jobfiles.StateCancelled):
		out.Skip = slimSkipNotFinished
		return out, nil
	}
	var rec childOriginRecord
	if err = json.Unmarshal(job.Body, &rec); err != nil {
		return out, fmt.Errorf("decode child job %s: %w", origin, err)
	}
	out.BytesBefore = len(job.Body)
	slim, verified := map[seam.OpaqueID]seam.ChildResultObservation{}, map[seam.OpaqueID]string{}
	notDelivered, notKept := false, false
	// The brief is the input of the child's first executed operation: the provider
	// result with the lowest sequence names it.
	var firstRun *seam.ChildResultObservation
	for i, r := range rec.Results {
		if r.Source.Kind == childSourceProvider && (firstRun == nil || r.ResultSequence < firstRun.ResultSequence) {
			firstRun = &rec.Results[i]
		}
		if !childRunSlimmable(r) {
			continue
		}
		st.mu.Lock()
		settled := childResultSettledLocked(st, r)
		st.mu.Unlock()
		if !settled {
			notDelivered = true
			continue
		}
		cut, verr := s.verifiedSlimResult(ctx, view, r)
		if verr != nil {
			notKept = true
			s.log.Debug("conversation.child.slim_run_not_held", "module", "conversation", "child_origin_id", safeLogID(origin),
				"result_id", safeLogID(r.ResultID), "cause", verr.Error())
			continue
		}
		slim[r.ResultID], verified[r.ResultID] = cut, responseJSON(r)
	}
	var kept *childInputKept
	if digest, size := childInputDigest(rec.Command.Input); rec.InputKept == nil && firstRun != nil && size >= childInputSlimMinSize {
		user, _, ierr := childOperationMessages(ctx, view, rec.Admission.Child.ConversationID, firstRun.Source.OperationID)
		if ierr == nil && user.MessageID != "" && messageHoldsContent(user, &rec.Command.Input) {
			kept = &childInputKept{ConversationID: rec.Admission.Child.ConversationID, OperationID: firstRun.Source.OperationID, Bytes: size, SHA256: digest}
		} else {
			notKept = true
		}
	}
	if len(slim) == 0 && kept == nil {
		switch {
		case notDelivered:
			out.Skip = slimSkipNotDelivered
		case notKept:
			out.Skip = slimSkipRunNotKept
		default:
			out.Skip = slimSkipNothingToCut
		}
		return out, nil
	}
	applied := childEnvelopeSlimmed{BytesBefore: out.BytesBefore}
	// A retry re-reads the file and adopts only what THAT attempt landed.
	landed := map[seam.OpaqueID]seam.ChildResultObservation{}
	landedBrief := false
	err = s.updateChildJobBodyChecked(origin, func(cur *childOriginRecord) error {
		applied.Results, applied.Briefs = 0, 0
		landed, landedBrief = map[seam.OpaqueID]seam.ChildResultObservation{}, false
		for i := range cur.Results {
			curRow := &cur.Results[i]
			cut, ok := slim[curRow.ResultID]
			if !ok || curRow.ResponseKept != nil || !sameRun(*curRow, cut) || responseJSON(*curRow) != verified[curRow.ResultID] {
				continue
			}
			// Only the cut fields: a closeout marker stamped since the read stays.
			curRow.Response, curRow.ResponseKept = cut.Response, cut.ResponseKept
			landed[curRow.ResultID] = cut
			applied.Results++
		}
		if kept != nil && cur.InputKept == nil {
			if d, _ := childInputDigest(cur.Command.Input); d == kept.SHA256 {
				cur.Command.Input, cur.InputKept = childInputStub(*kept), kept
				landedBrief = true
				applied.Briefs++
			}
		}
		if applied.Results == 0 && applied.Briefs == 0 {
			return errChildJobUnchangedBySlim
		}
		return nil
	})
	if errors.Is(err, errChildJobUnchangedBySlim) {
		out.Skip = slimSkipFileChanged
		return out, nil
	}
	if err != nil {
		return out, fmt.Errorf("write slimmed child job %s: %w", origin, err)
	}
	if !landedBrief {
		kept = nil
	}
	if err = s.adoptSlimmed(st, origin, landed, verified, kept); err != nil {
		return applied, fmt.Errorf("child job %s is cut but its in-process result is not: %w", origin, err)
	}
	if written, _, rerr := s.homes.Jobs.ReadRetained(string(origin)); rerr == nil {
		applied.BytesAfter = len(written.Body)
	}
	return applied, nil
}

var errChildJobUnchangedBySlim = errors.New("the child job no longer holds what was verified")

// responseJSON is a result's run as the file encodes it: the test that the
// result in the file is the one that was verified against the transcript.
func responseJSON(obs seam.ChildResultObservation) string {
	raw, _ := json.Marshal(obs.Response)
	return string(raw)
}

// adoptSlimmed brings the in-process books to what the file now holds: only
// the cuts this attempt landed, and only a row still holding the verified run.
// A row whose backing no longer decodes or holds that run is an explicit
// error, never a silently stale row.
func (s *Store) adoptSlimmed(st *childState, origin seam.OpaqueID, landed map[seam.OpaqueID]seam.ChildResultObservation, verified map[seam.OpaqueID]string, kept *childInputKept) error {
	var errs []error
	for id, cut := range landed {
		if err := s.adoptCutResult(st, id, cut, verified[id]); err != nil {
			errs = append(errs, err)
		}
	}
	st.mu.Lock()
	if kept != nil {
		if rec, ok := st.origins[origin]; ok && rec.InputKept == nil {
			rec.Command.Input, rec.InputKept = childInputStub(*kept), kept
			st.origins[origin] = rec
		}
	}
	st.mu.Unlock()
	return errors.Join(errs...)
}

// adoptCutResult replaces one in-process result's run with the cut the file now
// holds. An earlier process's row is its observation plus a job snapshot, so
// its run is read back outside st.mu and compared with the exact run that was
// verified. A newer replacement (another st.runs entry, another Response
// pointer) is left untouched, and only the two cut fields move: the row's own
// closeout marker stays.
func (s *Store) adoptCutResult(st *childState, id seam.OpaqueID, cut seam.ChildResultObservation, verified string) error {
	st.mu.Lock()
	cur, ok := st.results[id]
	v := st.snapshotLocked(cur)
	st.mu.Unlock()
	if !ok {
		return nil
	}
	full, err := v.full()
	if err != nil {
		return fmt.Errorf("result %s: %w", id, err)
	}
	if responseJSON(full) != verified {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if cur, ok := st.results[id]; ok && cur.ResponseKept == nil && sameRun(cur, v.obs) &&
		st.runs[id] == v.backing && cur.Response == v.obs.Response {
		next := cur
		next.Response, next.ResponseKept = cut.Response, cut.ResponseKept
		st.setResultLocked(next)
	}
	return nil
}

// childSlimPass is the one-line account of a pass over the finished children.
type childSlimPass struct {
	Candidates              int // finished children whose books held a run or brief big enough to cut
	Jobs, Results, Briefs   int
	BytesBefore, BytesAfter int64
	Skipped                 map[string]int
	Failed                  int
}

// SlimChildEnvelopes makes one pass over the finished children known to this
// process, cutting each file that holds a run or a brief its transcript also
// holds. It runs off every request path, one job at a time, and logs one INFO
// receipt every pass, including one that found nothing to cut (candidates=0), so a
// quiet log means the pass did not run. A job that fails is a WARN with its cause
// and is tried again next pass.
func (s *Store) SlimChildEnvelopes(ctx context.Context) (childSlimPass, error) {
	pass := childSlimPass{Skipped: map[string]int{}}
	if s == nil || s.homes == nil || s.homes.Jobs == nil || s.transcriptFiles == nil {
		return pass, nil
	}
	st, err := s.children()
	if err != nil {
		return pass, err
	}
	started := time.Now()
	candidates := s.slimCandidates(st)
	pass.Candidates = len(candidates)
	for _, origin := range candidates {
		if err = ctx.Err(); err != nil {
			break
		}
		cut, cerr := s.slimChildEnvelope(ctx, s.transcriptFiles.detachedView(), st, origin)
		switch {
		case cerr != nil:
			pass.Failed++
			s.log.Warn("conversation.child.slim_failed", "module", "conversation", "child_origin_id", safeLogID(origin), "cause", cerr.Error(),
				"effect", "the job file is unchanged; the next pass tries again")
		case cut.Skip != "":
			pass.Skipped[cut.Skip]++
			if cut.Skip == slimSkipRunNotKept {
				// The transcript will not start holding it later; this process asks once.
				slimGaveUp.Store(origin, cut.Skip)
			}
		default:
			pass.Jobs++
			pass.Results += cut.Results
			pass.Briefs += cut.Briefs
			pass.BytesBefore += int64(cut.BytesBefore)
			pass.BytesAfter += int64(cut.BytesAfter)
		}
		time.Sleep(25 * time.Millisecond)
	}
	s.log.Info("child results slimmed", "module", "conversation", "receipt", true, "candidates", pass.Candidates, "changed", pass.Jobs > 0, "jobs", pass.Jobs, "results", pass.Results, "briefs", pass.Briefs,
		"bytes_before", pass.BytesBefore, "bytes_after", pass.BytesAfter, "skipped_by_reason", pass.Skipped, "failed", pass.Failed,
		"elapsed_ms", time.Since(started).Milliseconds())
	return pass, err
}

// slimGaveUp holds the children whose transcript does not hold their run or
// brief, so each later pass of this process does not read them again.
var slimGaveUp sync.Map

// slimCandidates lists the children whose books hold a big run or a big brief,
// from memory: a child already cut costs nothing to pass over, but an earlier
// process's row is listed while its job snapshot still backs an uncut file run.
func (s *Store) slimCandidates(st *childState) []seam.OpaqueID {
	st.mu.Lock()
	defer st.mu.Unlock()
	seen := map[seam.OpaqueID]bool{}
	var out []seam.OpaqueID
	for _, r := range st.results {
		if _, gaveUp := slimGaveUp.Load(r.ChildWorkOriginID); gaveUp {
			continue
		}
		if _, archived := st.recoveredOrigins[r.ChildWorkOriginID]; !archived && !seen[r.ChildWorkOriginID] && (st.runs[r.ResultID] != nil || childRunSlimmable(r)) {
			seen[r.ChildWorkOriginID] = true
			out = append(out, r.ChildWorkOriginID)
		}
	}
	for id, rec := range st.origins {
		if _, gaveUp := slimGaveUp.Load(id); !gaveUp && !seen[id] && rec.InputKept == nil {
			if _, size := childInputDigest(rec.Command.Input); size >= childInputSlimMinSize {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	return out
}
