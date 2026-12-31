package dag

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) QueryDAG(ctx context.Context, q seam.DAGQuery) (seam.DAGSnapshot, error) {
	if q.SessionOnly {
		if q.IncludeSettledHolds || q.BeforeSequence != 0 {
			return seam.DAGSnapshot{}, invalid("query_bounds", "Session notifications cannot request run history or settled holds.")
		}
		return s.queryDAG(ctx, q, s.readSession)
	}
	return s.queryDAG(ctx, q, s.readHistory)
}

// QueryProgress is the scheduler's wedge probe, never a history request.
func (s *Store) QueryProgress(ctx context.Context, id seam.OpaqueID) (seam.DAGSnapshot, error) {
	return s.queryDAG(ctx, seam.DAGQuery{RunID: id, Limit: 1}, s.readAll)
}

func (s *Store) queryDAG(ctx context.Context, q seam.DAGQuery, readRows rowReader) (out seam.DAGSnapshot, err error) {
	if q.Limit < 0 || q.Limit > maxPage || q.BeforeSequence < 0 || q.HoldsAfterSequence < 0 || q.HoldLimit < 0 || q.HoldLimit > maxPage {
		return out, invalid("query_bounds", "DAG query bounds are invalid")
	}
	if q.Limit == 0 {
		q.Limit = 25
	}
	if q.HoldLimit == 0 {
		q.HoldLimit = 25
	}
	principal := string(q.Endpoint.PrincipalID)
	out.SchemaVersion = seam.DAGSnapshotSchema
	out.GeneratedAt = time.Now().UTC()
	out.Holds = []seam.DAGHoldSnapshot{}
	out.Revision = s.catalogRevision()
	err = readRows(func(all []*runRow) error {
		for i := len(all) - 1; i >= 0; i-- {
			r := all[i]
			if q.BeforeSequence > 0 && r.Sequence >= q.BeforeSequence {
				continue
			}
			if len(out.Runs) == q.Limit {
				out.HasMore = true
				break
			}
			out.Runs = append(out.Runs, r.summary())
		}
		if out.Runs == nil {
			out.Runs = []seam.DAGRunSummary{}
		}
		if out.HasMore {
			out.NextBeforeSequence = out.Runs[len(out.Runs)-1].Sequence
		}
		if q.RunID != "" {
			resolved, er := resolveRunPrefix(all, q.RunID)
			if er != nil {
				return er
			}
			q.RunID = resolved
			for _, r := range all {
				if r.RunID != q.RunID {
					continue
				}
				run, _, er := s.readIndexedRun(r.RunID, r)
				if er != nil {
					return er
				}
				snap, er := s.snapshotRun(ctx, run)
				if er != nil {
					return er
				}
				out.Run = &snap
			}
			if out.Run == nil {
				return invalid("run_missing", "The DAG run does not exist.")
			}
		}
		out.Holds, out.HoldsHasMore, out.NextHoldSequence, err = s.holdPage(all, principal, q.RunID, q.HoldsAfterSequence, q.HoldLimit, q.IncludeSettledHolds)
		return err
	})
	if err != nil {
		return seam.DAGSnapshot{}, err
	}
	if err = s.qualifyHoldSnapshots(out.Holds); err != nil {
		return seam.DAGSnapshot{}, err
	}
	if out.Run != nil {
		for i := range out.Run.Tasks {
			if out.Run.Tasks[i].EffectiveResultID, err = s.effectiveResultID(ctx, runProducer(out.Run, principal), out.Run.Tasks[i]); err != nil {
				return seam.DAGSnapshot{}, err
			}
		}
	}
	out.ConfigurationRevision = s.configuration.Current().Revision
	out.Agents, err = s.runAgents(ctx, out.Run, out.ConfigurationRevision)
	if err != nil {
		return seam.DAGSnapshot{}, err
	}
	if b, _ := json.Marshal(out); len(b) > 16<<20 {
		return seam.DAGSnapshot{}, invalid("snapshot_bound", "DAG snapshot exceeds its bound")
	}
	return out, nil
}

func summarize(r *runDoc) seam.DAGRunSummary {
	sum := seam.DAGRunSummary{RunID: r.RunID, Sequence: r.Sequence, Title: r.Title, State: seam.DAGTaskState(r.State), Revision: r.Revision,
		Parent: r.Parent, CreatedAt: parseTime(r.CreatedAt), StopRequested: r.StopRequested}
	counts := seam.DAGTaskCounts{}
	for _, t := range r.Tasks {
		counts.Total++
		state, _ := queuedRetryProjection(t)
		switch state {
		case "completed":
			counts.Completed++
		case "failed":
			counts.Failed++
		case "cancelled":
			counts.Cancelled++
		case "held":
			counts.Held++
		case "running":
			counts.Active++
		case "pending", "ready":
			if t.Current != "" {
				counts.Active++
			} else {
				counts.Pending++
			}
		case string(seam.OutcomeInterrupted):
			counts.Interrupted++
		}
	}
	sum.Progress = &counts
	if terminalGoalDAGRun(r.State) {
		var last time.Time
		for _, t := range r.Tasks {
			for _, a := range t.Attempts {
				for _, res := range a.Results {
					if at := parseTime(res.ObservedAt); at.After(last) {
						last = at
					}
				}
			}
		}
		if !last.IsZero() {
			sum.EndedAt = &last
		}
	}
	return sum
}

// snapshotRun projects one run Body onto the wire snapshot.
func (s *Store) snapshotRun(ctx context.Context, r *runDoc) (seam.DAGRunSnapshot, error) {
	latest, err := s.latestLogExport(r)
	out := seam.DAGRunSnapshot{DAGRunSummary: summarize(r), DefinitionDigest: r.DefinitionDigest, Workspace: cloneDAGWorkspace(r.Workspace),
		ParentBinding: r.ParentBinding.Binding, ParentRouteModel: cloneDAGRouteModel(r.ParentBinding.RouteModel), LogExport: latest}
	if err != nil {
		out.LogExport = nil
		out.LogExportIssue = "The latest transition-log export could not be read. Retry Export transition log to check recovery."
		s.log.Warn("DAG transition-log latest export unavailable", "module", "dag", "run_id", r.RunID, "cause", err.Error(), "effect", "latest export hidden; run remains usable")
	}
	out.Tasks = []seam.DAGTaskSnapshot{}
	gates := taskGates(r)
	for _, t := range r.Tasks {
		snap := seam.DAGTaskSnapshot{TaskID: t.ID, Spec: cloneDAGTaskSpec(t.Spec), CurrentAttemptID: t.Current, WorktreeHeld: heldForWorktree(t), Attempts: []seam.DAGAttemptSnapshot{}}
		state, reason := queuedRetryProjection(t)
		snap.State, snap.Reason = seam.DAGTaskState(state), reason
		snap.ReviewHold = s.reviewHold(ctx, r, t)
		if held := gates[t.ID]; held != "" {
			snap.GatedBy = held
			logTaskGate(ctx, s.log, r, t.ID, held)
		}
		if snap.Spec.Key == "" {
			snap.Spec.Key = t.Key
		}
		for _, a := range t.Attempts {
			as, err := attemptSnapshot(a)
			if err != nil {
				return out, err
			}
			as.MaxTurns = t.Spec.MaxTurns
			snap.Attempts = append(snap.Attempts, as)
		}
		out.Tasks = append(out.Tasks, snap)
	}
	out.Logs = []seam.DAGLogEntry{}
	for i := len(r.Logs) - 1; i >= 0 && len(out.Logs) < maxRecentLogs; i-- {
		l := r.Logs[i]
		out.Logs = append(out.Logs, seam.DAGLogEntry{CommandID: seam.OpaqueID(l.CommandID), ReceiptID: seam.OpaqueID(l.ReceiptID), Sequence: l.Sequence,
			TaskID: seam.OpaqueID(l.TaskID), AttemptID: seam.OpaqueID(l.AttemptID), Event: l.Event, Reason: l.Reason, Outcome: seam.Outcome(l.Outcome), CreatedAt: parseTime(l.CreatedAt)})
	}
	if len(r.Logs) > 0 && r.Logs[0].Sequence > 1 {
		out.LogsPrunedThrough = r.Logs[0].Sequence - 1
	}
	return out, nil
}

func attemptSnapshot(a *attemptDoc) (seam.DAGAttemptSnapshot, error) {
	if a.ConfigRevision == 0 {
		return seam.DAGAttemptSnapshot{}, invalid("attempt_config_revision", "DAG attempt configuration revision is invalid")
	}
	nativeRetry, err := cloneNativeRetryReceipt(a.NativeRetry)
	if err != nil {
		return seam.DAGAttemptSnapshot{}, err
	}
	var ordinaryRetry *seam.DAGOrdinaryOrphanRetryReceipt
	if a.OrdinaryRetry != nil {
		copy := *a.OrdinaryRetry
		ordinaryRetry = &copy
	}
	out := seam.DAGAttemptSnapshot{AttemptID: a.ID, Ordinal: a.Ordinal, State: seam.DAGTaskState(a.State), WorkOriginID: a.WorkOriginID, ChildReceiptID: a.ChildReceiptID,
		ConfigRevision: a.ConfigRevision, OperationID: seam.OpaqueID(a.OperationID), CancelRequested: a.CancelRequested, CancelResponse: a.CancelResponse,
		Reason: a.Reason, CreatedAt: parseTime(a.CreatedAt), Turn: a.turn(nil), Results: []seam.DAGResultRef{}, Dependencies: []seam.DAGDependencyRef{},
		NativeAbandonRetry: nativeRetry, OrdinaryOrphanRetry: ordinaryRetry}
	if a.Admission != nil {
		ad := a.Admission
		if ad.SchemaVersion != seam.ChildAdmissionSchema || ad.WorkOriginID != a.WorkOriginID ||
			ad.Child.ConversationID == "" || ad.Child.StandingAgentID == "" || ad.Child.HeadID == "" {
			return out, invalid("attempt_child", "DAG child admission linkage is invalid")
		}
		out.Child = ad.Child
	} else if a.WorkOriginID != "" || a.ChildReceiptID != "" {
		return out, invalid("attempt_child", "DAG attempt child linkage is incomplete")
	}
	for _, r := range a.Results {
		ref := seam.DAGResultRef{ResultID: r.ResultID, ReceiptID: r.ReceiptID, Sequence: r.Sequence, Source: r.Source, Outcome: seam.Outcome(r.Outcome), Turn: r.Turn, Open: r.Open}
		if at := parseTime(r.ObservedAt); !at.IsZero() {
			ref.ObservedAt = &at
		}
		out.Results = append(out.Results, ref)
	}
	out.Dependencies = append(out.Dependencies, a.Deps...)
	if w := a.Worktree; w != nil {
		var cleanup *seam.DAGWorktreeCleanupRecord
		if w.Cleanup != nil {
			copy := *w.Cleanup
			cleanup = &copy
		}
		out.Worktree = &seam.DAGWorktree{Branch: w.Branch, Path: w.Path, State: seam.DAGWorktreeState(w.State), ProposalID: w.ProposalID, Error: w.Error, Cleanup: cleanup}
	}
	if a.Level != nil {
		value := *a.Level
		out.Level = &value
	}
	if a.Escalation != nil {
		value := *a.Escalation
		out.Escalation = &value
	}
	if a.Operator != nil {
		value := *a.Operator
		out.Operator = &value
	}
	if a.Verdict != nil {
		v := verdictSnapshot(a.Verdict)
		out.Verdict = &v
	}
	for _, rep := range a.Reports {
		out.Reports = append(out.Reports, seam.DAGWorkerReport{Sequence: rep.Sequence, Kind: seam.DAGWorkerReportKind(rep.Kind), Text: rep.Text, CreatedAt: parseTime(rep.CreatedAt)})
	}
	return out, nil
}

// runProducer is the producer identity every child origin of the run carries.
func runProducer(r *seam.DAGRunSnapshot, principal string) seam.WorkProducerIdentity {
	return seam.WorkProducerIdentity{Kind: producerKind, ResourceID: r.RunID, PrincipalID: seam.OpaqueID(principal), StandingAgentID: r.Parent.StandingAgentID, ConversationID: r.Parent.ConversationID}
}
