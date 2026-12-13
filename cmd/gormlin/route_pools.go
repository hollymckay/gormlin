package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/modeldiscovery"
	"github.com/jeffpierce/gormlin/internal/routecost"
	"github.com/jeffpierce/gormlin/internal/routing"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/systemone"
)

// composeRoutePools opens the route-pool store over settings.json. The message
// authority resolves pool choices from it at send, and Admin edits it over the
// bridge; both read the same section, so an edit applies to the next message.
func composeRoutePools(d windowDeps, log *slog.Logger) *routing.Store {
	return routing.NewStore(d.homes.Settings, log)
}

// composeRoutingPools is the saved pools, Auto (which reads the chosen account
// route's model list from the same inventory the picker shows, places it with
// the project lead's tier map and picks by the operator's vendor preference), and the
// decision model on the operator's local Ollama at the one configured Ollama
// URL (MemoryEmbeddingOllamaURL, captured once per operation).
func composeRoutingPools(d windowDeps, w *windowStartup) *routing.Pools {
	inventory := autoRouteInventory{}
	if w.providers != nil {
		inventory.models = w.providers.ModelDiscovery
	}
	decider := systemone.Config{BaseURL: systemone.DefaultURL, Lifetime: w.ctx, Log: w.log, Endpoint: func(ctx context.Context) (systemone.Endpoint, error) {
		snapshot, err := d.configAuthority.Read(ctx)
		return systemone.Endpoint{URL: snapshot.Config.MemoryEmbeddingOllamaURL, Revision: snapshot.Revision, KeepAlive: snapshot.Config.RoutingDecisionKeepAlive}, err
	}}
	if d.flags.testDecisionDigest != "" {
		decider.Digest, decider.DigestSource = d.flags.testDecisionDigest, "launch_flag_test_only"
	}
	store := composeRoutePools(d, w.log)
	decision := systemone.New(decider)
	decision.Prime()
	auto := routing.NewAutoSource(inventory, nil, w.log)
	pools := routing.NewPools(store, auto, decision)
	pools.SetVendorOrderReader(func(ctx context.Context) (routing.VendorOrder, error) {
		snapshot, err := readRoutingSnapshot(ctx, d.configAuthority, w.log)
		if err != nil {
			return routing.VendorOrder{}, &routing.RefError{Cause: routing.AutoCauseRouteUnavailable, Message: "Auto is unavailable right now."}
		}
		saved, err := readRoutingVendorOrder(ctx, store, w.log)
		if err != nil {
			return routing.VendorOrder{}, &routing.RefError{Cause: "auto_vendor_preference_unavailable", Message: "Auto is unavailable right now."}
		}
		return routing.EffectiveVendorOrder(saved, snapshotDirectVendors(snapshot)), nil
	})
	pools.SetOperationCapture(func(ctx context.Context) (*routing.Pools, error) {
		snapshot, err := readRoutingSnapshot(ctx, d.configAuthority, w.log)
		if err != nil {
			w.log.Warn("routing: configuration unreadable", "receipt", true, "module", "routing", "cause_type", routingReadCause(err), "effect", "routing operation refused")
			return nil, &routing.RefError{Cause: routing.AutoCauseRouteUnavailable, Message: "Auto is unavailable right now."}
		}
		saved, err := readRoutingVendorOrder(ctx, store, w.log)
		if err != nil {
			w.log.Warn("routing: vendor preference unreadable", "receipt", true, "module", "routing", "effect", "routing operation refused", "cause_type", routingReadCause(err))
			return nil, &routing.RefError{Cause: "auto_vendor_preference_unavailable", Message: "Auto is unavailable right now."}
		}
		bound, err := decision.Bind(systemone.Endpoint{URL: snapshot.Config.MemoryEmbeddingOllamaURL, Revision: snapshot.Revision, KeepAlive: snapshot.Config.RoutingDecisionKeepAlive})
		var decider routing.Decider = bound
		if err != nil {
			decider = systemone.Unavailable(err)
		}
		held := inventory
		held.snapshot = snapshot
		order := routing.EffectiveVendorOrder(saved, snapshotDirectVendors(snapshot))
		return routing.NewPools(store, auto.Capture(held, order), decider), nil
	})
	return pools
}

// routeCostPools is the message authority's pool source with Auto's cost
// source: Auto then takes the cheapest model at or above the decided level
// for each message, by the usage log's prefix and cache state and the
// pricing catalog's rates (internal/routecost).
type routeCostPools struct {
	*routing.Pools
	*routecost.Estimator
}

func withRouteCosts(pools *routing.Pools, usage routecost.UsageReader, quote routecost.Quoter) *routeCostPools {
	return &routeCostPools{Pools: pools, Estimator: routecost.New(usage, quote)}
}

// snapshotDirectVendors preserves account ordering from the operation snapshot.
func snapshotDirectVendors(snapshot config.Snapshot) []string {
	if snapshot.Config.Providers == nil {
		return nil
	}
	var out []string
	for _, account := range snapshot.Config.Providers.Desired.Accounts {
		if account.Enabled {
			out = append(out, routing.DirectVendor(account.VendorID))
		}
	}
	return out
}

type autoRouteInventory struct {
	models   *modeldiscovery.Authority
	snapshot config.Snapshot
}

// AutoRoute qualifies the Auto choice's account, route, credential reference,
// payer and mode against the current configuration (the same check a model
// choice gets), names the maker a direct route serves, then reads the route's
// retained model list. It never contacts a provider: the Chat menu and the
// context meter read it on the drainer every page read shares.
func (r autoRouteInventory) AutoRoute(ctx context.Context, choice seam.RouteModelIntent) (routing.AutoRoute, error) {
	out, _, err := r.heldRoute(ctx, choice)
	return out, err
}

// ListRoute is AutoRoute for a send: with no list retained yet (just after
// start, or a listing still in flight) it joins or starts the same exact route
// listing the model picker runs.
func (r autoRouteInventory) ListRoute(ctx context.Context, choice seam.RouteModelIntent) (routing.AutoRoute, error) {
	out, listing, err := r.heldRoute(ctx, choice)
	if err != nil || out.Listed || listing == nil {
		return out, err
	}
	fresh, err := r.models.RefreshRoute(ctx, listing.revision, listing.coordinate)
	switch {
	case err != nil:
		out.Cause = "model_listing_failed:" + modeldiscovery.ListingFailureCause(err)
	case fresh.Outcome != modeldiscovery.Success:
		out.Cause = "model_listing_" + string(fresh.Outcome) + ":" + fresh.Cause
	default:
		out.Listed, out.Cause = true, ""
		out.ObservationID, out.Models = fresh.ID, fresh.Models
		out.Route.CredentialGeneration = fresh.CredentialGeneration
	}
	return out, nil
}

// routeListing is the exact route listing a send would join.
type routeListing struct {
	revision   uint64
	coordinate modeldiscovery.RouteCoordinate
}

func (r autoRouteInventory) heldRoute(ctx context.Context, choice seam.RouteModelIntent) (routing.AutoRoute, *routeListing, error) {
	snapshot := r.snapshot
	current, err := config.ResolveRouteModelIntent(snapshot, choice)
	if err != nil {
		return routing.AutoRoute{}, nil, &routing.InventoryError{Cause: "selected_route_unavailable", Message: "The selected account route is unavailable. " + err.Error(), Diagnostic: err.Error(), Err: err}
	}
	meta, err := config.RouteModelMetadata(snapshot.Config, current)
	if err != nil {
		return routing.AutoRoute{}, nil, &routing.InventoryError{Cause: "account_route_payer_or_mode_changed", Message: "The selected route no longer matches its account, payer or execution mode. " + err.Error(), Diagnostic: err.Error(), Err: err}
	}
	out := routing.AutoRoute{Route: current, Cause: "model_inventory_unavailable", Vendor: routing.DirectVendor(meta.VendorID)}
	if r.models == nil {
		return out, nil, nil
	}
	coordinate := modeldiscovery.RouteCoordinate{AccountID: current.AccountID, RouteInstanceID: current.RouteInstanceID,
		RouteTypeID: current.RouteTypeID, RouteGeneration: current.RouteGeneration, CredentialReference: current.CredentialReference}
	observed, err := r.models.ReadRoute(ctx, snapshot.Revision, coordinate)
	switch {
	case err != nil:
		out.Cause = "model_inventory_read_failed:" + modeldiscovery.ListingFailureCause(err)
	case observed.LastSuccess != nil:
		out.Listed, out.Cause = true, ""
		out.ObservationID, out.Models = observed.LastSuccess.ID, observed.LastSuccess.Models
		out.Route.CredentialGeneration = observed.LastSuccess.CredentialGeneration
	case observed.Refreshing:
		out.Cause = "model_listing_in_progress"
	default:
		out.Cause = "model_list_not_read"
	}
	return out, &routeListing{revision: snapshot.Revision, coordinate: coordinate}, nil
}

func readRoutingSnapshot(ctx context.Context, authority *config.Authority, log *slog.Logger) (config.Snapshot, error) {
	if authority == nil {
		return config.Snapshot{}, errors.New("routing configuration authority missing")
	}
	snapshot, err := authority.Read(ctx)
	if err == nil {
		return snapshot, nil
	}
	firstCause := routingReadCause(err)
	snapshot, retryErr := authority.Read(ctx)
	outcome, cause := "recovered", firstCause
	if retryErr != nil {
		outcome, cause = "unavailable", routingReadCause(retryErr)
	}
	log.Info("routing: configuration read retry", "receipt", true, "module", "routing", "attempt", 2,
		"initial_cause", firstCause, "outcome", outcome, "cause", cause)
	return snapshot, retryErr
}

func readRoutingVendorOrder(ctx context.Context, store *routing.Store, log *slog.Logger) ([]string, error) {
	order, err := store.SavedVendorOrder(ctx)
	if err == nil {
		return order, nil
	}
	firstCause := routingReadCause(err)
	order, retryErr := store.SavedVendorOrder(ctx)
	outcome, cause := "recovered", firstCause
	if retryErr != nil {
		outcome, cause = "unavailable", routingReadCause(retryErr)
	}
	log.Info("routing: vendor preference read retry", "receipt", true, "module", "routing", "attempt", 2,
		"initial_cause", firstCause, "outcome", outcome, "cause", cause)
	return order, retryErr
}

// Keep configuration's redacted cause, never a filesystem path or raw input.
func routingReadCause(err error) string {
	var typed seam.TypedError
	if errors.As(err, &typed) {
		return string(typed.Code) + ":" + typed.UnderlyingCause.Type + ": " + typed.Message
	}
	var typeMismatch *json.UnmarshalTypeError
	if errors.As(err, &typeMismatch) {
		return typeMismatch.Error()
	}
	var syntaxErr *json.SyntaxError
	if errors.As(err, &syntaxErr) {
		return syntaxErr.Error()
	}
	return fmt.Sprintf("configuration_read_failed (%T)", err)
}
