package contextwindow

import (
	"context"
	"time"

	"github.com/jeffpierce/gormlin/internal/modeldiscovery"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type Inventory interface {
	Read(context.Context, seam.BindingCoordinate) (modeldiscovery.Snapshot, error)
}

type Target = seam.ContextWindowTarget

// Unavailable is a measurement that could not be made: no usage source, no
// observed request or evidence that does not match the target. Reason names it.
func Unavailable(conversationID seam.OpaqueID, reason string) seam.ContextWindowMeasurement {
	return seam.ContextWindowMeasurement{Status: seam.ContextStatusUnavailable, Reason: reason, ConversationID: conversationID}
}

// Failed is a measurement whose usage read returned an error.
func Failed(conversationID seam.OpaqueID, reason string) seam.ContextWindowMeasurement {
	return seam.ContextWindowMeasurement{Status: seam.ContextStatusFailed, Reason: reason, ConversationID: conversationID}
}

// Pending is a measurement whose request is still in flight.
func Pending(conversationID seam.OpaqueID, reason string) seam.ContextWindowMeasurement {
	return seam.ContextWindowMeasurement{Status: seam.ContextStatusPending, Reason: reason, ConversationID: conversationID}
}

// Measure joins provider usage with the shared window resolution order. Both
// the Chat meter and next-turn keyframe consume this read. A missing provider
// limit never leaves the context unmeasured: the window falls through vendor docs,
// the operator's setting and Gormlin's default, and says which it used.
func Measure(ctx context.Context, reader seam.UsageContextReader, inventory Inventory, target Target) seam.ContextWindowMeasurement {
	unavailable := func(reason string) seam.ContextWindowMeasurement { return Unavailable(target.ConversationID, reason) }
	if target.ConversationID == "" {
		return unavailable("conversation_not_selected")
	}
	if target.RouteModel != nil && target.RouteModel.IsPool() {
		// A pool or Auto choice names no model: its caller measures the member
		// the window rule picks (SmallestMemberWindow), never the reference.
		return unavailable("pool_choice_not_resolved_to_member")
	}
	if reader == nil {
		return unavailable("usage_reader_unavailable")
	}
	view, err := reader.LatestConversationAttempt(ctx, target.ConversationID)
	if err != nil {
		return failedAttempt(target.ConversationID, "usage_read_failed", err)
	}
	if view == nil {
		return unavailable("no_request_observed")
	}
	measurement := measureAttempt(ctx, reader, inventory, target, view)
	if view.FinishedAt == nil && measurement.Status != "observed" {
		pending := retainPendingMeasurement(ctx, reader, inventory, target, view)
		if pending.Status != seam.ContextStatusPending || pending.Reason != "request_in_progress" {
			return retainLatestRequestWindow(pending, measurement, view.Attribution)
		}
		// No earlier request on this target measured (e.g. the model was just
		// switched): estimate from the conversation's latest complete count.
		estimate := estimateAcrossModels(ctx, reader, inventory, target, pending, view)
		if estimate.Status == "estimated" {
			admitted := view.Attribution.AdmittedAt
			estimate.NewerAttemptID, estimate.NewerAdmittedAt = view.Attribution.AttemptID, &admitted
		}
		return retainLatestRequestWindow(estimate, measurement, view.Attribution)
	}
	if !measurement.HasUsage() {
		return estimateAcrossModels(ctx, reader, inventory, target, measurement, view)
	}
	return measurement
}

func measureAttempt(ctx context.Context, reader seam.UsageContextReader, inventory Inventory,
	target Target, view *seam.UsageAttemptView) seam.ContextWindowMeasurement {
	unavailable := func(reason string) seam.ContextWindowMeasurement { return Unavailable(target.ConversationID, reason) }
	a := view.Attribution
	if a.ConversationID != target.ConversationID {
		return unavailable("conversation_mismatch")
	}
	if view.LastObservation != nil && view.LastObservation.Scope == "thread_cumulative" {
		return measureNativeTurn(view, target)
	}
	hasInput := view.LastObservation != nil && view.LastObservation.Scope == "request_cumulative" &&
		view.LastObservation.Counters.InputTokens != nil && *view.LastObservation.Counters.InputTokens >= 0 && view.LastObservation.Complete
	// A missing input count is named before a model mismatch: the estimate that
	// follows comes from an earlier counted request, which may be this target's
	// own model, so it must not be labelled as another model's count.
	mismatch := func(reason string) seam.ContextWindowMeasurement {
		if !hasInput {
			reason = "request_usage_unavailable"
		}
		return unavailable(reason)
	}
	var inventoryLimit int64
	var observationID, routeType, windowAttemptID seam.OpaqueID
	var modelID, missing string
	var windowObservedAt *time.Time
	historical := false
	if target.RouteModel != nil {
		choice := target.RouteModel
		// Mismatch means the request ran on another account, route, payer, model
		// or mode. An unverified or incomplete choice that names this request's
		// model is measured; only its window source differs (selectedModelWindow).
		if a.SelectedRouteModel == nil || a.SelectedBinding.ModelBindingID != "" ||
			!sameRequestModel(a.SelectedRouteModel.RouteModelIntent, *choice) {
			return mismatch("selected_route_model_mismatch")
		}
		modelID, routeType = choice.VendorModelID, choice.RouteTypeID
		evidence, reason := resolveModelWindow(ctx, reader, inventory, view, *choice)
		if reason == "" {
			inventoryLimit, observationID = evidence.window.InputTokenLimit, evidence.window.ObservationID
			windowAttemptID, windowObservedAt = evidence.attemptID, evidence.observed
		}
		missing = reason
		historical = a.SelectedRouteModel.RouteModelIntent != *choice ||
			(observationID != "" && observationID != choice.ObservationID) ||
			(windowAttemptID != "" && windowAttemptID != a.AttemptID)
	} else {
		if target.Binding == nil || target.Binding.ModelBindingID == "" ||
			a.SelectedBinding != *target.Binding || a.SelectedRouteModel != nil {
			return mismatch("selected_binding_mismatch")
		}
		modelID, routeType = target.Binding.VendorModelID, target.Binding.RouteTypeID
		inventoryLimit, observationID, missing = bindingInventoryLimit(ctx, inventory, *target.Binding, a)
	}
	window := budgetWindow(routeType, modelID, inventoryLimit, seam.ContextWindowSourceRouteInventory,
		missing, a)
	reportedEvidence := requestWindowFacts(view.LastObservation)
	reported := reportedEvidence.window
	if reported > 0 {
		// The request's own window outranks the inventory's model limit.
		window = budgetWindow(routeType, modelID, reported, reportedEvidence.source,
			string(reportedEvidence.typed.ObservationReason), a)
		window = applyRequestWindowEvidence(window, reportedEvidence)
		if window.ModelLimit == 0 && inventoryLimit > 0 {
			window.ModelLimit = inventoryLimit
		}
	}
	if window.Source != seam.ContextWindowSourceRouteInventory {
		observationID, windowAttemptID, windowObservedAt = "", "", nil
	}
	if reported > 0 {
		windowAttemptID, windowObservedAt = a.AttemptID, reportedEvidence.observed
	}
	var observed time.Time
	if view.LastObservation != nil {
		observed = view.LastObservation.ObservedAt
	}
	if hasInput && observed.IsZero() {
		return unavailable("observation_time_unavailable")
	}
	// Input above the window is still an observation: that source's limit was
	// too generous, and automatic compaction must see the over-full context.
	var used *int64
	if hasInput {
		n := *view.LastObservation.Counters.InputTokens
		used = &n
	}
	usable, reserve := attemptBudget(a, window.Tokens)
	reason := "last_provider_request"
	if historical {
		reason = "last_provider_request_historical"
	}
	if reportedEvidence.source == seam.ContextWindowSourcePlannedRequest {
		reason = "last_provider_request_planned_window"
	} else if reported > 0 {
		reason = "last_provider_request_reported_window"
	} else if windowAttemptID != "" && windowAttemptID != a.AttemptID {
		reason = "last_provider_request_retained_window"
	} else if target.RouteModel != nil && windowAttemptID == "" && window.Source == seam.ContextWindowSourceRouteInventory {
		reason = "last_provider_request_inventory_window"
	}
	m := seam.ContextWindowMeasurement{Status: "observed", Reason: reason,
		MeasurementSource: seam.ContextMeasurementRouteInventory,
		ConversationID:    target.ConversationID,
		SelectedBindingID: a.SelectedBinding.ModelBindingID,
		InputTokens:       used, ConfiguredWindowTokens: a.ContextWindowTokens, UsableTokens: usable, ReserveTokens: &reserve, AttemptID: a.AttemptID,
		ObservationID: observationID, RequestObservationID: requestObservationID(a),
		WindowAttemptID: windowAttemptID, WindowObservedAt: windowObservedAt,
		ModelID: modelID, ObservedAt: &observed}
	m.WindowEvidence = reportedEvidence.typed
	window.Apply(&m)
	if !hasInput {
		m.Status, m.Reason, m.MeasurementSource = seam.ContextStatusUnavailable, "request_usage_unavailable", ""
		m.AttemptID, m.ObservedAt = "", nil
	}
	return m
}

// sameRequestModel is the meter's selection identity: the account, route,
// payer, model and mode a request ran on. Whether a listing confirmed the model
// ID (ExplicitUnverified) decides where the window comes from, never whose
// context was measured.
func sameRequestModel(request, selected seam.RouteModelIntent) bool {
	request.ExplicitUnverified, selected.ExplicitUnverified = false, false
	return seam.SameRouteModelSelection(request, selected)
}

func requestObservationID(a seam.UsageAttribution) seam.OpaqueID {
	if a.SelectedRouteModel != nil {
		return a.SelectedRouteModel.ObservationID
	}
	return ""
}

func modelInputLimit(models []seam.ProviderModel, id string) *int64 {
	for _, model := range models {
		if model.ID == id {
			return model.InputTokenLimit
		}
	}
	return nil
}

func failedAttempt(conversation seam.OpaqueID, reason string, err error) seam.ContextWindowMeasurement {
	m := Failed(conversation, reason)
	if gap, ok := err.(interface{ UnavailableAttemptID() seam.OpaqueID }); ok {
		m.AttemptID = gap.UnavailableAttemptID()
	}
	return m
}
