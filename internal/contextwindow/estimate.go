package contextwindow

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// estimateLookback bounds how many recent attempts are searched for a
// complete input count when the latest attempt cannot be measured exactly.
const estimateLookback = seam.ContextEstimateLookback

// estimateAcrossModels turns three specific gaps into a labelled estimate:
// the latest attempt used a different route/model, reported no complete input
// count, or is still running with no earlier request on this target measured.
// Occupancy is the newest complete request_cumulative input count
// in the conversation (any model); the window is the TARGET model's window
// from the shared resolution order, or the planned/observed window retained by the latest attempt on that
// route model. Anything else stays
// the original unmeasured reading.
func estimateAcrossModels(ctx context.Context, reader seam.UsageContextReader, inventory Inventory,
	target Target, unmeasured seam.ContextWindowMeasurement, latest *seam.UsageAttemptView) seam.ContextWindowMeasurement {
	reason := ""
	switch unmeasured.Reason {
	case "selected_route_model_mismatch", "selected_binding_mismatch":
		reason = "cross_model_estimate"
	case "request_usage_unavailable":
		reason = "previous_request_estimate"
	case "request_in_progress":
		reason = "in_progress_estimate"
	default:
		return unmeasured
	}
	recent, ok := reader.(seam.UsageRecentContextReader)
	// An unverified or incomplete target is estimated like any other: its window
	// comes from the shared order under selectedModelWindow's named reason.
	if !ok || (target.RouteModel == nil && target.Binding == nil) {
		return unmeasured
	}
	views, err := recent.RecentConversationAttempts(ctx, target.ConversationID, estimateLookback)
	if err != nil {
		return unmeasured
	}
	reportedEvidence := latestReportedWindowEvidence(target, latest, views)
	reported := reportedEvidence.window
	for i := range views {
		view := &views[i]
		obs := view.LastObservation
		if view.Attribution.ConversationID != target.ConversationID || obs == nil || obs.Scope != "request_cumulative" ||
			!obs.Complete || obs.Counters.InputTokens == nil || *obs.Counters.InputTokens < 0 || obs.ObservedAt.IsZero() {
			continue
		}
		var routeType seam.OpaqueID
		var modelID string
		if target.RouteModel != nil {
			routeType, modelID = target.RouteModel.RouteTypeID, target.RouteModel.VendorModelID
		} else {
			routeType, modelID = target.Binding.RouteTypeID, target.Binding.VendorModelID
		}
		var inventoryLimit int64
		var observationID seam.OpaqueID
		var evidence *seam.UsageModelWindow
		missing := "binding_window_not_measured"
		if target.RouteModel != nil {
			evidence, missing = selectedModelWindow(ctx, inventory, *target.RouteModel)
		} else {
			inventoryLimit, observationID, missing = bindingInventoryLimit(ctx, inventory, *target.Binding, seam.UsageAttribution{})
		}
		if evidence != nil && missing == "" {
			inventoryLimit, observationID = evidence.InputTokenLimit, evidence.ObservationID
		}
		a, used, observed := view.Attribution, *obs.Counters.InputTokens, obs.ObservedAt
		window := budgetWindow(routeType, modelID, inventoryLimit,
			seam.ContextWindowSourceRouteInventory, missing, a)
		if reported > 0 {
			window = budgetWindow(routeType, modelID, reported,
				reportedEvidence.source, string(reportedEvidence.typed.ObservationReason), a)
			window = applyRequestWindowEvidence(window, reportedEvidence)
			if window.ModelLimit == 0 && inventoryLimit > 0 {
				window.ModelLimit = inventoryLimit
			}
		}
		usable, reserve := attemptBudget(a, window.Tokens)
		m := seam.ContextWindowMeasurement{Status: "estimated", Reason: reason,
			MeasurementSource: seam.ContextMeasurementConversationEstimate, ConversationID: target.ConversationID,
			InputTokens: &used, ConfiguredWindowTokens: a.ContextWindowTokens,
			UsableTokens: usable, ReserveTokens: &reserve, AttemptID: a.AttemptID,
			ModelID: modelID, ObservedAt: &observed}
		if window.Source == seam.ContextWindowSourceRouteInventory {
			m.ObservationID = observationID
			if evidence != nil {
				m.WindowObservedAt = evidence.ObservedAt
			}
		}
		m.WindowEvidence = reportedEvidence.typed
		if reported > 0 {
			m.WindowAttemptID, m.WindowObservedAt = reportedEvidence.attemptID, reportedEvidence.observed
		}
		window.Apply(&m)
		return m
	}
	return unmeasured
}
