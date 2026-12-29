package bridge

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Usage is a bounded local usage query. It does not share the command lane
// or perform provider inspection; the deadline also bounds diagnostic-lane work.
func (r *Router) routeUsageSummary(env Envelope, deps Deps, log *slog.Logger) {
	var request seam.UsageSummaryRequest
	if err := json.Unmarshal(env.Payload, &request); err != nil {
		r.replyError(env, seam.CodeProtocolUnqualified, "malformed usage summary query", log)
		return
	}
	if deps.Usage == nil {
		r.replyUnwired(env, "usage authority is unavailable", log)
		return
	}
	ok, rejection := deps.Lanes.SubmitRequest(seam.LaneDiagnostic, env, func(ctx context.Context) {
		queryCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		started := time.Now()
		captured, coherent, err := captureUsageSummary(queryCtx, deps.Usage, request)
		reply := captured.Summary
		if err == nil {
			if live, ok := deps.Authority.(seam.UsageLiveReader); ok {
				projection, liveErr := live.ActiveUsage(queryCtx, request.Filter, request.SelectedBindingID)
				err = liveErr
				if liveErr == nil {
					reply.Live = projection
				}
			}
		}
		if err == nil {
			reply.ContextWindow = contextWindow(queryCtx, deps, request, reply.Live)
			reply.Billing = usageBilling(queryCtx, deps.Billing, reply, log)
			if reply.Totals.Attempts > 0 {
				if coherent {
					reply.WindowValuation, reply.WindowValuationReason = buildUsageWindowValuation(queryCtx, deps.Valuation, captured.Attempts)
				} else {
					reply.WindowValuationReason = "coherent_usage_capture_unavailable"
				}
			}
			if len(reply.UnavailableAttemptIDs) > 0 {
				reply.WindowValuationReason = "usage_request_unreadable"
				if w := reply.WindowValuation; w != nil {
					for _, t := range []*seam.UsageValuationTotal{w.EstimatedAPICost, w.APIEquivalent} {
						if t != nil && t.Coverage == "complete" {
							t.Coverage = "partial"
							t.Amount = nil
						}
					}
				}
			}
			if len(reply.Attempts) > 0 {
				if coherent {
					var valueErr error
					reply.Valuation, reply.ValuationReason, valueErr = valueShownUsage(queryCtx, deps.Valuation, reply.Attempts)
					if valueErr != nil {
						log.Warn("shown usage attempt valuation unavailable", "module", "pricing", "cause", valueErr)
					}
				} else {
					reply.ValuationReason = "coherent_usage_capture_unavailable"
				}
			}
			if plans, ok := deps.ProviderAdmin.(seam.ProviderPlanCreditReader); ok {
				accounts, plansErr := plans.ReadProviderPlanCreditAccounts(queryCtx)
				if plansErr != nil {
					reply.PlanCreditReason = "plan_credit_configuration_unavailable"
				} else {
					reply.PlanCredits = projectPlanCredits(queryCtx, deps.Usage, deps.Valuation, accounts, time.Now())
				}
			} else {
				reply.PlanCreditReason = "plan_credit_configuration_unavailable"
			}
		}
		if err != nil {
			log.Warn("usage query failed", "error", err.Error(), "duration_ms", time.Since(started).Milliseconds())
			r.replyTypedError(env, err, seam.CodeRouteUnavailable, err.Error(), log)
			return
		}
		var targetRoute, targetObservation, targetModel string
		var targetUnverified, targetComplete bool
		if choice := request.SelectedRouteModel; choice != nil {
			targetRoute, targetObservation, targetModel = string(choice.RouteInstanceID), string(choice.ObservationID), choice.VendorModelID
			targetUnverified, targetComplete = choice.ExplicitUnverified, choice.Complete()
		}
		logUsageReply(log, started, "revision", reply.Revision, "window_start", reply.WindowStart,
			"coherent_capture", coherent, "window_valuation_reason", reply.WindowValuationReason, "shown_valuation_reason", reply.ValuationReason,
			"window_end", reply.WindowEnd, "attempts", reply.Totals.Attempts,
			"detail_rows", len(reply.Attempts), "duration_ms", time.Since(started).Milliseconds(),
			"calendar_date", reply.CalendarDate, "calendar_timezone", reply.CalendarTimezone,
			"selected_binding_id", request.SelectedBindingID, "live_scope", reply.Live.Scope,
			"active_sessions", usageCountForLog(reply.Live.ActiveSessions),
			"active_operations", usageCountForLog(reply.Live.ActiveOperations), "live_as_of", reply.Live.AsOf,
			"context_status", reply.ContextWindow.Status, "context_reason", reply.ContextWindow.Reason,
			"context_target_route_id", targetRoute, "context_target_inventory_id", targetObservation,
			"context_target_model_id", targetModel, "context_target_explicit_unverified", targetUnverified,
			"context_target_complete", targetComplete,
			"context_attempt_id", reply.ContextWindow.AttemptID, "context_inventory_id", reply.ContextWindow.ObservationID,
			"context_newer_attempt_id", reply.ContextWindow.NewerAttemptID,
			"context_newer_admitted_at", reply.ContextWindow.NewerAdmittedAt,
			"context_request_inventory_id", reply.ContextWindow.RequestObservationID,
			"context_model_id", reply.ContextWindow.ModelID,
			"context_input_tokens", usageTokensForLog(reply.ContextWindow.InputTokens),
			"context_window_tokens", usageTokensForLog(reply.ContextWindow.WindowTokens),
			"context_configured_window_tokens", usageTokensForLog(reply.ContextWindow.ConfiguredWindowTokens),
			"context_usable_tokens", usageTokensForLog(reply.ContextWindow.UsableTokens),
			"context_reserve_tokens", usageTokensForLog(reply.ContextWindow.ReserveTokens),
			"context_window_source", reply.ContextWindow.WindowSource,
			"context_window_source_reason", reply.ContextWindow.WindowSourceReason,
			"context_window_source_vendor", reply.ContextWindow.WindowSourceVendor,
			"context_window_source_derived", reply.ContextWindow.WindowSourceDerived,
			"context_window_capped", reply.ContextWindow.WindowCapped,
			"context_window_model_limit_tokens", usageTokensForLog(reply.ContextWindow.WindowModelLimitTokens),
			"context_window_price_tier_tokens", usageTokensForLog(reply.ContextWindow.WindowPriceTierTokens),
			"context_window_long_context_opt_in", reply.ContextWindow.WindowLongContextOptIn,
			"context_window_choice", reply.ContextWindow.WindowChoice,
			"context_window_full_source", reply.ContextWindow.WindowFullSource,
			"context_budget_source", reply.ContextWindow.BudgetSource,
			"context_budget_reason", reply.ContextWindow.BudgetReason,
			"context_budget_config_revision", reply.ContextWindow.BudgetConfigRevision,
			"context_budget_standing_agent_id", reply.ContextWindow.BudgetStandingAgentID,
			"context_budget_operation_id", reply.ContextWindow.BudgetOperationID,
			"context_measurement_source", reply.ContextWindow.MeasurementSource)
		if scope := reply.ContextWindow.WindowScope; scope != nil {
			log.Debug("usage query context window rule", "module", string(seam.ModuleUsage), "operation_id", env.CorrelationID,
				"rule", scope.Rule, "pool_id", scope.PoolID, "pool", scope.PoolName, "members", scope.Members,
				"admissible", scope.Admissible, "member_model_id", scope.ModelID, "member_window_tokens", scope.WindowTokens,
				"reason", scope.Reason, "context_status", reply.ContextWindow.Status, "context_reason", reply.ContextWindow.Reason,
				"context_measurement_source", reply.ContextWindow.MeasurementSource, "context_model_id", reply.ContextWindow.ModelID)
		}
		if log.Enabled(queryCtx, slog.LevelDebug) {
			for _, credit := range reply.PlanCredits {
				log.Debug("usage.plan_credit.period", "module", "pricing", "operation_id", env.CorrelationID,
					"account_id", credit.AccountID, "period_start", credit.PlanCredit.PeriodStart,
					"period_end", credit.PlanCredit.PeriodEnd, "estimated_spend", credit.PlanCredit.EstimatedSpend,
					"credit", credit.PlanCredit.CreditAmount, "attempt_count", credit.PlanCredit.AttemptCount)
			}
		}
		kind, payload := OutboundWire(KindReply, SchemaUsageSummary, env.CorrelationID, reply)
		r.post(kind, payload, env.CorrelationID)
	})
	if !ok {
		r.replyRejection(env, rejection, log)
	}
}

func usageTokensForLog(value *int64) any {
	if value == nil {
		return "unobserved"
	}
	return *value
}

func usageCountForLog(value *int) any {
	if value == nil {
		return "unobserved"
	}
	return *value
}
