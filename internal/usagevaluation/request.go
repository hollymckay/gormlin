package usagevaluation

import (
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (e *Evaluator) requestFor(view seam.UsageAttemptView) (seam.PricingEstimateRequest, string, string) {
	if view.NoEffectQualified {
		return seam.PricingEstimateRequest{}, seam.UsageValuationNotApplicable, "provider_effect_not_observed"
	}
	meta := view.Attribution.Metadata
	if meta.VendorID == "" {
		return seam.PricingEstimateRequest{}, "unavailable", "exact_vendor_attribution_unavailable"
	}
	class := meta.IntendedClass
	kind, tier, tierBasis := "", "", ""
	ollama := pricingVendorFor(meta.VendorID) == "ollama"
	compat := meta.VendorID == seam.ProviderVendorOpenAICompat
	switch class {
	case "subscription":
		if ollama {
			kind, tier, tierBasis = seam.PricingEstimatedAPI, "standard", "ollama_published_usage_credit_rates"
		} else {
			kind, tier, tierBasis = seam.PricingAPIEquivalent, e.comparisonTier, "counterfactual_comparison_tier"
		}
	case "metered-api":
		kind = seam.PricingEstimatedAPI
		if ollama {
			tier, tierBasis = "standard", "ollama_published_usage_credit_rates"
			break
		}
		if compat {
			// An OpenAI-format host states no service tier; its account price
			// source (listing, operator or none) is the rate basis.
			tier, tierBasis = "standard", "account_price_source"
			break
		}
		observed := ""
		if view.LastObservation != nil {
			observed = view.LastObservation.ObservedServiceTier
		}
		if observed != "" {
			var ok bool
			tier, ok = seam.ObservedPricingServiceTierID(pricingVendorFor(meta.VendorID), observed)
			if !ok {
				return seam.PricingEstimateRequest{}, "unavailable", "provider_service_tier_unpriced"
			}
			tierBasis = "provider_observed_service_tier"
		} else if documentedDefaultStandard(view) {
			tier, tierBasis = "standard", "documented_default_service_tier"
		} else if view.HostEstimate != nil {
			// No tier was requested and the provider returned none: price the
			// estimate at the standard rate and say so. The project lead 2026-11-04 13:54:
			// "Standard should be the assumed tier when pricing a cancellation,
			// it'll estimate high instead of low which is fine."
			tier, tierBasis = "standard", "host_estimate_default_tier"
		} else {
			return seam.PricingEstimateRequest{}, "unavailable", "provider_service_tier_not_observed"
		}
	case "local":
		if !ollama {
			return seam.PricingEstimateRequest{}, seam.UsageValuationNotApplicable, "local_route_has_no_published_api_cost"
		}
		kind, tier, tierBasis = seam.PricingEstimatedAPI, "standard", "local_inference"
	default:
		return seam.PricingEstimateRequest{}, "unavailable", "intended_billing_class_unrecognized"
	}
	pricingVendorID, supported := seam.PricingSourceVendorID(meta.VendorID)
	if compat {
		pricingVendorID = seam.PricingVendorForCompatAccount(string(view.Attribution.SelectedBinding.AccountID))
	}
	if !supported {
		return seam.PricingEstimateRequest{}, "unavailable", "published_pricing_source_unavailable_for_provider_vendor"
	}
	request := seam.PricingEstimateRequest{AttemptID: view.Attribution.AttemptID, OperationID: view.Attribution.OperationID, VendorID: pricingVendorID,
		VendorModelID: view.Attribution.SelectedBinding.VendorModelID, Kind: kind, ServiceTier: tier,
		ServiceTierBasis: tierBasis, Counters: view.Counters, CacheWrite5mTokens: view.Counters.CacheWrite5mTokens,
		CacheWrite1hTokens: view.Counters.CacheWrite1hTokens, UsageCoverage: view.Coverage, BillingLaneID: meta.BillingLaneID, IntendedClass: class}
	attemptedAt := view.EffectAt
	if attemptedAt == nil {
		attemptedAt = view.DispatchedAt
	}
	if attemptedAt != nil {
		at := attemptedAt.UTC()
		request.AttemptedAt = &at
	}
	selected := view.Attribution.SelectedBinding
	request.RouteTypeID, request.RouteGeneration, request.ExecutionMode = selected.RouteTypeID, selected.RouteGeneration, selected.ExecutionMode
	if route := view.Attribution.SelectedRouteModel; route != nil {
		if selected.AccountID != "" && selected.AccountID != route.AccountID || selected.RouteInstanceID != "" && selected.RouteInstanceID != route.RouteInstanceID || selected.VendorModelID != "" && selected.VendorModelID != route.VendorModelID {
			return seam.PricingEstimateRequest{}, "unavailable", "accepted_route_attribution_disagrees"
		}
		if meta.BillingLaneID != "" && string(route.BillingLaneID) != meta.BillingLaneID {
			return seam.PricingEstimateRequest{}, "unavailable", "accepted_billing_lane_disagrees"
		}
		request.AccountID, request.RouteInstanceID, request.VendorModelID = route.AccountID, route.RouteInstanceID, route.VendorModelID
		request.RouteTypeID, request.RouteGeneration, request.ExecutionMode = route.RouteTypeID, route.RouteGeneration, route.ExecutionMode
		request.UsageModelObservationID = route.ObservationID
	} else {
		request.AccountID, request.RouteInstanceID = selected.AccountID, selected.RouteInstanceID
		if view.Attribution.ModelWindow != nil {
			request.UsageModelObservationID = view.Attribution.ModelWindow.ObservationID
		}
	}
	if request.AttemptID == "" || request.AccountID == "" || request.RouteInstanceID == "" || request.VendorModelID == "" {
		return seam.PricingEstimateRequest{}, "unavailable", "accepted_model_route_attribution_incomplete"
	}
	if ollama && class != "local" {
		cloud, basis := ollamaCloudExecution(string(request.RouteTypeID), request.VendorModelID, view.ObservedDestination)
		slog.Debug("usage valuation: ollama run place decided", "module", "usage", "attempt_id", request.AttemptID,
			"route_type", request.RouteTypeID, "observed_destination", view.ObservedDestination, "cloud", cloud, "basis", basis)
		if !cloud {
			// A local model run through the signed-in relay bills nothing, even on a subscription lane.
			request.IntendedClass, request.ServiceTierBasis = "local", "local_inference"
		}
	}
	request.GeneratedImages = generatedImages(view.LastObservation)
	request.SummedTurn = summedTurn(view.LastObservation)
	return request, "estimable", ""
}

// Claude Haiku 5.5 uses standard pricing on the first-party Messages endpoint:
// standard is the documented default, and this model is excluded from Priority
// Tier. The body builder omits speed and inference_geo, so this only qualifies
// the service tier; the published-price estimate remains distinct from invoice
// evidence and can differ from account-specific regional billing.
func documentedDefaultStandard(view seam.UsageAttemptView) bool {
	model, routeType := view.Attribution.SelectedBinding.VendorModelID, string(view.Attribution.SelectedBinding.RouteTypeID)
	if route := view.Attribution.SelectedRouteModel; route != nil {
		model, routeType = route.VendorModelID, string(route.RouteTypeID)
	}
	return pricingVendorFor(view.Attribution.Metadata.VendorID) == "anthropic" &&
		model == "claude-haiku-5-5" && routeType == "RT-ANTHROPIC-API-MESSAGES"
}

func pricingVendorFor(vendor string) string {
	if source, ok := seam.PricingSourceVendorID(vendor); ok {
		return source
	}
	return vendor
}
