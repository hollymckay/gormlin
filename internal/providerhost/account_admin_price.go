package providerhost

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/modeldiscovery"
	"github.com/jeffpierce/gormlin/internal/provider/compatdialect"
	"github.com/jeffpierce/gormlin/internal/providerconfig"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// validateAccountPriceFields admits the price fields exactly on set_price: a
// known price source, and the two typed prices exactly when it is operator.
// The decimal shape is checked by the settings validation itself.
func validateAccountPriceFields(request seam.ProviderAccountUpdate, secretLength int) error {
	typed := request.OperatorInputPerMillion != "" || request.OperatorOutputPerMillion != ""
	if request.Action != seam.ProviderAccountSetPrice {
		if request.PriceSource != "" || typed {
			return accountError(seam.CodeProtocolUnqualified, "account_request_invalid")
		}
		return nil
	}
	operator := request.PriceSource == seam.CompatPriceOperator
	if request.Model != "" {
		// One row of the typed table: operator sets it, unpriced removes it.
		// "*" is the account-wide row.
		if secretLength != 0 || (request.PriceSource != seam.CompatPriceOperator && request.PriceSource != seam.CompatPriceUnpriced) ||
			typed != operator || (operator && (request.OperatorInputPerMillion == "" || request.OperatorOutputPerMillion == "")) ||
			(request.Model != seam.CompatEveryModel && providerconfig.ValidCompatPriceModel(request.Model) != nil) {
			return accountError(seam.CodeProtocolUnqualified, "account_request_invalid")
		}
		return nil
	}
	if secretLength != 0 || !compatdialect.ValidPriceSource(string(request.PriceSource)) ||
		typed != operator || (operator && (request.OperatorInputPerMillion == "" || request.OperatorOutputPerMillion == "")) {
		return accountError(seam.CodeProtocolUnqualified, "account_request_invalid")
	}
	return nil
}

// planSetPrice changes the price of the account's one OpenAI-compatible route
// and nothing else: its price source and typed price. A changed price is a new
// save, so the price rule applies (providerconfig ValidateForSave). The changed
// settings give the route a new generation, prepared with the new price, so the
// next request runs on it; settle publishes the new rates to pricing as the
// change commits, not at some later model listing.
func (a *AccountAdmin) planSetPrice(ctx context.Context, snapshot config.Snapshot, state config.ProviderState, request seam.ProviderAccountUpdate, endpoint seam.SurfaceEndpoint) (accountUpdatePlan, error) {
	var plan accountUpdatePlan
	index := -1
	for i, route := range state.Desired.Routes {
		if route.AccountID != request.AccountID || route.TypeID != providerconfig.RouteTypeOpenAICompatHTTP {
			continue
		}
		if index >= 0 {
			return plan, accountError(seam.CodeConfigConflict, "account_price_route_ambiguous")
		}
		index = i
	}
	if index < 0 {
		return plan, accountError(seam.CodeConfigConflict, "account_price_not_settable")
	}
	route := state.Desired.Routes[index]
	before, err := providerconfig.DecodeCompatSettings(route.Settings)
	if err != nil {
		return plan, accountError(seam.CodeConfigInvalid, "account_price_settings_invalid")
	}
	raw, after, err := patchCompatPrice(route.Settings, request)
	if errors.Is(err, providerconfig.ErrCompatPriceRequired) {
		return plan, accountErrorMessage(seam.CodeProtocolUnqualified, providerconfig.CompatPriceRequiredCause, providerconfig.CompatPriceRequiredMessage)
	} else if err != nil {
		return plan, accountError(seam.CodeProtocolUnqualified, "account_price_invalid")
	}
	models := a.knownCompatModels(ctx, snapshot.Revision, state, route)
	state.Desired.Routes[index].Settings = raw
	snapshot.Config.Providers = &state
	command, err := buildNormalizedCommand(ctx, snapshot, a.resources.Credentials, request.CommandID, "gui", &endpoint)
	if err != nil {
		return plan, a.candidateInvalid(request, state, err)
	}
	plan.command = command
	plan.settle = func() { a.settlePrice(context.WithoutCancel(ctx), request, route, before, after, models) }
	return plan, nil
}

// patchCompatPrice rewrites only the price fields of a route's saved settings
// and checks the result as a new save.
func patchCompatPrice(saved json.RawMessage, request seam.ProviderAccountUpdate) (json.RawMessage, providerconfig.CompatSettings, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(saved, &fields); err != nil {
		return nil, providerconfig.CompatSettings{}, err
	}
	if request.Model != "" {
		if err := patchCompatPriceRow(fields, request); err != nil {
			return nil, providerconfig.CompatSettings{}, err
		}
	} else {
		fields["price_source"], _ = json.Marshal(string(request.PriceSource))
		delete(fields, "operator_price")
		if request.PriceSource != seam.CompatPriceOperator {
			delete(fields, "model_prices")
		} else {
			fields["operator_price"], _ = json.Marshal(providerconfig.OperatorPrice{InputPerMillion: request.OperatorInputPerMillion, OutputPerMillion: request.OperatorOutputPerMillion})
		}
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return nil, providerconfig.CompatSettings{}, err
	}
	settings, err := providerconfig.DecodeCompatSettings(raw)
	if err != nil {
		return nil, settings, err
	}
	return raw, settings, settings.ValidateForSave()
}

// settlePrice publishes the account's rates under the new price as the change
// commits, and writes its receipt (never the URL). A typed price, or none, is
// stated by the settings alone and already published by the new route
// generation's preparation; publishing it here too keeps the order of a fast
// second change. A host price list is read again on the new generation, whose
// listing publishes the host's own prices.
func (a *AccountAdmin) settlePrice(ctx context.Context, request seam.ProviderAccountUpdate, route providerconfig.Route,
	before, after providerconfig.CompatSettings, models []seam.ProviderModel) {
	source, priced := "", 0
	if a.resources.CompatRates != nil {
		source, priced = a.resources.CompatRates.publish(request.AccountID, after, models)
	}
	listing := "not_needed"
	if after.PriceSource == compatdialect.PriceListing {
		ctx, cancel := context.WithTimeout(ctx, CompatPriceListTimeout)
		listing = a.resources.ReadCompatPriceList(ctx, request.AccountID)
		cancel()
	}
	a.log.Info("openai-compat account price set", "module", "providerhost", "receipt", true, "command_id", request.CommandID,
		"account_id", request.AccountID, "route_instance_id", route.ID, "host_class", providerconfig.CompatHostClass(after.BaseURL),
		"previous_price_source", before.PriceSource, "price_source", after.PriceSource, "rate_source", source,
		"priced_models", priced, "price_listing", listing)
}

// knownCompatModels is every model a request to the route can name before its
// next listing: the last listing read for its current generation, and its bound models.
func (a *AccountAdmin) knownCompatModels(ctx context.Context, revision uint64, state config.ProviderState, route providerconfig.Route) []seam.ProviderModel {
	var models []seam.ProviderModel
	seen := map[string]bool{}
	if a.resources.ModelDiscovery != nil {
		if generation := state.RouteGenerations[route.ID]; generation > 0 {
			read, err := a.resources.ModelDiscovery.ReadRoute(ctx, revision, modeldiscovery.RouteCoordinate{AccountID: seam.OpaqueID(route.AccountID),
				RouteInstanceID: seam.OpaqueID(route.ID), RouteTypeID: seam.OpaqueID(route.TypeID), RouteGeneration: generation,
				CredentialReference: seam.CredentialReferenceID(route.CredentialID)})
			if err == nil && read.LastSuccess != nil {
				for _, model := range read.LastSuccess.Models {
					seen[model.ID] = true
					models = append(models, model)
				}
			}
		}
	}
	for _, binding := range state.Desired.Bindings {
		if binding.RouteID == route.ID && !seen[binding.VendorModelID] {
			seen[binding.VendorModelID] = true
			models = append(models, seam.ProviderModel{ID: binding.VendorModelID})
		}
	}
	return models
}

// patchCompatPriceRow sets (operator) or removes (unpriced) one row of the
// typed price table: request.Model, or the account-wide row for "*". The
// account's price source becomes operator while any row remains, and
// unpriced when the last row is removed; the price rule then decides whether
// that save is allowed.
func patchCompatPriceRow(fields map[string]json.RawMessage, request seam.ProviderAccountUpdate) error {
	var rows map[string]providerconfig.OperatorPrice
	if raw, ok := fields["model_prices"]; ok {
		if err := json.Unmarshal(raw, &rows); err != nil {
			return err
		}
	}
	if rows == nil {
		rows = map[string]providerconfig.OperatorPrice{}
	}
	var source string
	if raw, ok := fields["price_source"]; ok {
		if err := json.Unmarshal(raw, &source); err != nil {
			return err
		}
	}
	if source != compatdialect.PriceOperator {
		delete(fields, "operator_price")
		rows = map[string]providerconfig.OperatorPrice{}
	}
	price := providerconfig.OperatorPrice{InputPerMillion: request.OperatorInputPerMillion, OutputPerMillion: request.OperatorOutputPerMillion}
	set := request.PriceSource == seam.CompatPriceOperator
	switch {
	case request.Model == seam.CompatEveryModel && set:
		fields["operator_price"], _ = json.Marshal(price)
	case request.Model == seam.CompatEveryModel:
		delete(fields, "operator_price")
	case set:
		rows[request.Model] = price
	default:
		delete(rows, request.Model)
	}
	delete(fields, "model_prices")
	if len(rows) > 0 {
		fields["model_prices"], _ = json.Marshal(rows)
	}
	source = compatdialect.PriceOperator
	if _, has := fields["operator_price"]; !has && len(rows) == 0 {
		source = compatdialect.PriceUnpriced
	}
	fields["price_source"], _ = json.Marshal(source)
	return nil
}
