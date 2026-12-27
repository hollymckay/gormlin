package dag

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// dagSelection decodes both historical binding-only rows and new route-model
// rows without rewriting accepted legacy work.
type dagSelection struct {
	Binding    seam.WorkBindingIntent     `json:"binding"`
	RouteModel *seam.RouteModelCoordinate `json:"route_model,omitempty"`
}

func decodeDAGSelection(raw string) (dagSelection, error) {
	var selection dagSelection
	if json.Unmarshal([]byte(raw), &selection) == nil && (selection.Binding != (seam.WorkBindingIntent{}) || selection.RouteModel != nil) {
		return selection, nil
	}
	if err := json.Unmarshal([]byte(raw), &selection.Binding); err != nil {
		return selection, err
	}
	return selection, nil
}
func validDAGRouteChoice(choice *seam.RouteModelCoordinate) bool {
	if choice != nil && choice.IsPool() {
		return boundedDAGText(choice.PoolID, 128)
	}
	if choice == nil || !choice.RouteModelIntent.Complete() || !utf8.ValidString(choice.VendorModelID) || len(choice.VendorModelID) > 512 {
		return false
	}
	for _, value := range []string{string(choice.AccountID), string(choice.RouteInstanceID), string(choice.RouteTypeID), string(choice.CredentialReference), string(choice.BillingLaneID)} {
		if !boundedDAGText(value, 512) {
			return false
		}
	}
	return choice.ObservationID == "" || boundedDAGText(string(choice.ObservationID), 512)
}

func (s *Store) CreateDAG(ctx context.Context, cmd seam.DAGCreateCommand) (out seam.DAGMutation, err error) {
	return s.createDAGReplay(ctx, cmd)
}

func (s *Store) createDAGCurrent(ctx context.Context, cmd seam.DAGCreateCommand, marker *runCreateReplayMarker) (out seam.DAGMutation, err error) {
	if err = validateCreate(cmd); err != nil {
		return out, err
	}
	stage := "validate"
	var attemptedRunID seam.OpaqueID
	defer func() {
		if err != nil {
			effect := createFailureEffect(stage, err)
			s.log.Log(ctx, refusalLevel(err), "DAG create failed", refusalAttrs(err, effect, "module", "dag", "command_id", cmd.CommandID, "run_id", attemptedRunID, "stage", stage, "cause", diagnosticCause(err))...)
		}
	}()
	current, err := s.configuration.Read(ctx)
	if err != nil {
		return out, err
	}
	cmd, err = rebaseDAGCreateChoices(cmd, current)
	if err != nil {
		return out, err
	}
	preparedWorkspace, err := s.prepareGUIWorkspace(ctx, cmd)
	if err != nil {
		return out, err
	}
	stage = "agent_preparation"
	agents := s.prepareCreateAgents(ctx, cmd)
	stage = "parent_attachment"
	attachment, parent, err := s.createParent(ctx, &cmd)
	if err != nil {
		return out, err
	}
	runWorkspace, err := s.createWorkspace(ctx, cmd, preparedWorkspace)
	if err != nil {
		return out, err
	}
	// A run whose workspace is a worker checkout keeps that checkout's git as its
	// base. Hold the claim until the run is saved so the startup sweep cannot
	// remove the checkout in between.
	if runWorkspace != nil {
		releaseCheckout, claimErr := s.claimCheckout(ctx, runWorkspace.Selection.Path)
		if claimErr != nil {
			stage = "workspace_checkout"
			return out, claimErr
		}
		defer releaseCheckout()
	}
	stage = "binding_validation"
	snap, err := config.ReadCurrent(ctx, cmd.ExpectedConfigRevision, "dag_create")
	if err != nil {
		return out, err
	}
	var binding seam.WorkBindingIntent
	if cmd.ParentRouteModel != nil {
		if err = s.configuration.ValidateWorkRouteModel(ctx, cmd.ExpectedConfigRevision, *cmd.ParentRouteModel); err != nil {
			return out, err
		}
	} else {
		binding, err = config.WorkBindingIntentFor(snap.Config, cmd.ParentBindingID)
		if err != nil {
			return out, err
		}
		if err = s.configuration.ValidateWorkBinding(ctx, cmd.ExpectedConfigRevision, binding); err != nil {
			return out, err
		}
	}
	taskBindings := make(map[string]seam.WorkBindingIntent, len(cmd.Definition.Tasks))
	for _, spec := range cmd.Definition.Tasks {
		prepared := agents[spec.StandingAgentID]
		if prepared.err != nil {
			return out, prepared.err
		}
		definition, resolveErr := s.configuration.VerifyPreparedStandingAgent(ctx, prepared.value)
		if resolveErr != nil {
			return out, resolveErr
		}
		if definition != nil && !definition.Enabled {
			return out, typed(seam.CodeAgentDisabled, seam.PhaseValidation, "task_agent_disabled", "The DAG task standing agent is disabled")
		}
		if spec.RouteModel != nil {
			if bindingErr := s.validateTaskRoute(ctx, cmd.ExpectedConfigRevision, *spec.RouteModel); bindingErr != nil {
				return out, bindingErr
			}
		} else {
			taskBinding, bindingErr := config.WorkBindingIntentFor(snap.Config, spec.ModelBindingID)
			if bindingErr != nil {
				return out, bindingErr
			}
			if bindingErr = s.configuration.ValidateWorkBinding(ctx, cmd.ExpectedConfigRevision, taskBinding); bindingErr != nil {
				return out, bindingErr
			}
			taskBindings[spec.Key] = taskBinding
		}
	}
	stage = "operator_grant"
	grant, err := s.freezeRunOperatorGrant(ctx, cmd, parent, runWorkspace, snap)
	if err != nil {
		return out, err
	}
	stage = "build_run"
	runID := seam.NewOpaqueID()
	if marker != nil {
		runID = marker.Result.RunID
	}
	originalTitleRunes := utf8.RuneCountInString(cmd.Definition.Title)
	if originalTitleRunes > 200 {
		cmd.Definition.Title = truncateDAGTitle(cmd.Definition.Title, 200)
	}
	cmd.Definition.Tasks = append([]seam.DAGTaskSpec(nil), cmd.Definition.Tasks...)
	for i, spec := range cmd.Definition.Tasks {
		if n := utf8.RuneCountInString(spec.Title); n > 200 {
			cmd.Definition.Tasks[i].Title = truncateDAGTitle(spec.Title, 200)
			s.log.Info("DAG task title truncated", "module", "dag", "run_id", runID, "task_key", spec.Key, "original_runes", n, "kept_runes", 200)
		}
	}
	for i, spec := range cmd.Definition.Tasks {
		unique := make([]string, 0, len(spec.DependsOn))
		for _, d := range spec.DependsOn {
			if !containsKey(unique, d) {
				unique = append(unique, d)
			}
		}
		if len(unique) == len(spec.DependsOn) {
			continue
		}
		cmd.Definition.Tasks[i].DependsOn = unique
		s.log.Info("DAG task dependency named twice counted once", "module", "dag", "run_id", runID, "task_key", spec.Key,
			"named", len(spec.DependsOn), "edges", len(unique), "cause", "a repeated name in depends_on is the same edge")
	}
	definitionJSON, _ := json.Marshal(cmd.Definition)
	run := &runDoc{RunID: runID, Principal: string(cmd.Endpoint.PrincipalID), Endpoint: cmd.Endpoint,
		AttachmentID: string(attachment.AttachmentID), AttachmentRevision: int64(attachment.Revision), Parent: parent, OperatorGrant: grant,
		ParentBinding: dagSelection{Binding: binding, RouteModel: cloneDAGRouteModel(cmd.ParentRouteModel)}, DefinitionDigest: rawDigest(definitionJSON),
		Definition: definitionJSON, Title: cmd.Definition.Title, State: "pending", Revision: 1, CreatedAt: now(), Workspace: runWorkspace}
	if marker != nil {
		run.CreateReplay = marker
	}
	attemptedRunID = run.RunID
	if cmd.Agent != nil {
		run.CallerOperationID, run.CallerToolCallID = string(cmd.Agent.Actor.OperationID), cmd.Agent.Actor.ToolCallID
		stage = "goal_attribution"
		if err = s.recordRunGoal(ctx, run); err != nil {
			return out, err
		}
	}
	ids := make(map[string]seam.OpaqueID, len(cmd.Definition.Tasks))
	for _, spec := range cmd.Definition.Tasks {
		spec = cloneDAGTaskSpec(spec)
		id := seam.NewOpaqueID()
		ids[spec.Key] = id
		state := "pending"
		if len(spec.DependsOn) == 0 {
			state = "ready"
		}
		run.Tasks = append(run.Tasks, &taskDoc{ID: id, Key: spec.Key, Spec: spec, Binding: dagSelection{Binding: taskBindings[spec.Key], RouteModel: spec.RouteModel}, State: state})
	}
	for _, spec := range cmd.Definition.Tasks {
		for _, dep := range spec.DependsOn {
			run.Edges = append(run.Edges, edgeDoc{Parent: ids[dep], Child: ids[spec.Key]})
		}
	}
	run.appendLog("run_created", "", "", "", "")
	stage = "write_run"
	err = s.insert(run)
	s.checkouts.inserts.Add(1) // saved or unconfirmed: either way the sweep must re-read which runs live in which checkout
	if err != nil {
		return out, createInsertError(run.RunID, err)
	}
	if run.Workspace != nil {
		s.log.Info("Jobs workspace captured", "module", "dag", "run_id", run.RunID, "workspace_source", run.Workspace.Selection.Source,
			"workspace_revision", run.Workspace.Selection.Revision, "workspace_config_revision", run.Workspace.ConfigRevision)
	}
	if marker != nil {
		out = marker.Result
	} else {
		out = seam.DAGMutation{SchemaVersion: seam.DAGMutationSchema, CommandID: cmd.CommandID, ReceiptID: seam.NewOpaqueID(), RunID: run.RunID, Revision: s.catalogRevision(), Disposition: "created"}
	}
	if originalTitleRunes > 200 {
		s.log.Info("DAG run title truncated", "module", "dag", "receipt", true, "run_id", run.RunID, "field", "title",
			"original_runes", originalTitleRunes, "kept_runes", utf8.RuneCountInString(run.Title))
	}
	s.log.Info("DAG run created", "module", "dag", "run_id", run.RunID, "sequence", run.Sequence, "tasks", len(run.Tasks), "config_revision", cmd.ExpectedConfigRevision)
	return out, nil
}

func createInsertError(runID seam.OpaqueID, err error) error {
	if disposition, ok := err.(*runWriteDispositionError); ok {
		if disposition.AttemptedHere {
			return errors.Join(typed(seam.CodeDAGCreateUnconfirmed, seam.PhaseValidation, "run_create_unconfirmed", fmt.Sprintf("Run %s could not be confirmed. Send the same request again: if the run was saved, the host recognizes its command id and returns it instead of creating a second one. If the run does not appear, send the request with a new command id.", runID)), err)
		}
	}
	return err
}

// Only this insert's disposition can prove it did not enter the writer.
// Untyped errors and attempted writes retain the original run identity.
func createFailureEffect(stage string, err error) string {
	if stage == "write_run" {
		var disposition *runWriteDispositionError
		known := errors.As(err, &disposition)
		if !known || disposition.AttemptedHere {
			return "run creation was not confirmed; preserve the original run identity for recovery"
		}
	}
	return "no run was created"
}
