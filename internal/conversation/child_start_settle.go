package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// childRestartSettlement is how the first start after a child's process ended
// settled it. That process's work of the child is over: nothing of it is
// resumed, replayed or delivered to its parent, and no later start examines it
// again. Available names the results captured before the stop whose delivery
// was not recorded as done; they stay on the child's record. The person or an
// agent starts the work again by the normal means (retry, resume, a new task).
type childRestartSettlement struct {
	SettledAt time.Time       `json:"settled_at"`
	Cause     string          `json:"cause"`
	JobState  string          `json:"job_state"`
	Available []seam.OpaqueID `json:"available,omitempty"`
}

// StartChildSettlement counts one start's settlement of the children the
// previous process left.
type StartChildSettlement struct {
	Examined       int
	SettledNow     map[string]int // by cause (RestartLeft*)
	AlreadySettled map[string]int // by the record that settles it (RestartSettled*)
	ResultsFound   int            // results left available on the children settled now
	Interrupted    int            // interrupted outcomes recorded on the children settled now
	Unsaved        int            // settled in this process, but the write failed: the next start settles them
	Skipped        int            // left the active jobs (archived) or became unreadable after the load
}

// SettleChildrenAtStart settles, once, every child assignment loaded at start
// that its own records do not already settle. It reads only the children's job
// files (no transcript, parent or retained history) and delivers nothing: no
// parent inbox item, no wake, no agent turn. Nothing is held, retried or left
// for review. One INFO receipt reports the pass; each child settled now logs
// one line, which no later start repeats.
func (s *Store) SettleChildrenAtStart(ctx context.Context) (StartChildSettlement, error) {
	start := time.Now()
	out := StartChildSettlement{SettledNow: map[string]int{}, AlreadySettled: map[string]int{}}
	st, err := s.children()
	if err != nil {
		return out, err
	}
	st.mu.Lock()
	boot := make([]seam.OpaqueID, 0, len(st.bootOrigins))
	for origin := range st.bootOrigins {
		if _, loaded := st.origins[origin]; loaded {
			boot = append(boot, origin)
		}
	}
	st.mu.Unlock()
	sort.Slice(boot, func(i, j int) bool { return boot[i] < boot[j] })
	for _, origin := range boot {
		if ctx.Err() != nil {
			break
		}
		out.Examined++
		s.settleChildAtStart(ctx, st, origin, &out)
	}
	childLog(s).Info("conversation.child.start_settlement", "module", "conversation", "receipt", true,
		"children", len(boot), "examined", out.Examined, "finished", ctx.Err() == nil,
		"settled_now", countTotal(out.SettledNow), "settled_now_by", countText(out.SettledNow),
		"already_settled", countTotal(out.AlreadySettled), "already_by", countText(out.AlreadySettled),
		"results_found", out.ResultsFound, "interrupted_recorded", out.Interrupted, "unsaved", out.Unsaved, "skipped", out.Skipped,
		"elapsed", time.Since(start).Round(time.Millisecond),
		"effect", "nothing is delivered to a parent or retried; a settled child is not examined at a later start")
	return out, ctx.Err()
}

func (s *Store) settleChildAtStart(ctx context.Context, st *childState, origin seam.OpaqueID, out *StartChildSettlement) {
	log := childLog(s)
	job, archived, err := s.homes.Jobs.ReadRetained(string(origin))
	var rec childOriginRecord
	if err == nil && !archived {
		rec, err = decodeChildAssignment(job)
		rec.collapseResultRows()
	}
	if err != nil || archived {
		out.Skipped++
		if err != nil {
			log.Error("conversation.child.start_settlement_unreadable", "module", "conversation", "child_origin_id", origin, "cause", err.Error(), "effect", "recovery remains pending; no delivery or retry")
			return
		}
		log.Debug("conversation.child.start_settlement_skipped", "module", "conversation", "child_origin_id", origin, "archived", archived,
			"effect", "the child is not in the active jobs now; nothing of it runs or is delivered")
		return
	}
	evidence, cause := startSettledBy(job, rec)
	if evidence != "" {
		out.AlreadySettled[evidence]++
		return
	}
	mark := childRestartSettlement{SettledAt: time.Now().UTC(), Cause: cause, JobState: job.State}
	for _, obs := range rec.Results {
		if _, settled := resultSettledEvidence(rec, obs); !settled {
			mark.Available = append(mark.Available, obs.ResultID)
		}
	}
	out.SettledNow[cause]++
	out.ResultsFound += len(mark.Available)
	st.mu.Lock()
	if current, ok := st.origins[origin]; ok {
		if current.RestartSettled == nil {
			current.RestartSettled = &mark
		}
		st.origins[origin] = current
	}
	st.mu.Unlock()
	adm := rec.Admission
	fields := []any{"module", "conversation", "child_origin_id", origin, "child_conversation_id", adm.Child.ConversationID,
		"parent_conversation_id", adm.Source.ConversationID, "producer_kind", adm.Producer.Kind, "producer_resource_id", adm.Producer.ResourceID,
		"job_state", job.State, "cause", cause, "results_available", len(mark.Available)}
	state := job.State
	var writeErr error
	if rec.RestartSettled == nil {
		state, writeErr = s.writeStartSettlement(ctx, origin, mark)
	}
	if writeErr != nil {
		out.Unsaved++
		log.Error("conversation.child.start_settlement_unsaved", append(fields, "error", writeErr.Error(),
			"effect", "the child is over in this process and nothing is delivered; the next start settles it")...)
	}
	recorded := ""
	if startInterruptionOwed(state, rec) {
		id, captureErr := s.recordStartInterruption(ctx, adm)
		if captureErr != nil {
			if writeErr == nil {
				out.Unsaved++
			}
			log.Warn("conversation.child.start_interruption_unrecorded", append(fields, "error", captureErr.Error(),
				"effect", "the child shows its job state only; no interrupted result is on it")...)
		} else {
			out.Interrupted++
			recorded = string(id)
		}
	}
	log.Info("conversation.child.settled_at_start", append(fields, "job_state_now", state, "interrupted_result_id", recorded, "saved", writeErr == nil,
		"effect", "the child's run is over; its results stay on it and nothing is sent to its parent")...)
}

// startInterruptionOwed reports a child whose job is interrupted by the stop
// with no outcome on it saying so: no interrupted result was recorded yet.
func startInterruptionOwed(state string, rec childOriginRecord) bool {
	if state != jobfiles.StateInterrupted {
		return false
	}
	for _, refusal := range rec.CaptureRefusals {
		if refusal.ChildWorkOriginID == rec.Admission.WorkOriginID && refusal.Source == RestartSource(rec.Admission) {
			return false
		}
	}
	for _, obs := range rec.Results {
		if obs.Source.Kind == childSourceRestart {
			return false
		}
	}
	latest := latestStateResult(rec.Results)
	return latest == nil || latest.Outcome != seam.OutcomeInterrupted
}

// recordStartInterruption captures the child's interrupted outcome from its job
// file, under the child's own producer identity, so Board, Jobs and a Jobs run
// show the worker as interrupted and Retry starts it again. It is a record on
// the child only; it is not published to the parent.
func (s *Store) recordStartInterruption(ctx context.Context, adm seam.ChildAdmission) (seam.OpaqueID, error) {
	producer, err := s.NewWorkProducer(ctx, adm.Producer, func(_ context.Context, identity seam.WorkProducerIdentity, revision int64) error {
		if identity != adm.Producer || revision != adm.ProducerRevision {
			return producerUnavailable("start_settlement_producer")
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	obs, err := s.CaptureChildResult(ctx, producer, seam.ChildResultCaptureCommand{CommandID: seam.NewOpaqueID(), ProducerRevision: adm.ProducerRevision,
		ChildWorkOriginID: adm.WorkOriginID, Source: RestartSource(adm)})
	if err != nil {
		return "", err
	}
	return obs.ResultID, nil
}

// writeStartSettlement saves the settlement on the child's job. A job still
// marked running or held (the boot pass that marks them interrupted did not
// run) is marked interrupted with the cause stated. It returns the job state.
func (s *Store) writeStartSettlement(ctx context.Context, origin seam.OpaqueID, mark childRestartSettlement) (string, error) {
	ctx, flush := stateNotificationScope(ctx)
	defer flush()
	childJobMu.Lock()
	defer childJobMu.Unlock()
	job, archived, err := s.homes.Jobs.ReadRetained(string(origin))
	if err != nil {
		return mark.JobState, err
	}
	if archived {
		return job.State, fmt.Errorf("the child assignment was archived")
	}
	rec, err := decodeChildAssignment(job)
	if err != nil {
		return job.State, err
	}
	rec.collapseResultRows()
	rec.RestartSettled = &mark
	next := job
	if next.Body, err = json.Marshal(rec); err != nil {
		return job.State, err
	}
	if next.State == jobfiles.StateRunning || next.State == jobfiles.StateHeld {
		next.Cause = strings.TrimSpace("Gormlin stopped while this job was " + next.State + ". " + next.Cause)
		next.State = jobfiles.StateInterrupted
	}
	next.RecoveryPending = childRecoveryPending(next, rec)
	next = jobfiles.PrepareActiveReplacement(next)
	matched, _, notify, err := s.homes.Jobs.ReplaceActiveIfUnchangedDeferred(ctx, job, next)
	if notify != nil {
		finishAfterStateNotifications(ctx, notify)
	}
	if err != nil {
		return job.State, err
	}
	if !matched {
		return job.State, fmt.Errorf("the child assignment changed while it was being settled")
	}
	return next.State, nil
}

// countTotal adds up a breakdown of counts.
func countTotal(counts map[string]int) int {
	total := 0
	for _, n := range counts {
		total += n
	}
	return total
}

// countText writes a breakdown as name=count pairs in name order, so the same
// counts always read the same in the log.
func countText(counts map[string]int) string {
	names := make([]string, 0, len(counts))
	for name, n := range counts {
		if n > 0 {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = fmt.Sprintf("%s=%d", name, counts[name])
	}
	return strings.Join(parts, ",")
}
