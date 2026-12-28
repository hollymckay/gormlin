package tools

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/toolperm"
)

// CodeToolPermissionDenied marks a call the permission authority refused: an
// operator rule, a declined Ask card, or an Ask that could not be raised.
const CodeToolPermissionDenied = "ERR-TOOL-PERMISSION-DENIED"

// PermissionAuthority is the operator's permission decision point. Registry.Run
// consults it after the permission tier has admitted a call.
type PermissionAuthority interface {
	Evaluate(toolperm.Request) toolperm.Verdict
	Ask(ctx context.Context, req toolperm.Request, v toolperm.Verdict, intro string) (toolperm.Decision, error)
}

// MCPRisk classifies a remote MCP tool from its reviewed descriptor row; a tool
// with no row is toolperm.RiskUnreviewed.
type MCPRisk func(server, tool string) toolperm.Risk

// SetPermissions installs the permission authority and the MCP review lookup.
// Both are required together: a remote call cannot be classified without the
// lookup, and an unclassified call must not pass as reviewed.
func (r *Registry) SetPermissions(authority PermissionAuthority, risk MCPRisk) {
	r.mu.Lock()
	r.permission, r.mcpRisk = authority, risk
	r.mu.Unlock()
}

// admitPermission returns nil to run the call or the refusal to return.
func (r *Registry) admitPermission(ctx context.Context, call ToolCall, execution ExecutionContext, origin Origin,
	family, action string, args map[string]any, resource Resource, boundApproval *string) *ToolResult {
	r.mu.RLock()
	authority, risk := r.permission, r.mcpRisk
	r.mu.RUnlock()
	if authority == nil {
		return nil
	}
	decidePlaces(ctx, family, action, args, resource, origin.WorkspaceRoots)
	req := permissionRequest(ctx, execution, origin, call, family, action, args, resource)
	if family == "mcp" && action == "call" {
		if risk == nil {
			return refusal(call.ID, "remote MCP tools cannot be classified: no review lookup is installed")
		}
		req.Risk = risk(resource.Secondary, resource.Primary)
	}
	verdict := inheritedVerdict(ctx, execution, authority, req, authority.Evaluate(req))
	if family == "fs" && action == "list" && answeredInCall(ctx, verdict) {
		return nil // the operator saw the pattern that names this folder
	}
	refused := settleAdmittedPermission(ctx, authority, execution, call, req, verdict, boundApproval)
	if refused == nil {
		allowedAgain(ctx, authority, execution, req, verdict)
	}
	return refused
}

func settleAdmittedPermission(ctx context.Context, authority PermissionAuthority, execution ExecutionContext, call ToolCall, req toolperm.Request, verdict toolperm.Verdict, boundApproval *string) *ToolResult {
	var decision toolperm.Decision
	if refused := settlePermissionDecision(ctx, authority, execution, call, req, verdict, &decision); refused != nil {
		return refused
	}
	boundID := verdict.ConversationApprovalID()
	// With several scopes the yes counts for the rules and scopes it was shown.
	if verdict.Outcome == toolperm.Ask && (execution.OperatorGrant != nil || len(req.Scopes) > 1) {
		live := inheritedVerdict(ctx, execution, authority, req, authority.Evaluate(req))
		if live.Outcome == toolperm.Deny {
			return settlePermission(ctx, authority, execution, call, req, live)
		}
		if len(req.Scopes) > 1 && live.Outcome == toolperm.Ask && !verdict.Answers(live) {
			recordPermission(ctx, req, "ask_changed", live.RuleKey, live.Revision)
			return refusalOf(call.ID, "permission_rule_changed", "The operator’s permissions changed while this action waited. No action was taken.")
		}
		if decision.Choice == toolperm.ChoiceConversation && verdict.HasBoundConversationApproval() {
			boundID = live.ConversationApprovalID()
			if boundID == "" || boundID != decision.ConversationGrantID {
				return refusalOf(call.ID, "operator_grant_revoked", "The operator’s permissions changed while this action waited. No action was taken.")
			}
		}
	}
	// The main handler uses this exact grant at its effect boundary. Typed
	// nested access gates make their own decisions and never overwrite it.
	if boundApproval != nil {
		*boundApproval = boundID
	}
	return nil
}

func permissionRequest(ctx context.Context, execution ExecutionContext, origin Origin, call ToolCall, family, action string, args map[string]any, resource Resource) toolperm.Request {
	req := toolperm.Request{Agent: string(execution.StandingAgentID), Preview: callPreview(call.Name, args),
		ConversationID: origin.ConversationID, OperationID: origin.OperationID, ToolCallID: call.ID}
	switch {
	case family == "mcp" && action == "call":
		req.Subjects = toolperm.SubjectChain(family, action, resource.Secondary, resource.Primary)
	case family == "mcp" && toolperm.ReadsMCPServerContent(action):
		req.Subjects = toolperm.SubjectChain(family, action, resource.Secondary, "")
	default:
		req.Subjects = toolperm.SubjectChain(family, action, "", "")
	}
	// Where the place was recorded the rules are matched with it, not with where
	// the path leads by now.
	if req.Scopes = decidedScopes(ctx, resource, origin.WorkspaceRoots); req.Scopes == nil {
		req.Scopes = permissionScopes(resource, origin.WorkspaceRoots)
	} else {
		req.Covers = decidedSeen(ctx).covers
	}
	req.Reads = takenAlong(ctx, family, action, args, resource, origin.WorkspaceRoots)
	req.Removes = takenAway(ctx, family, action, args, resource, origin.WorkspaceRoots)
	return req
}

func settlePermission(ctx context.Context, authority PermissionAuthority, execution ExecutionContext, call ToolCall, req toolperm.Request, verdict toolperm.Verdict) *ToolResult {
	return settlePermissionDecision(ctx, authority, execution, call, req, verdict, nil)
}

func settlePermissionDecision(ctx context.Context, authority PermissionAuthority, execution ExecutionContext, call ToolCall, req toolperm.Request, verdict toolperm.Verdict, selected *toolperm.Decision) *ToolResult {
	if verdict.Outcome != toolperm.Allow {
		diag.UnitFrom(ctx).Set("permission_decided_scope", verdict.Scope)
	}
	switch verdict.Outcome {
	case toolperm.Allow:
		slog.DebugContext(ctx, "tool permission allowed", "module", "tools", "operation_id", req.OperationID,
			"tool_call_id", call.ID, "subject", req.Subject(), "scopes", req.Scopes, "source", verdict.Source, "rule", verdict.RuleKey,
			"scope", verdict.Scope, "config_revision", verdict.Revision)
		return nil
	case toolperm.Deny:
		recordPermission(ctx, req, "deny", verdict.RuleKey, verdict.Revision)
		cause := "permission_rule_denied"
		if verdict.Source == "operator_grant_revoked" || verdict.Source == "operator_grant_unavailable" || verdict.Source == toolperm.SourceFolderUnsaved {
			cause = verdict.Source
		}
		return refusalOf(call.ID, cause, verdict.Reason)
	}
	if execution.EnterTool == nil || execution.AcceptedOrigin == nil {
		recordPermission(ctx, req, "ask_unraisable", verdict.RuleKey, verdict.Revision)
		result := refusalOf(call.ID, "no_operator_conversation", verdict.Reason+", and this call has no operator conversation to ask")
		result.Failure.OperatorActionable = true
		return result
	}
	complete, err := execution.EnterTool(ctx, call.ID, true)
	if err != nil {
		return permissionPromptFailed(ctx, call.ID, err)
	}
	decision, askErr := func() (decision toolperm.Decision, err error) {
		defer func() {
			if doneErr := safeToolCompletion(complete, ctx); doneErr != nil {
				slog.WarnContext(ctx, "permission wait completion failed", "module", "tools", "tool_call_id", call.ID, "error", doneErr)
				if err == nil {
					err = doneErr
				}
			}
		}()
		return authority.Ask(ctx, req, verdict, "")
	}()
	if askErr != nil {
		return permissionPromptFailed(ctx, call.ID, askErr)
	}
	if selected != nil {
		*selected = decision
	}
	if !decision.Allowed {
		if decision.RefusalCause != "" {
			recordPermission(ctx, req, decision.RefusalCause, verdict.RuleKey, verdict.Revision)
			return refusalOf(call.ID, decision.RefusalCause, decision.Reason)
		}
		recordPermission(ctx, req, "ask_declined", verdict.RuleKey, verdict.Revision)
		// The operator's own reply is for the model, not the diagnostic record.
		result := refusalOf(call.ID, "permission_ask_declined", decision.Reason)
		result.Failure.Cause.Detail = "the operator did not allow the call; their answer goes only to the model"
		return result
	}
	return nil
}

func refusal(callID, reason string) *ToolResult {
	return refusalOf(callID, "permission_denied", reason)
}

func refusalOf(callID, typ, reason string) *ToolResult {
	result := refusedResult(callID, CodeToolPermissionDenied, typ, CodeToolPermissionDenied+": "+reason)
	return &result
}

// recordPermission puts a refused permission decision on the call's unit
// event (tool_unit.go); the refusal itself is the event's cause.
func recordPermission(ctx context.Context, req toolperm.Request, decision, rule string, revision any) {
	unit := diag.UnitFrom(ctx)
	unit.Set("permission_decision", decision)
	unit.Set("permission_subject", req.Subject())
	unit.Set("permission_scopes", strings.Join(req.Scopes, ","))
	unit.Set("permission_rule", rule)
	unit.Set("permission_takes_along", strings.Join(req.Reads, ","))
	unit.Set("permission_config_revision", fmt.Sprint(revision))
}

// permissionScopes turns the call's bounded resource into rule scopes.
func permissionScopes(resource Resource, roots []string) []string {
	var scopes []string
	switch resource.Kind {
	case "path":
		for _, raw := range []string{resource.Primary, resource.Secondary} {
			if path := scopePath(raw, roots); path != "" && (raw != "" || resource.Primary == "") {
				scopes = append(scopes, "path:"+path)
			}
		}
	case "process":
		// A command's target is the folder it runs in.
		if path := scopePath(resource.Secondary, roots); path != "" {
			scopes = append(scopes, "path:"+path)
		}
	case "url":
		if parsed, err := url.Parse(resource.Primary); err == nil && parsed.Scheme != "" && parsed.Host != "" {
			scopes = append(scopes, "origin:"+strings.ToLower(parsed.Scheme+"://"+parsed.Host))
		}
	case "mcp":
		if resource.Secondary != "" {
			scopes = append(scopes, "mcp_server:"+resource.Secondary)
		}
	case "database":
		if resource.Primary != "" {
			scopes = append(scopes, "palace_db:"+resource.Primary)
		}
	}
	return scopes
}

// scopePath resolves a path target the way the tier does (symlinks followed),
// so a rule on a folder cannot be sidestepped by a link into it. A target that
// cannot be resolved is matched lexically rather than skipped.
func scopePath(raw string, roots []string) string {
	if strings.TrimSpace(raw) == "" && len(roots) == 0 {
		return ""
	}
	if path, err := resolveResourcePath(raw, roots); err == nil {
		return path
	}
	if !filepath.IsAbs(raw) && len(roots) > 0 {
		raw = filepath.Join(roots[0], raw)
	}
	if abs, err := filepath.Abs(filepath.Clean(raw)); err == nil {
		return abs
	}
	return ""
}

// permissionPromptFailed is a permission prompt that ended without an answer.
// The handler never ran, so the effect is none: a Stop or deadline during the
// prompt is a call stopped before its handler, and any other failure is the
// host's (the prompt could not be raised or settled).
func permissionPromptFailed(ctx context.Context, callID string, err error) *ToolResult {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		var notStarted *NotStartedError
		if !errors.As(err, &notStarted) {
			err = &NotStartedError{Message: "the permission prompt was stopped before the tool ran: " + err.Error(), Cause: err}
		}
		result := errorToolResultFromError(callID, err)
		return &result
	}
	result := errorToolResultFromError(callID, err)
	result.Failure.Kind, result.Failure.Effect = FailureHost, seam.EffectNone
	return &result
}
