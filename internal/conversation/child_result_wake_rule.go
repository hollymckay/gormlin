package conversation

import (
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// The project lead's fan-in ruling (2026-11-05): a child agent that ends a turn with no
// text while its own work is still running is recorded, not woken for. Its
// parent wakes for final text, for a failure or cancel, and once when the child
// goes idle with all of its work done, even when that last turn had no text.
const (
	wakeReasonFinalText = "final_text"
	wakeReasonOutcome   = "outcome_not_completed"
	wakeReasonIdle      = "idle_children_done"
	wakeReasonProducer  = "producer_outside_rule"
	wakeReasonUncounted = "outstanding_unreadable"
	quietReasonBusy     = "children_outstanding"
	quietReasonTaskOpen = "task_open"
	quietReasonSteered  = "cut_by_steer"
)

const childIdleNoTextNote = "The child went idle with all of its subagents and jobs finished, and its last turn had no final text. This is not a successful answer; open the child conversation for its work."

// childOutstanding counts, from the host's own records, the work that will
// wake a child's conversation again: its running subagents and command jobs,
// its subagents whose newest turn was itself recorded quietly, inbox items
// queued for it, and turns it accepted after the turn being decided. A DAG run
// is counted through its workers, which are the child's subagents.
type childOutstanding struct {
	Children      int `json:"children"`
	QuietChildren int `json:"quiet_children"`
	Jobs          int `json:"jobs"`
	QueuedInbox   int `json:"queued_inbox"`
	LaterTurns    int `json:"later_turns"`
}

func (o childOutstanding) total() int {
	return o.Children + o.QuietChildren + o.Jobs + o.QueuedInbox + o.LaterTurns
}

type childWakeDecision struct {
	Wake        bool
	Reason      string
	Outstanding childOutstanding
}

// decideChildWake is the rule at the one point a captured child result queues
// its parent's wake. It reads host facts only: the final-text presence that
// shapeChildDelivery computed, the outcome, and the outstanding counts, never
// the text itself. The result that ends a Jobs attempt, or any result of a
// producer other than an agent turn, wakes its parent; a turn that left its
// Jobs task open, or that handed it to a new context, wakes no one.
func (s *Store) decideChildWake(obs seam.ChildResultObservation, sum seam.ChildTranscriptSummary) childWakeDecision {
	switch {
	case openTurnRow(&obs), obs.Producer.Kind == seam.DAGRunWorkProducerKind && obs.CloseoutRolloverCommandID != "":
		// The Jobs task goes on in another turn, so the attempt's one result is
		// still to come and its goal keeps the child outstanding.
		return childWakeDecision{Reason: quietReasonTaskOpen, Outstanding: childOutstanding{LaterTurns: 1}}
	case obs.Producer.Kind != MessageWorkProducerKind:
		return childWakeDecision{Wake: true, Reason: wakeReasonProducer}
	case seam.CutBySteer(obs.Outcome, obs.Error):
		// The steer that cut this turn opens the child's next one, and that one's
		// result is the answer.
		return childWakeDecision{Reason: quietReasonSteered, Outstanding: childOutstanding{LaterTurns: 1}}
	case obs.Outcome != seam.OutcomeCompleted:
		return childWakeDecision{Wake: true, Reason: wakeReasonOutcome}
	case sum.FinalText != "absent":
		// The parent wakes for the text, but a goal still needs the child's own
		// outstanding work, so the counts ride along for it.
		out, err := s.childOutstanding(obs)
		if err != nil {
			s.log.Warn("conversation.child.outstanding_unreadable", "module", "conversation", "result_id", obs.ResultID, "child_origin_id", obs.ChildWorkOriginID,
				"cause", err.Error(), "effect", "the parent wakes for the text; a goal cannot tell whether this child still has work outstanding")
		}
		return childWakeDecision{Wake: true, Reason: wakeReasonFinalText, Outstanding: out}
	}
	out, err := s.childOutstanding(obs)
	if err != nil {
		s.log.Error("conversation.child.outstanding_unreadable", "module", "conversation", "result_id", obs.ResultID,
			"child_origin_id", obs.ChildWorkOriginID, "child_conversation_id", obs.Child.ConversationID, "cause", err.Error(),
			"effect", "the parent is woken for this no-text result because the child's outstanding work could not be counted")
		return childWakeDecision{Wake: true, Reason: wakeReasonUncounted}
	}
	if out.total() > 0 {
		return childWakeDecision{Reason: quietReasonBusy, Outstanding: out}
	}
	return childWakeDecision{Wake: true, Reason: wakeReasonIdle, Outstanding: out}
}

// childOutstanding reads the jobs home (subagent and command jobs owned by the
// child's conversation), the child results, the inbox and the journal.
func (s *Store) childOutstanding(obs seam.ChildResultObservation) (childOutstanding, error) {
	var out childOutstanding
	conversations := map[seam.OpaqueID]bool{obs.Child.ConversationID: true}
	if frame, ok := operationFrame(obs.Source.OperationID, "accepted"); ok {
		conversations[frame.ConversationID] = true
	}
	jobs, err := s.homes.Jobs.ListActiveEnvelopes("")
	if err != nil {
		return out, err
	}
	quiet, err := s.newestQuietOrigins()
	if err != nil {
		return out, err
	}
	for _, job := range jobs {
		if job.Kind == childJobKind && job.State == jobfiles.StateRunning {
			delete(quiet, seam.OpaqueID(job.ID))
		}
		if !conversations[seam.OpaqueID(job.Owner.ConversationID)] {
			continue
		}
		switch {
		case job.Kind == childJobKind && job.State == jobfiles.StateRunning:
			out.Children++
		case job.Kind == "command" && job.State == jobfiles.StateRunning:
			out.Jobs++
		}
	}
	// Quiet children can already be terminal. Check only those still waiting
	// in this process, never the inventory of finished assignments.
	for origin := range quiet {
		job, err := s.homes.Jobs.Read(string(origin))
		if jobfiles.IsMissing(err) {
			continue
		}
		if err != nil {
			return out, err
		}
		if job.Kind == childJobKind && conversations[seam.OpaqueID(job.Owner.ConversationID)] {
			out.QuietChildren++
		}
	}
	for conversation := range conversations {
		out.QueuedInbox += s.queuedInboxFor(conversation, obs.Source.OperationID)
	}
	out.LaterTurns = len(laterAccepted(obs.Source.OperationID))
	return out, nil
}

// newestQuietOrigins names the child origins whose newest captured result was
// recorded without waking their parent: each is still waiting on its own work.
func (s *Store) newestQuietOrigins() (map[seam.OpaqueID]bool, error) {
	st, err := s.children()
	if err != nil {
		return nil, err
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	newest := map[seam.OpaqueID]seam.ChildResultObservation{}
	for _, r := range st.results {
		if cur, ok := newest[r.ChildWorkOriginID]; !ok || r.ResultSequence > cur.ResultSequence {
			newest[r.ChildWorkOriginID] = r
		}
	}
	out := map[seam.OpaqueID]bool{}
	for origin, r := range newest {
		if _, earlier := st.earlier[r.ResultID]; earlier {
			continue
		}
		if _, quiet := st.quiet[r.ResultID]; quiet {
			out[origin] = true
		}
	}
	return out, nil
}

// queuedInboxFor counts the inbox items that will start another turn of this
// conversation; an item claimed by the finished turn is not one of them.
func (s *Store) queuedInboxFor(conversation, finished seam.OpaqueID) int {
	f := s.flight()
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.inbox {
		if r.item.ConversationID == conversation && (r.item.State == "pending" || (r.item.State == "preparing" && r.item.OperationID != finished)) {
			n++
		}
	}
	return n
}
