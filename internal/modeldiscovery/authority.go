package modeldiscovery

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/jeffpierce/gormlin/internal/providerruntime"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Refresh lists the models of one exact binding. It runs on the provider
// runtime's active revision, which the observation records; the page no longer
// names a revision (the lease never compared it).
func (a *Authority) Refresh(ctx context.Context, expectedBinding seam.BindingCoordinate) (Observation, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if a == nil || a.homes == nil || a.runtime == nil {
		return Observation{}, &Error{Cause: "authority_unavailable"}
	}
	if !validBinding(expectedBinding) {
		return Observation{}, &Error{Cause: "invalid_binding"}
	}
	id, err := a.admit(expectedBinding)
	if err != nil {
		return Observation{}, err
	}
	defer a.release(expectedBinding.RouteInstanceID)
	requestCtx, cancel := context.WithTimeout(ctx, RefreshTimeout)
	defer cancel()
	diagnostic := a.runtime.Diagnostics()
	revision := diagnostic.ActiveRevision
	o := Observation{ID: id, StartedAt: time.Now().UTC(), ConfigurationRevision: revision,
		Binding: expectedBinding, Outcome: Unavailable, Cause: "refresh_interrupted"}
	// Diagnostic metadata supplies a scope for a rejected acquisition; it never
	// supplies a credential or permits provider contact.
	for _, b := range diagnostic.Bindings {
		if b.Binding == expectedBinding {
			setCredential(&o, b)
			break
		}
	}
	lease, acquireErr := a.runtime.Acquire(requestCtx, revision, expectedBinding.ModelBindingID, expectedBinding.ExecutionMode)
	if lease != nil {
		defer lease.Release(context.Background())
	}
	if acquireErr == nil && lease == nil {
		acquireErr = &Error{Cause: "lease_unavailable"}
	}
	if acquireErr == nil {
		snapshot := lease.Snapshot()
		if snapshot.Binding != expectedBinding {
			acquireErr = &Error{Cause: "binding_mismatch"}
		} else {
			setCredential(&o, snapshot)
		}
	}
	// No provider is called until its durable attempt exists. A process loss
	// leaves an unfinished, explicitly unavailable observation and old success.
	startCtx, cancelStart := context.WithTimeout(context.WithoutCancel(ctx), PersistenceTimeout)
	sequence, err := a.start(startCtx, o)
	cancelStart()
	if err != nil {
		return o, &Error{Cause: "persistence_failed"}
	}
	a.log.Info("model discovery started", "module", string(seam.ModuleModelDiscovery), "observation_id", o.ID,
		"route_instance_id", o.Binding.RouteInstanceID, "route_generation", o.Binding.RouteGeneration,
		"configuration_revision", revision, "credential_generation", o.CredentialGeneration)
	if acquireErr != nil {
		return a.complete(ctx, sequence, o, nil, Unavailable, classify(acquireErr))
	}
	if err := requestCtx.Err(); err != nil {
		return a.complete(ctx, sequence, o, nil, Failed, classify(err))
	}
	credential := lease.Credential()
	if credential == nil {
		return a.complete(ctx, sequence, o, nil, Unavailable, "credential_unavailable")
	}
	discoverer, ok := lease.Adapter().(seam.ProviderModelDiscoverer)
	if !ok {
		return a.complete(ctx, sequence, o, nil, Unavailable, "discovery_unsupported")
	}
	list, err := discoverer.DiscoverModels(requestCtx, credential)
	if requestCtx.Err() != nil {
		err = requestCtx.Err()
	}
	if err != nil {
		return a.complete(ctx, sequence, o, nil, Failed, classify(err))
	}
	models, err := validateModels(list)
	if err != nil {
		return a.complete(ctx, sequence, o, nil, Failed, "invalid_inventory")
	}
	if err := json.Unmarshal(models, &o.Models); err != nil {
		return a.complete(ctx, sequence, o, nil, Failed, "invalid_inventory")
	}
	o.ModelCount, o.ProviderRequestID = len(o.Models), list.ProviderRequestID
	if o.Models == nil {
		o.Models = []seam.ProviderModel{}
	}
	return a.complete(ctx, sequence, o, models, Success, "inventory_observed")
}

func setCredential(o *Observation, b providerruntime.BindingSnapshot) {
	o.CredentialReference, o.CredentialGeneration = b.CredentialReference, b.CredentialGeneration
}

func (a *Authority) complete(ctx context.Context, sequence int64, o Observation, models []byte, outcome Outcome, cause string) (Observation, error) {
	finished := time.Now().UTC()
	o.FinishedAt, o.Outcome, o.Cause = &finished, outcome, cause
	// Caller cancellation must not erase the cancellation receipt. This bounded
	// local write holds the same lease; it never initiates another provider call.
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), PersistenceTimeout)
	defer cancel()
	if err := a.finish(persistCtx, sequence, o, models); err != nil {
		a.log.Error("model discovery persistence failed", "effect", "the discovery result was not saved; the model list is not updated", "module", string(seam.ModuleModelDiscovery), "observation_id", o.ID, "cause", "persistence_failed")
		return o, &Error{Cause: "persistence_failed"}
	}
	a.log.Info("model discovery finished", "module", string(seam.ModuleModelDiscovery), "observation_id", o.ID,
		"route_instance_id", o.Binding.RouteInstanceID, "route_generation", o.Binding.RouteGeneration,
		"configuration_revision", o.ConfigurationRevision, "outcome", outcome, "cause", cause,
		"model_count", o.ModelCount, "elapsed_ms", finished.Sub(o.StartedAt).Milliseconds())
	if outcome != Success {
		return o, &Error{Cause: cause}
	}
	return o, nil
}

func (a *Authority) admit(binding seam.BindingCoordinate) (seam.OpaqueID, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, busy := a.flights[binding.RouteInstanceID]; busy {
		return "", &Error{Cause: "route_busy"}
	}
	if len(a.flights) >= MaxConcurrentRefreshes {
		return "", &Error{Cause: "refresh_capacity"}
	}
	id := seam.NewOpaqueID()
	a.flights[binding.RouteInstanceID] = flight{ID: id, Binding: binding}
	return id, nil
}

func (a *Authority) release(route seam.OpaqueID) {
	a.mu.Lock()
	delete(a.flights, route)
	a.mu.Unlock()
}

func classify(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "refresh_timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "refresh_cancelled"
	}
	var httpError interface{ Status() int }
	if errors.As(err, &httpError) {
		if status := httpError.Status(); status >= 100 && status <= 599 {
			return "provider_http_" + strconv.Itoa(status)
		}
	}
	var own *Error
	if errors.As(err, &own) && (own.Cause == "binding_mismatch" || own.Cause == "lease_unavailable") {
		return own.Cause
	}
	if cause, ok := listingCause(err); ok {
		return cause
	}
	var typed seam.TypedError
	if errors.As(err, &typed) && typed.UnderlyingCause.Type == seam.CauseChatGPTSignInAgain {
		return seam.CauseChatGPTSignInAgain
	}
	var runtimeErr *providerruntime.Error
	if errors.As(err, &runtimeErr) {
		switch runtimeErr.Code {
		case "ERR-RUNTIME-CLOSED":
			return "runtime_closed"
		case "ERR-RUNTIME-COMMIT-PENDING":
			return "runtime_unconfirmed"
		case "ERR-RUNTIME-REVISION-STALE":
			return "revision_stale"
		case "ERR-RUNTIME-BINDING-MISSING":
			return "binding_missing"
		case "ERR-RUNTIME-MODE-MISMATCH":
			return "mode_mismatch"
		case "ERR-RUNTIME-CREDENTIAL-EXPIRED":
			return "credential_expired"
		case "ERR-RUNTIME-RESOURCE-UNAVAILABLE":
			return "resource_unavailable"
		}
	}
	return "provider_request_failed"
}
