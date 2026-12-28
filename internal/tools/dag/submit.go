package dag

import (
	"context"
	"errors"
	"slices"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

func submit(ctx context.Context, cfg Config, call tools.ToolCall, p params, actor seam.LiveControlActor, accepted seam.Accepted) (seam.DAGMutation, error) {
	var out seam.DAGMutation
	var inheritedModel string
	source := seam.DAGAgentSubmission{Actor: actor}
	snapshot, err := cfg.ReadConfig(ctx)
	if err != nil {
		return out, err
	}
	cmd := seam.DAGCreateCommand{AttachmentCoordinate: seam.AttachmentCoordinate{Endpoint: cfg.Endpoint, ConversationID: accepted.ConversationID},
		CommandID: commandID(actor), ExpectedHeadID: accepted.ConversationHeadID, ExpectedGeneration: accepted.ExpectedConversationGeneration,
		ExpectedConfigRevision: snapshot.Revision, ParentRouteModel: seam.CloneRouteModelCoordinate(accepted.SelectedRouteModel),
		OperatorGrant: tools.ExecutionContextFrom(ctx).OperatorGrant,
		Agent:         &source, Definition: seam.DAGDefinition{Title: p.Title}}
	if cmd.ParentRouteModel == nil {
		cmd.ParentBindingID = accepted.SelectedBinding.ModelBindingID
	}
	for _, task := range p.Tasks {
		spec := seam.DAGTaskSpec{Key: task.Key, Title: task.Title, StandingAgentID: task.StandingAgentID, Instructions: task.Instructions, DependsOn: task.DependsOn, Effort: task.Effort, Reviews: task.Reviews}
		if task.MaxTurns != nil {
			spec.MaxTurns = max(0, *task.MaxTurns)
		}
		if spec.Reviews != "" && !slices.Contains(spec.DependsOn, spec.Reviews) {
			spec.DependsOn = append(append([]string(nil), spec.DependsOn...), spec.Reviews)
		}
		if spec.Title == "" {
			spec.Title = task.Key
		}
		if task.BindingID != "" && task.RouteModel != nil {
			return out, errors.New("Jobs system task must choose either route_model or model_binding_id")
		}
		selected, inherits := task.RouteModel, false
		if selected == nil && task.BindingID == "" {
			// The run default, else this conversation's own model.
			if p.RouteModel != nil {
				selected = p.RouteModel
			} else if accepted.SelectedRouteModel != nil {
				selected = &accepted.SelectedRouteModel.RouteModelIntent
				inherits = true
			}
		}
		if selected != nil && selected.IsPool() {
			// A pool is resolved to one member when the task is admitted.
			spec.RouteModel = &seam.RouteModelCoordinate{RouteModelIntent: *selected, ObservationProvenance: seam.RouteModelObservationUnavailable}
		} else if selected != nil {
			if cfg.QualifyRouteModel == nil {
				return out, errors.New("Jobs system route-model authority unavailable")
			}
			choice, _, refusal := cfg.QualifyRouteModel(ctx, seam.ConfigRevisionInt(int64(snapshot.Revision)), *selected)
			if refusal != nil {
				return out, refusal
			}
			if !seam.SameRouteModelSelection(choice.RouteModelIntent, *selected) {
				return out, errors.New("Jobs system route qualification changed the selected account, route, payer, model or mode")
			}
			spec.RouteModel = seam.CloneRouteModelCoordinate(&choice)
			if inherits {
				inheritedModel = spec.RouteModel.VendorModelID
			}
		} else {
			spec.ModelBindingID = task.BindingID
			if spec.ModelBindingID == "" {
				spec.ModelBindingID = cmd.ParentBindingID
			}
		}
		cmd.Definition.Tasks = append(cmd.Definition.Tasks, spec)
	}
	out, err = cfg.Control.CreateDAG(ctx, cmd)
	if err != nil {
		return out, err
	}
	// Name the caller's model when a task fell back to it, so a forgotten
	// route_model is visible before any worker starts.
	out.InheritedModel = inheritedModel
	return out, nil
}
