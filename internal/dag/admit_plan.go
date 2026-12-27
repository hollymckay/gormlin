package dag

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type runAdmission struct {
	Parent seam.ConversationCoordinate
}

type taskAdmissionPlan struct {
	Command          seam.ChildCreateCommand
	Ordinal          int
	Dependencies     []seam.DAGDependencyRef
	ParentBinding    *seam.WorkBindingIntent
	ParentRouteModel *seam.RouteModelCoordinate
	PoolEffort       string   // the chosen member's effort, used when the task names none
	PoolNotes        []string // fallback activations, written to the run log once admitted
	Level            *int     // the level a pool attempt was chosen at
	PoolAccount      string
	PoolModel        string
	Escalation       *pendingEscalation // the reviewer order this attempt carries out
}

// addHostParts adds what the host tells the worker beside its brief and the
// reports of its dependencies. A provider may join the blocks without a break,
// so every block after the brief starts its own paragraph.
func (s *Store) addHostParts(ctx context.Context, input *seam.Content, run *runDoc, task *taskDoc) {
	verdicts, kept := earlierVerdicts(run, task)
	rejection, ruling := rejectionNote(run, task), rulingForWorker(run, task)
	for _, part := range []string{verdicts, rejection, ruling, finishNote(task)} {
		if part != "" {
			input.Blocks = append(input.Blocks, seam.ContentBlock{Type: seam.ContentBlockText, Text: part})
		}
	}
	for i := 1; i < len(input.Blocks); i++ {
		input.Blocks[i].Text = "\n\n" + input.Blocks[i].Text
	}
	if verdicts != "" || rejection != "" || ruling != "" {
		s.admissionLogger(ctx).Info("DAG worker input carries the review so far", "module", "dag", "run_id", run.RunID, "task_id", task.ID,
			"earlier_verdicts", kept, "rejection_bytes", len(rejection), "ruling_bytes", len(ruling))
	}
}

// copyRun returns a private copy of a run for work that must call the
// conversation store, which may not run under the registry mutex.
func (s *Store) copyRun(id seam.OpaqueID) (*runDoc, error) {
	var c *runDoc
	err := s.read(id, func(r *runDoc) error {
		var err error
		c, err = cloneRun(r)
		return err
	})
	return c, err
}

// planTaskAdmission works out what admitting the task would do now, from a
// private copy of the run. It writes nothing. retry skips the first-attempt
// readiness checks.
func (s *Store) planTaskAdmission(ctx context.Context, producer *conversation.WorkProducer, run *runDoc, taskID seam.OpaqueID, retry bool) (taskAdmissionPlan, error) {
	var plan taskAdmissionPlan
	if run.OperatorGrant != nil && s.checkOperatorGrant != nil {
		if err := s.checkOperatorGrant(ctx, run.OperatorGrant); err != nil {
			return plan, err
		}
	}
	if run.StopRequested && runReopenFrom(ctx) == nil {
		return plan, held("run_stop_requested", "This run was stopped, so it starts nothing by itself. Retry one of its tasks to reopen it.")
	}
	current, err := s.conversations.ReadConversationCoordinate(ctx, run.Parent.ConversationID)
	if err != nil {
		return plan, err
	}
	parent := current
	task := run.task(taskID)
	if task == nil {
		return plan, invalid("task_missing", "The DAG task does not exist.")
	}
	if retry && task.MergeConflict != nil {
		return plan, held("merge_conflict_owner_required", "The owning orchestrator handles this merge hold. If it has already resolved the hold, normal admission will continue.")
	}
	queued := queuedExecutionFrom(ctx)
	if queued != nil {
		if _, err := s.checkQueuedExecutionSource(queued, run); err != nil {
			return plan, err
		}
	} else if task.QueuedRetry != nil {
		return plan, held("retry_already_queued", "This task has a queued public Retry.")
	}
	if !retry {
		if task.Current != "" {
			return plan, held("active_attempt", "DAG task already has an attempt")
		}
		if task.State != "ready" && task.State != "held" {
			return plan, held("not_ready", "DAG task is not dependency-ready")
		}
		if task.State == "held" && len(task.Attempts) > 0 {
			return plan, held("attempt_held", "The DAG task has an existing held attempt")
		}
	}
	plan.Ordinal = len(task.Attempts) + 1
	plan.Escalation = task.Pending
	if attemptBoundReached(task) { // attempts the host started after a transient provider failure are bounded by their own wait budget
		return plan, held(causeAttemptBound, "DAG task attempt limit reached")
	}
	plan.Dependencies, err = s.dependencyInputs(ctx, producer, run, task)
	if err != nil {
		return plan, err
	}
	binding, routeModel := task.Binding.Binding, task.Binding.RouteModel
	snapshot, err := s.configuration.Read(ctx)
	if err != nil {
		return plan, err
	}
	currentRevision := snapshot.Revision
	if routeModel != nil && routeModel.IsPool() {
		minLevel := 0
		if task.Pending != nil {
			minLevel = task.Pending.MinLevel
		}
		choice, poolErr := s.resolveTaskPool(ctx, run, task, snapshot, minLevel)
		if poolErr != nil {
			return plan, poolErr
		}
		plan.PoolEffort, plan.PoolNotes, plan.Level, plan.PoolAccount, plan.PoolModel = choice.Effort, choice.Notes, &choice.Level, choice.Account, choice.Model
		routeModel = &choice.Member
	}
	if routeModel != nil {
		selected, selectErr := currentDAGRouteChoice(*routeModel, snapshot)
		if selectErr != nil {
			return plan, selectErr
		}
		routeModel = &selected
		if plan.Escalation != nil && plan.Level == nil {
			plan.PoolAccount, plan.PoolModel = string(selected.AccountID), selected.VendorModelID
		}
		if err = s.configuration.ValidateWorkRouteModel(ctx, currentRevision, *routeModel); err != nil {
			return plan, err
		}
	} else if err = s.configuration.ValidateWorkBinding(ctx, currentRevision, binding); err != nil {
		return plan, err
	}
	if run.ParentBinding.RouteModel != nil {
		selected, selectErr := currentDAGRouteChoice(*run.ParentBinding.RouteModel, snapshot)
		if selectErr != nil {
			return plan, selectErr
		}
		if err = s.configuration.ValidateWorkRouteModel(ctx, currentRevision, selected); err != nil {
			return plan, err
		}
		plan.ParentRouteModel = &selected
	} else {
		pb := run.ParentBinding.Binding
		if err = s.configuration.ValidateWorkBinding(ctx, currentRevision, pb); err != nil {
			return plan, err
		}
		plan.ParentBinding = &pb
	}
	input, err := s.dependencyContent(ctx, producer, run, taskID, task.Spec.Instructions, plan.Dependencies)
	if err != nil {
		return plan, err
	}
	s.addHostParts(ctx, &input, run, task)
	plan.Command = seam.ChildCreateCommand{CommandID: seam.NewOpaqueID(), ProducerRevision: producerRevision,
		Source: parent, Destination: parent, ChildStandingAgentID: task.Spec.StandingAgentID,
		Binding: binding, RouteModel: routeModel, ExpectedConfigRevision: currentRevision,
		Title: task.Spec.Title, Effort: plan.taskEffort(task.Spec.Effort), Input: input, OriginalAttachment: nil,
		Upstream: &seam.UpstreamWorkCoordinate{RunID: run.RunID, TaskID: taskID, AttemptID: seam.NewOpaqueID()}}
	if queued != nil {
		plan.Command.CommandID = queued.queued.ChildCommandID
		plan.Command.Upstream.AttemptID = queued.queued.AttemptID
	}
	return plan, nil
}
