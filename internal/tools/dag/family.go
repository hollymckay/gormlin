package dag

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

type Config struct {
	Lifetime          context.Context
	Store             acceptedCallerStore
	Control           seam.DAGControl
	Endpoint          seam.SurfaceEndpoint
	ReadConfig        func(context.Context) (config.Snapshot, error)
	Reports           seam.DAGWorkerReports
	MergeConflicts    mergeConflictStore
	MergeOwnerTargets seam.GoalTargetResolver
	MergeOwnerGoals   mergeGoalReader
	QualifyRouteModel func(context.Context, seam.ConfigRevision, seam.RouteModelIntent) (seam.RouteModelCoordinate, seam.UsageBindingMetadata, *seam.TypedError)
}

type acceptedCallerStore interface {
	ReadAcceptedToolCaller(context.Context, seam.LiveControlActor) (seam.Accepted, error)
	ValidateDAGReplayActor(context.Context, seam.LiveControlActor, seam.SurfaceEndpoint) error
}

// holdRuler answers a worker's task_hold for the agent that submitted its run.
type holdRuler interface {
	RuleHoldAsAgent(ctx context.Context, actor seam.LiveControlActor, runID, taskID seam.OpaqueID, text string) (seam.DAGHoldMutation, error)
}

func Handler(cfg Config) tools.RichHandler {
	return func(ctx context.Context, call tools.ToolCall) (tools.ToolResult, error) {
		if cfg.Lifetime == nil || cfg.Lifetime.Err() != nil || cfg.Store == nil || cfg.Control == nil || cfg.ReadConfig == nil {
			return tools.ToolResult{}, errors.New("Jobs system authority unavailable")
		}
		p, err := decode(call.Arguments)
		if err != nil {
			return tools.ToolResult{}, err
		}
		actor, err := caller(ctx, call)
		if err != nil {
			return tools.ToolResult{}, err
		}
		accepted, err := cfg.Store.ReadAcceptedToolCaller(ctx, actor)
		if err != nil {
			return tools.ToolResult{}, err
		}
		var reply any
		switch p.Action {
		case "spec_submit":
			reply, err = submit(ctx, cfg, call, p, actor, accepted)
		case "status":
			reply, err = status(ctx, cfg, p)
		case "merge_conflict_read", "merge_conflict_refresh", "merge_conflict_resolve":
			reply, err = mergeConflict(ctx, cfg, p, actor, accepted)
		case "log_suggested":
			if cfg.Reports == nil {
				return tools.ToolResult{}, errors.New("Jobs system worker-report authority unavailable")
			}
			reply, err = cfg.Reports.LogWorkerReport(ctx, actor, strings.TrimPrefix(p.Action, "log_"), p.Text)
		case "log_verdict":
			verdicts, ok := cfg.Reports.(seam.DAGWorkerVerdicts)
			if !ok {
				return tools.ToolResult{}, errors.New("Jobs system review-verdict authority unavailable")
			}
			reply, err = verdicts.LogReviewVerdict(ctx, actor, p.Decision, p.Text)
		case "rule_hold":
			ruler, ok := cfg.Reports.(holdRuler)
			if !ok {
				return tools.ToolResult{}, errors.New("Jobs system worker-hold ruling authority unavailable")
			}
			reply, err = ruler.RuleHoldAsAgent(ctx, actor, p.RunID, p.TaskID, p.Text)
		default:
			reply, err = cfg.Control.ControlDAG(ctx, seam.DAGTaskCommand{Endpoint: cfg.Endpoint, CommandID: commandID(actor),
				Action: seam.DAGTaskAction(p.Action), RunID: p.RunID, TaskID: p.TaskID, ExpectedAttemptID: p.ExpectedAttemptID, RetryChoice: p.RetryChoice, Reason: p.Text, FromAgent: true, Actor: &actor})
		}
		if err != nil {
			return tools.ToolResult{}, err
		}
		raw, err := json.Marshal(reply)
		if err != nil || len(raw) > 16<<20 {
			return tools.ToolResult{}, errors.New("Jobs system reply cannot be represented within its 16 MiB bound")
		}
		if p.Action == "status" {
			slog.InfoContext(ctx, "DAG status reply", "module", "dag", "view", statusView(p), "run_id", p.RunID, "response_bytes", len(raw))
		}
		return tools.TextResult(string(raw)), nil
	}
}

func caller(ctx context.Context, call tools.ToolCall) (seam.LiveControlActor, error) {
	e := tools.ExecutionContextFrom(ctx)
	if e.AcceptedOrigin == nil {
		return seam.LiveControlActor{}, errors.New("Jobs system tool has no host conversation context")
	}
	origin := *e.AcceptedOrigin
	principal := origin.Endpoint.PrincipalID
	if origin.Work != nil {
		principal = origin.Work.Producer.PrincipalID
	}
	return seam.LiveControlActor{PrincipalID: principal, OperationID: e.OperationID, ToolCallID: call.ID,
		StandingAgentID: e.StandingAgentID, ConfigRevision: e.ConfigRevision, Origin: origin}, nil
}

func commandID(actor seam.LiveControlActor) seam.OpaqueID {
	raw, _ := json.Marshal([]string{"gormlin.jobs-system.v1", string(actor.OperationID), actor.ToolCallID})
	sum := sha256.Sum256(raw)
	return seam.OpaqueID(hex.EncodeToString(sum[:]))
}
