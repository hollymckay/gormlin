package tools

import (
	"context"
	"github.com/jeffpierce/gormlin/internal/seam"
	"time"
)

// Access is what a running turn may do now, and in which folder. Grant is what
// a helper started from this call is given. FolderError says why the folder
// cannot be used now.
type Access struct {
	Tier          seam.ResolvedPermissionTier
	WorkspaceRoot string
	FolderError   error
	Grant         *seam.OperatorGrantSnapshot
}

// ExecutionContext carries host-stamped operation provenance to tool adapters.
// Tool arguments cannot replace these coordinates.
type ExecutionContext struct {
	OperationID seam.OpaqueID
	// CurrentAccess reads the turn's access and folder. Registry.Run puts them
	// into PermissionTier, WorkspaceRoot and OperatorGrant before every call.
	CurrentAccess func() (Access, error)
	// Exact host-admitted provider request that produced this tool call.
	UsageAttemptID          seam.OpaqueID
	ConfigRevision          seam.ConfigRevision
	PermissionTier          seam.ResolvedPermissionTier
	OperatorGrant           *seam.OperatorGrantSnapshot
	RecheckActionPermission func(context.Context) error
	ToolCallID              string
	AcceptedOrigin          *seam.AcceptedOrigin
	StandingAgentID         seam.OpaqueID
	// StandingAgentAuthority reads the current grant at the tool's decision point.
	StandingAgentAuthority seam.StandingAgentAuthorityReader
	// PersonalPalaceDatabase is the exact database captured from this operation's
	// elected standing-agent definition; tool arguments cannot replace it.
	PersonalPalaceDatabase string
	// ExplicitPersonalPalaceDatabase is set only when the elected definition
	// named Database. It distinguishes that role mapping from a generated first-use
	// personal database, which is valid for writes but not six-role routing.
	ExplicitPersonalPalaceDatabase string
	// WorkspaceRoot is the host-captured root for this accepted operation. It is
	// never supplied by model tool arguments.
	WorkspaceRoot        string
	GoalExecution        *seam.GoalExecutionSnapshot
	HumanSourceMessageID seam.OpaqueID
	GoalAuthority        seam.GoalAuthority
	ConversationTarget   seam.ConversationCoordinate
	// Skills is the detached catalog captured for this accepted operation.
	// It never changes between ordinary redispatches or native host-tool calls.
	Skills        *seam.SkillCatalog
	AcceptedAt    time.Time
	OperationDone <-chan struct{}
	EnterTool     func(context.Context, string, bool) (func(context.Context) error, error)
	// ParkForOperator lets a host tool that is already running wait on the
	// person mid-call (an MCP server's question): the operation then reads as
	// waiting on the person, exactly as for an operator-wait tool, until resume
	// is called. Nil when no operation owns the call.
	ParkForOperator func(ctx context.Context, callID string) (resume func(context.Context) error, err error)
	// Sample runs a model request an MCP server asked for during this call on
	// the operation's own route, admitted, capped and recorded as the
	// operation's usage; the reply is for the server only. Nil when no
	// operation owns the call.
	Sample func(ctx context.Context, request seam.MCPSamplingRequest) (seam.MCPSamplingReply, error)
	// LatestHumanInput reads the latest actually-delivered human input identity
	// for this operation. It is host-owned and cannot be supplied by tool args.
	LatestHumanInput func() seam.OpaqueID
	// Model and Route name the provider attempt that produced this tool call:
	// the admitted attempt's vendor model and route coordinate, copied from the
	// usage attribution the host built at admission. Empty when the dispatch
	// had no usage admission; never guessed.
	Model, Route string
	// Writer is the host-built Palace writer stamp for this execution:
	// Kind = origin kind (local-gui or work), Principal = StandingAgentID (not
	// Origin.ID), OperationID. WithCallWriter completes it per call with the
	// exact admitted attempt. Tool arguments cannot replace it.
	Writer seam.WriterStamp
	// Admitted is the tool set this agent's role grants, resolved when the turn
	// was accepted. nil admits every tool (no list, or Prime). Registry.Run
	// refuses anything outside it.
	Admitted *AdmittedTools
	// AuthorizeAction lets a composite host tool apply the registry's ordinary
	// admission checks to a nested host action before performing its effect.
	AuthorizeAction func(context.Context, string, string, map[string]any) error
	// RunNested runs one step of a composite tool as a call of its own, with
	// every check a single call gets (nested_run.go).
	RunNested func(context.Context, ToolCall) (ToolResult, error)
	// IsDelegatedConversation reads the accepted conversation's host-owned
	// lineage when a protected write needs to distinguish an inbox turn.
	IsDelegatedConversation func(context.Context) (bool, error)
}
type executionContextKey struct{}

func WithExecutionContext(ctx context.Context, value ExecutionContext) context.Context {
	return context.WithValue(ctx, executionContextKey{}, value)
}
func ExecutionContextFrom(ctx context.Context) ExecutionContext {
	value, _ := ctx.Value(executionContextKey{}).(ExecutionContext)
	return value
}

// WithAttemptProvenance records the admitted attempt's model and route on the
// execution context a native adapter's host tools will read.
func WithAttemptProvenance(ctx context.Context, model, route string) context.Context {
	execution := ExecutionContextFrom(ctx)
	execution.Model, execution.Route = model, route
	return WithExecutionContext(ctx, execution)
}

// WithCallWriter binds one tool call to the exact provider attempt that
// produced it and puts the completed writer stamp on ctx for the Palace Store.
// It is the one place that completes a stamp: usage attempt, tool call id, and
// the attempt's model and route (execution.Model/Route when model and route
// are empty here).
func WithCallWriter(ctx context.Context, execution ExecutionContext, attempt seam.OpaqueID, toolCallID, model, route string) context.Context {
	execution.UsageAttemptID, execution.ToolCallID = attempt, toolCallID
	if model != "" || route != "" {
		execution.Model, execution.Route = model, route
	}
	execution.Writer.UsageAttemptID = string(attempt)
	execution.Writer.Model, execution.Writer.Route = execution.Model, execution.Route
	ctx = WithExecutionContext(ctx, execution)
	if execution.Writer.Kind == "" {
		// No host stamp was built for this execution (a caller outside the
		// dispatch path). Do not manufacture or overwrite one; the Store will
		// record host-api and warn.
		return ctx
	}
	return seam.WithWriter(ctx, execution.Writer)
}

// GoalExecutionReader is the goal owner's current answer for one operation.
type GoalExecutionReader interface {
	GoalExecutionForOperation(context.Context, seam.OpaqueID) (seam.GoalExecutionCaptureReply, error)
}

// CurrentGoalExecution is the goal snapshot the execution's operation runs
// under now. GoalExecution is copied when the operation starts; a goal the
// operation creates later in the turn adopts it at the goal owner, so a
// missing copy is read there.
func CurrentGoalExecution(ctx context.Context, execution ExecutionContext, reader GoalExecutionReader) (*seam.GoalExecutionSnapshot, error) {
	if execution.GoalExecution != nil || reader == nil || execution.OperationID == "" {
		return execution.GoalExecution, nil
	}
	reply, err := reader.GoalExecutionForOperation(ctx, execution.OperationID)
	if err != nil || !reply.Selected {
		return nil, err
	}
	return &reply.Snapshot, nil
}
