package toolperm

import (
	"context"
	"slices"
	"strings"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// CaptureOperatorGrant adds the live security rules and temporary grants to an
// accepted turn's grant. A settings save since the turn read its tier refuses
// nothing here (gormlin_bugs:836); every action is judged by the live rules
// anyway. Temporary grants remain bounded by this process's epoch.
func (a *Authority) CaptureOperatorGrant(g seam.OperatorGrantSnapshot) *seam.OperatorGrantSnapshot {
	security, _ := a.security()
	g.SecurityRules = slices.Clone(security.Permissions)
	g.ConversationGrantEpoch = a.grantEpoch
	a.mu.Lock()
	for _, live := range a.grants {
		if _, bound := a.boundGrants[live.ID]; bound {
			continue
		}
		if live.ConversationID == string(g.ConversationID) && agentMatches(live.Agent, string(g.StandingAgentID)) {
			g.ConversationGrants = append(g.ConversationGrants, seam.OperatorConversationGrant{ID: seam.OpaqueID(live.ID), Subject: live.Subject, Scope: live.Scope})
		}
	}
	a.mu.Unlock()
	return g.Clone()
}

func disabledOperatorGrant(v Verdict) Verdict {
	v.Outcome, v.Source, v.Reason = Deny, "operator_grant_revoked", "The operator permission for this action changed after the task started. No action was taken."
	return v
}

// EvaluateOperatorGrant intersects the original operator's accepted policy
// with live policy, for each scope of the call on its own. Caller still
// enforces the worker's own tier and rules.
func (a *Authority) EvaluateOperatorGrant(_ context.Context, g *seam.OperatorGrantSnapshot, req Request) Verdict {
	security, revision := a.security()
	return eachScope(req, func(one Request) Verdict {
		return a.evaluateOperatorScope(g, security.Permissions, revision, one)
	})
}

func (a *Authority) evaluateOperatorScope(g *seam.OperatorGrantSnapshot, rules []seam.PermissionRule, revision uint64, req Request) Verdict {
	out := Verdict{Outcome: Allow, Source: "operator_grant", Revision: revision, GrantSubject: req.Subject(), GrantScope: "*"}
	req.Agent, req.ConversationID = string(g.StandingAgentID), string(g.ConversationID)
	if g.ExecutionWorkspaceRoot != "" && g.WorkspaceRoot != "" {
		// Match the operator's project policies against the corresponding
		// paths when a trusted DAG owner gave the worker a dedicated checkout.
		req.Scopes = slices.Clone(req.Scopes)
		for i, scope := range req.Scopes {
			if path, ok := strings.CutPrefix(scope, "path:"); ok {
				req.Scopes[i] = "path:" + OperatorPath(g, path)
			}
		}
	}
	old, live := bestRule(g.SecurityRules, req), bestRule(rules, req)
	if old != nil && old.Level == seam.PermissionDeny {
		out.Outcome, out.Reason = Deny, "The operator’s permissions did not allow this action when the task started."
		out.RuleKey = "original: " + config.SecurityRuleKey(*old)
		return out
	}
	if live != nil && live.Level == seam.PermissionDeny {
		out.RuleKey = "live: " + config.SecurityRuleKey(*live)
		return disabledOperatorGrant(out)
	}
	if old != nil && old.Level == seam.PermissionAlwaysAllow &&
		(live == nil || live.Level != seam.PermissionAlwaysAllow || config.SecurityRuleKey(*live) != config.SecurityRuleKey(*old)) {
		out.RuleKey = "original: " + config.SecurityRuleKey(*old)
		return disabledOperatorGrant(out)
	}
	// An accepted temporary grant covers only its original scope. Historical
	// IDs alone are insufficient after restart: another grant can reuse them.
	had, has := false, false
	if old == nil || old.Level != seam.PermissionAlwaysAllow {
		a.mu.Lock()
		for _, saved := range g.ConversationGrants {
			if subjectRank(saved.Subject, req.Subjects) == 0 || !scopeMatches(saved.Scope, req) {
				continue
			}
			had = true
			if v, ok := a.grants[string(saved.ID)]; ok && g.ConversationGrantEpoch == a.grantEpoch &&
				v.ConversationID == req.ConversationID && v.Subject == saved.Subject && v.Scope == saved.Scope && agentMatches(v.Agent, req.Agent) {
				has = true
			}
		}
		a.mu.Unlock()
	}
	if had && !has {
		return disabledOperatorGrant(out)
	}
	if !has && ((old != nil && old.Level == seam.PermissionAsk) || (live != nil && live.Level == seam.PermissionAsk)) {
		out.Outcome, out.Reason = Ask, "The operator’s permissions require approval for this action."
		if old != nil {
			out.RuleKey = "original: " + config.SecurityRuleKey(*old)
		}
		if live != nil {
			out.RuleKey += "; live: " + config.SecurityRuleKey(*live)
		}
		for _, rule := range []*seam.PermissionRule{old, live} {
			if rule != nil && rule.Level == seam.PermissionAsk {
				out.askRules = append(out.askRules, config.SecurityRuleKey(*rule))
			}
		}
		out.issuerConversationScope = "*"
		if len(req.Scopes) > 0 {
			out.GrantScope = req.Scopes[0]
			if (old != nil && old.Level == seam.PermissionAsk && old.Scope != "*") ||
				(live != nil && live.Level == seam.PermissionAsk && live.Scope != "*") {
				out.issuerConversationScope = req.Scopes[0]
			}
		}
	}
	return out
}
