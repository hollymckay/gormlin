package providerhost

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/provideractivation"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// AccountAdmin owns gormlin.provider.account.update.v1: disable, enable,
// remove, and key replacement on one already-enrolled account. It builds the
// whole next provider graph from the current authority and hands it to the
// same activation owner every other provider mutation uses, so runtime,
// payer lanes and credential generations move together or not at all.
type AccountAdmin struct {
	db            *homes.Homes
	config        *config.Authority
	resources     *Resources
	log           *slog.Logger
	gate          chan struct{}
	keyRecovery   *accountKeyRecovery
	probeMu       sync.Mutex
	probeReports  map[seam.OpaqueID]seam.CompatProbeReport
	probeTerminal []seam.OpaqueID
	probeSink     seam.StateChangeSink
	signIns       commandCalls[seam.ProviderAccountSignInReply]
	verifyKey     keyVerifier
	// applyOverride replaces the activation call for the witness harness only
	// (accounts_witness_export_test.go); production leaves it nil.
	applyOverride func(context.Context, provideractivation.ProviderCommand) (config.ProviderCommandReceipt, error)
}

// NewAccountAdmin returns the account update owner.
func NewAccountAdmin(db *homes.Homes, authority *config.Authority, resources *Resources, log *slog.Logger) seam.ProviderAccountAdmin {
	if log == nil {
		log = slog.Default()
	}
	return &AccountAdmin{db: db, config: authority, resources: resources, log: log, gate: make(chan struct{}, 1), verifyKey: listModelsWithKey}
}

func (a *AccountAdmin) UpdateProviderAccount(ctx context.Context, request seam.ProviderAccountUpdate, endpoint seam.SurfaceEndpoint) (out seam.ProviderAccountUpdateReply, resultErr error) {
	secret := []byte(request.Secret)
	request.Secret = ""
	defer zeroSecret(secret)
	observation := &accountProbeObservation{}
	if ctx == nil || a == nil || a.config == nil || a.resources == nil || a.resources.Activation == nil || a.resources.Runtime == nil || a.resources.Credentials == nil {
		return out, accountError(seam.CodeRouteUnavailable, "account_admin_unavailable")
	}
	if err := validateAccountUpdate(request, len(secret), endpoint); err != nil {
		return out, err
	}
	ctx, finish, err := a.resources.beginPreparation(ctx)
	if err != nil {
		return out, accountError(seam.CodeRouteUnavailable, "account_admin_unavailable")
	}
	defer finish()
	if existing, claimErr := a.claimProbeCommand(request, observation); claimErr != nil {
		return out, claimErr
	} else if existing != nil {
		return seam.ProviderAccountUpdateReply{SchemaVersion: seam.ProviderAccountUpdateSchema, CommandID: request.CommandID,
			AccountID: request.AccountID, Action: request.Action, Probe: existing, ResultingRevision: existing.SavedRevision}, nil
	}
	gateHeld := false
	defer func() {
		a.finishProbeReply(request, observation, &out, &resultErr)
		if gateHeld {
			<-a.gate
		}
	}()
	a.retainProbeOutcome(observation.report)
	select {
	case a.gate <- struct{}{}:
		gateHeld = true
	case <-ctx.Done():
		return out, accountError(seam.CodeCancelled, "account_command_cancelled")
	}
	if err := a.recoverAccountKey(ctx); err != nil {
		return out, err
	}
	started := time.Now()
	a.log.Info("provider account update admitted", "module", "config", "receipt", true, "command_id", request.CommandID,
		"account_id", request.AccountID, "action", request.Action)
	snapshot, readErr := a.config.Read(ctx)
	if readErr != nil || snapshot.Config.Providers == nil {
		return out, accountError(seam.CodeRouteUnavailable, "account_configuration_unavailable")
	}
	plan, err := a.planAccountUpdate(ctx, snapshot, request, secret, endpoint, observation)
	if err != nil {
		a.logRefusal(request, err, time.Since(started))
		return out, err
	}
	if plan.beforeApply != nil {
		if err := plan.beforeApply(ctx); err != nil {
			a.logRefusal(request, err, time.Since(started))
			return out, err
		}
	}
	apply := a.resources.Activation.ApplyProviders
	if a.applyOverride != nil {
		apply = a.applyOverride
	}
	// The request names one account and one action, never a revision of the
	// whole graph: if settings move on before publication, the coordinator
	// re-plans this action on the live settings (accountDelta) instead of
	// refusing the operator.
	receipt, applyErr := apply(ctx, a.accountDelta(plan.command, request, secret, endpoint, observation, &plan))
	if applyErr != nil {
		if pending := provideractivation.PendingSettlement(applyErr); pending != nil {
			a.keyRecovery = &accountKeyRecovery{request: request, plan: plan, receipt: receipt, pending: pending}
			if observation.report != nil {
				observation.report.SaveState = "pending"
				a.startProbeRecovery(a.keyRecovery)
			}
			return out, accountError(seam.CodeRouteUnavailable, "account_activation_pending")
		}
	}
	if applyErr != nil && receipt.Outcome == "applied" {
		a.log.Warn("account change applied; retrying post-publication observation", "module", "config", "command_id", request.CommandID, "account_id", request.AccountID, "revision", receipt.ResultingRevision, "effect", "committed key retained; continuing removal effects and topology refresh")
		applyErr = nil
	}
	if applyErr != nil {
		code, cause := enrollmentFailureCategory(applyErr)
		// The stored key must never move without the activation that carries
		// it: discard unpublished material before reporting.
		if err := a.rollbackKey(ctx, request, plan, cause); err != nil {
			a.keyRecovery = &accountKeyRecovery{request: request, plan: plan}
			return out, err
		}
		a.log.Warn("provider account update activation failed", "effect", "provider settings were not published; any completed external observation is reported separately", "module", "config", "receipt", true, "command_id", request.CommandID,
			"account_id", request.AccountID, "action", request.Action, "error_code", code, "cause", cause,
			"elapsed_ms", time.Since(started).Milliseconds())
		return out, accountActivationError(applyErr, cause)
	}
	a.markProbeSaved(plan.probe, receipt.ResultingRevision)
	if plan.settle != nil {
		plan.settle()
	}
	out = seam.ProviderAccountUpdateReply{SchemaVersion: seam.ProviderAccountUpdateSchema, CommandID: request.CommandID,
		AccountID: request.AccountID, Action: request.Action, ReceiptID: receipt.ReceiptID, ResultingRevision: receipt.ResultingRevision,
		KeyVerified: plan.keyVerified, KeyCause: plan.keyCause, ModelCount: plan.modelCount, Notices: append([]seam.ProviderAccountNotice{}, plan.notices...),
		RouteNotices: plan.routeNotices, Probe: plan.probe}
	a.logModelInvalidation(ctx, request, plan, receipt.ResultingRevision)
	a.afterApplied(ctx, request, plan, &out)
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	topology, readErr := NewAdminReader(a.config, a.resources).ReadProviderTopology(readCtx)
	if readErr != nil {
		a.log.Warn("provider account update applied; topology readback unavailable", "effect", "the change is applied but the operator's view may be stale until it refreshes", "module", "config", "command_id", request.CommandID,
			"account_id", request.AccountID, "receipt_id", out.ReceiptID)
		return out, accountError(seam.CodeRouteUnavailable, "account_readback_unavailable")
	}
	out.Topology = topology
	a.log.Info("provider account update applied", "module", "config", "receipt", true, "command_id", request.CommandID,
		"account_id", request.AccountID, "action", request.Action, "receipt_id", out.ReceiptID, "resulting_revision", out.ResultingRevision,
		"runtime_revision", topology.RuntimeRevision, "runtime_state", topology.RuntimeState, "account_routes", plan.routes,
		"route_availability", accountRouteAvailability(topology, plan.routes),
		"notices", out.Notices, "route_notices", len(out.RouteNotices), "sign_in_location", out.SignInLocation,
		"key_verified", out.KeyVerified, "key_cause", out.KeyCause, "elapsed_ms", time.Since(started).Milliseconds())
	return out, nil
}

func (a *AccountAdmin) logRefusal(request seam.ProviderAccountUpdate, err error, elapsed time.Duration) {
	code, cause := enrollmentFailureCategory(err)
	a.log.Info("provider account update refused", "module", "config", "receipt", true, "command_id", request.CommandID,
		"account_id", request.AccountID, "action", request.Action, "error_code", code, "cause", cause, "elapsed_ms", elapsed.Milliseconds())
}

func validateAccountUpdate(request seam.ProviderAccountUpdate, secretLength int, endpoint seam.SurfaceEndpoint) error {
	if !enrollmentText(string(request.CommandID)) || !enrollmentText(request.AccountID) || !request.Action.Valid() {
		return accountError(seam.CodeProtocolUnqualified, "account_request_invalid")
	}
	if err := validateAccountPriceFields(request, secretLength); err != nil {
		return err
	}
	if request.Action == seam.ProviderAccountReplaceKey {
		if secretLength == 0 {
			return accountError(seam.CodeProtocolUnqualified, "account_key_missing")
		}
		if secretLength > maxReplacementKeyBytes {
			return accountError(seam.CodeProtocolUnqualified, "account_key_too_large")
		}
	} else if request.Action == seam.ProviderAccountProbe {
		if secretLength != 0 || request.Model == "" {
			return accountError(seam.CodeProtocolUnqualified, "account_request_invalid")
		}
	} else if secretLength != 0 {
		return accountError(seam.CodeProtocolUnqualified, "account_request_invalid")
	}
	return nil
}

func zeroSecret(value []byte) {
	for i := range value {
		value[i] = 0
	}
}
