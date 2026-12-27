package child

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/message"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

type Config struct {
	Lifetime          context.Context
	Store             *conversation.Store
	Messages          *message.Authority
	ReadConfig        func(context.Context) (config.Snapshot, error)
	QualifyRouteModel func(context.Context, seam.ConfigRevision, seam.RouteModelIntent) (seam.RouteModelCoordinate, seam.UsageBindingMetadata, *seam.TypedError)
	GoalLinker        interface {
		LinkGoalChildOriginToParentOperation(context.Context, seam.OpaqueID, seam.OpaqueID) (seam.GoalExecutionSnapshot, bool, error)
		GoalExecutionForOperation(context.Context, seam.OpaqueID) (seam.GoalExecutionCaptureReply, error)
		SettleUnenrolledGoalChild(context.Context, seam.GoalExecutionSnapshot, seam.OpaqueID) error
		ActivateGoalChild(context.Context, seam.GoalExecutionSnapshot, seam.OpaqueID, func() error) error
	}
}
type params struct {
	Action          string                 `json:"action"`
	StandingAgentID seam.OpaqueID          `json:"standing_agent_id"`
	BindingID       seam.OpaqueID          `json:"model_binding_id"`
	RouteModel      *seam.RouteModelIntent `json:"route_model,omitempty"`
	Title           string                 `json:"title"`
	Effort          string                 `json:"effort"`
	Input           string                 `json:"input"`
	OriginID        seam.OpaqueID          `json:"work_origin_id"`
	OperationID     seam.OpaqueID          `json:"operation_id"`
}

func Handler(cfg Config) tools.RichHandler {
	return func(ctx context.Context, call tools.ToolCall) (tools.ToolResult, error) {
		if cfg.Store == nil {
			return tools.ToolResult{}, errors.New("child authority unavailable")
		}
		var p params
		if len(call.Arguments) > seam.MaxWorkCommandBytes {
			return tools.ToolResult{}, errors.New("child arguments exceed bound")
		}
		decoder := json.NewDecoder(bytes.NewReader(call.Arguments))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&p); err != nil {
			return tools.ToolResult{}, errors.New("invalid child arguments")
		}
		if decoder.Decode(&struct{}{}) != io.EOF {
			return tools.ToolResult{}, errors.New("trailing child arguments")
		}
		execution := tools.ExecutionContextFrom(ctx)
		if p.Action == "status" {
			if p.OriginID == "" || p.OperationID != "" || p.StandingAgentID != "" || p.BindingID != "" || p.RouteModel != nil || p.Title != "" || p.Effort != "" || p.Input != "" {
				return tools.ToolResult{}, errors.New("status requires a child work_origin_id")
			}
			status, err := cfg.Store.ReadScopedChildStatus(ctx, execution.OperationID, execution.StandingAgentID, p.OriginID)
			if err != nil {
				return tools.ToolResult{}, err
			}
			reply, images := executionReply(status)
			return encodeChildReply(reply, images)
		}
		if cfg.Lifetime == nil || cfg.Lifetime.Err() != nil || cfg.Messages == nil || cfg.ReadConfig == nil {
			return tools.ToolResult{}, errors.New("child authority unavailable")
		}
		if execution.AcceptedOrigin == nil {
			return tools.ToolResult{}, errors.New("child tool has no host conversation context")
		}
		accepted, err := cfg.Store.ReadChildToolCaller(ctx, cfg.Lifetime, execution.OperationID, execution.StandingAgentID, execution.AcceptedOrigin)
		if err != nil {
			return tools.ToolResult{}, err
		}
		var reply any

		switch p.Action {
		case "spawn":
			reply, err = spawn(ctx, cfg, call, p, execution, accepted)
		case "cancel":
			if p.OriginID == "" || p.StandingAgentID != "" || p.BindingID != "" || p.RouteModel != nil || p.Title != "" || p.Effort != "" || p.Input != "" {
				return tools.ToolResult{}, errors.New("cancel requires exact child origin without spawn fields")
			}
			producer, _, scopeGuard, openErr := cfg.Store.OpenScopedChildMessageProducer(ctx, cfg.Lifetime, execution.OperationID, p.OriginID)
			if openErr != nil {
				return tools.ToolResult{}, openErr
			}
			snapshot, readErr := cfg.Store.ReadWorkExecution(ctx, producer, p.OriginID)
			if readErr != nil {
				return tools.ToolResult{}, readErr
			}
			if p.OperationID == "" {
				stopKey, _ := json.Marshal([]string{"gormlin.child.stop.v1", string(p.OriginID)})
				sum := sha256.Sum256(stopKey)
				command := seam.ChildStopCommand{
					CommandID: seam.OpaqueID(hex.EncodeToString(sum[:])), ChildWorkOriginID: p.OriginID,
					ProducerRevision: snapshot.Enrollment.Command.ProducerRevision,
				}
				var stop seam.ChildStopReply
				var stopErr error
				if scopeGuard == nil {
					stop, stopErr = cfg.Store.StopUnadmittedChild(ctx, producer, command)
				} else {
					stop, stopErr = cfg.Store.StopUnadmittedChildWithGuard(ctx, producer, command, scopeGuard)
				}
				err = stopErr
				if err == nil {
					reply = stopReply(stop)
				}
				break
			}
			if snapshot.Invocation == nil || snapshot.Invocation.Accepted.OperationID != p.OperationID {
				return tools.ToolResult{}, errors.New("child cancellation operation does not match retained invocation")
			}
			var outcome seam.CancelOutcome
			var cancelErr error
			outcome, cancelErr = cfg.Messages.CancelWithGuard(ctx, p.OperationID, message.CancellationCauseOperatorStop, func(guardCtx context.Context, operation seam.OpaqueID) (func(), error) {
				return cfg.Store.GuardLatestChildWorkCancellation(guardCtx, producer, p.OriginID, operation, scopeGuard)
			})
			err = cancelErr
			reply = struct {
				OperationID seam.OpaqueID      `json:"operation_id"`
				Outcome     seam.CancelOutcome `json:"request_outcome"`
			}{p.OperationID, outcome}
		default:
			return tools.ToolResult{}, errors.New("unknown child action")
		}
		if err != nil {
			return tools.ToolResult{}, err
		}
		return encodeChildReply(reply, nil)
	}
}

func encodeChildReply(reply any, images []tools.Block) (tools.ToolResult, error) {
	raw, err := json.Marshal(reply)
	if err != nil {
		return tools.ToolResult{}, err
	}
	if len(raw) > 16<<20 {
		return tools.ToolResult{}, errors.New("child reply exceeds read bound")
	}
	result := tools.TextResult(string(raw))
	result.Blocks = append(result.Blocks, images...)
	return result, nil
}

func spawn(ctx context.Context, cfg Config, call tools.ToolCall, p params, execution tools.ExecutionContext, accepted seam.Accepted) (any, error) {
	if p.StandingAgentID == "" || p.Input == "" || p.OriginID != "" || p.OperationID != "" || (p.BindingID != "" && p.RouteModel != nil) {
		return nil, errors.New("spawn requires standing_agent_id, input, and at most one explicit target; no origin override")
	}
	if p.Effort != "" && !seam.ValidReasoningEffort(p.Effort) {
		return nil, fmt.Errorf("%s: spawn effort is not a valid native effort token", seam.CodeConfigInvalid)
	}
	if execution.CheckOperatorGrant != nil && !accepted.OperatorGrant.Valid() {
		return nil, seam.TypedError{Code: seam.CodePolicyUnavailable, Phase: seam.PhaseValidation,
			Retryability: seam.RetryNever, Fallback: seam.FallbackNever, Resumption: seam.ResumptionNone,
			Presentation:    seam.PresentationUserAction,
			Message:         "The parent turn has no saved operator permissions. Start a new turn before delegating this work.",
			UnderlyingCause: seam.UnderlyingCause{Source: "tools.child", Type: "parent_operator_grant_missing"}}
	}
	producer, _, _, err := cfg.Store.OpenMessageWorkProducer(ctx, cfg.Lifetime, execution.OperationID)
	if err != nil {
		return nil, err
	}
	source := seam.ConversationCoordinate{ConversationID: accepted.ConversationID, StandingAgentID: accepted.StandingAgentID, HeadID: accepted.ConversationHeadID, Generation: accepted.ExpectedConversationGeneration}
	raw, _ := json.Marshal([]string{"gormlin.child.spawn.v1", string(execution.OperationID), call.ID})
	sum := sha256.Sum256(raw)
	cmd := seam.ChildCreateCommand{CommandID: seam.OpaqueID(hex.EncodeToString(sum[:])), ProducerRevision: 1, Source: source, Destination: source, ChildStandingAgentID: p.StandingAgentID, Title: p.Title, Input: seam.TextContent(p.Input)}
	if execution.AcceptedOrigin.Work != nil {
		originID := execution.AcceptedOrigin.Work.WorkOriginID
		cmd.ParentWorkOriginID = &originID
	}
	if p.RouteModel != nil {
		cmd.RouteModel = &seam.RouteModelCoordinate{RouteModelIntent: *p.RouteModel}
	} else if p.BindingID == "" {
		cmd.RouteModel = seam.CloneRouteModelCoordinate(accepted.SelectedRouteModel)
	}
	snapshot, err := cfg.ReadConfig(ctx)
	if err != nil {
		return nil, err
	}
	selection, err := childSelection(ctx, cfg, snapshot, p, accepted)
	if err != nil {
		return nil, err
	}
	cmd.Binding, cmd.RouteModel, cmd.ExpectedConfigRevision = selection.binding, selection.routeModel, snapshot.Revision
	if err = seam.CheckRouteEffort(p.Effort, selection.routeModel); err != nil {
		return nil, err
	}
	cmd.Effort = p.Effort
	if selection.routeModel != nil && selection.routeModel.ConfigurationRevision != 0 {
		cmd.ExpectedConfigRevision = selection.routeModel.ConfigurationRevision
	}
	// Source is the accepted operation, not its current view. The operation's
	// lifetime owns the tool call; the admitted child owns independent execution.
	var hooks []conversation.ChildAdmissionCommitHook
	goal, err := tools.CurrentGoalExecution(ctx, execution, cfg.GoalLinker)
	if err != nil {
		return nil, err
	}
	if goal != nil && cfg.GoalLinker != nil {
		hooks = append(hooks, conversation.ChildAdmissionCommitHook{Link: func(linkCtx context.Context, child seam.ChildAdmission) error {
			linked, found, linkErr := cfg.GoalLinker.LinkGoalChildOriginToParentOperation(linkCtx, goal.OperationID, child.WorkOriginID)
			if linkErr != nil {
				return linkErr
			}
			if !found {
				return errors.New("accepted parent goal no longer resolves for child admission")
			}
			if linked.GoalRevision != goal.GoalRevision {
				slog.Info("child goal admission continued after parent edit", "module", "tools.child", "receipt", true,
					"operation_id", goal.OperationID, "goal_id", goal.GoalID,
					"accepted_revision", goal.GoalRevision, "current_revision", linked.GoalRevision,
					"cause", "parent_goal_edited_after_acceptance", "effect", "child inherits the accepted goal scope")
			}
			return nil
		}, Activate: func(activateCtx context.Context, child seam.ChildAdmission, publish func() error) error {
			return cfg.GoalLinker.ActivateGoalChild(activateCtx, *goal, child.WorkOriginID, publish)
		}, NotEnrolled: func(settleCtx context.Context, child seam.ChildAdmission) error {
			return cfg.GoalLinker.SettleUnenrolledGoalChild(settleCtx, *goal, child.WorkOriginID)
		}})
	}
	admitted, err := cfg.Store.AdmitExecutableSelectionChild(ctx, producer, cmd, selection.parentBinding, selection.parentRouteModel, hooks...)
	if err != nil {
		return nil, err
	}
	if err := registerTurnChildStopper(cfg, execution, admitted); err != nil {
		return nil, err
	}
	return admissionReply(admitted), nil
}
