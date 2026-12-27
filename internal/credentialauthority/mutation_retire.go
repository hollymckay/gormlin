package credentialauthority

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// RetireSourceRequest retires one source that the saved provider graph no
// longer references (its account was removed). ConfigRevision is the revision
// that dropped the reference; the configuration guard refuses the retirement
// while any reference at that revision still reads the source.
type RetireSourceRequest struct {
	CommandID      string
	ConfigRevision seam.ConfigRevision
	SourceID       string
	AccountID      string
	Reason         string // closed cause, e.g. "account_removed"
}

// RetireSource switches off a removed account's source and every reference
// that read it, so no later scan, resolution or duplicate check can treat the
// source as held. The records stay in settings.json, disabled. Retiring an
// already retired source is a no-op receipt with outcome "already_retired".
func (a *Authority) RetireSource(ctx context.Context, request RetireSourceRequest) (Receipt, error) {
	receipt, err := a.retireSource(ctx, request)
	if err != nil {
		return Receipt{}, err
	}
	a.logReceipt(receipt)
	return receipt, nil
}

func (a *Authority) retireSource(ctx context.Context, request RetireSourceRequest) (Receipt, error) {
	if err := a.validateMutation(); err != nil {
		return Receipt{}, err
	}
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	if request.CommandID == "" {
		return Receipt{}, validationFailure("command_id_missing")
	}
	if err := validateCommandID(request.CommandID); err != nil {
		return Receipt{}, err
	}
	if request.SourceID == "" || request.AccountID == "" || !bounded(request.SourceID, maxText) || !bounded(request.AccountID, maxText) || !bounded(request.Reason, maxText) {
		return Receipt{}, validationFailure("retire_source_identity")
	}
	if err := a.validateConfig(ctx, ConfigValidationRequest{Action: "retire_source", ConfigRevision: request.ConfigRevision, AccountID: request.AccountID, SourceID: request.SourceID}); err != nil {
		return Receipt{}, err
	}
	source, err := readSource(ctx, a.state, request.SourceID)
	if err != nil {
		return Receipt{}, storageFailure("source_lookup")
	}
	now := a.clock()
	receipt := a.receipt("retire_source", request.CommandID, request.ConfigRevision, now)
	receipt.SourceID, receipt.AccountID, receipt.SourceRevision, receipt.Outcome = source.SourceID, source.AccountID, source.Revision, "already_retired"
	if source.Enabled {
		next, err := incrementRevision(source.Revision)
		if err != nil {
			return Receipt{}, err
		}
		err = a.state.mutate(true, func(d *durable, _ map[string]map[int64]generationRow) error {
			s := d.sources[source.SourceID]
			s.Enabled, s.Revision = false, next
			d.sources[source.SourceID] = s
			for id, r := range d.refs {
				if r.SourceID != source.SourceID || !r.Enabled {
					continue
				}
				nr, nres := r.Revision+1, r.ResolverRevision+1
				r.Enabled, r.Revision, r.Generation, r.ResolverRevision, r.State = false, nr, nil, nres, "retired"
				d.refs[id] = r
			}
			return nil
		})
		if err != nil {
			return Receipt{}, err
		}
		receipt.SourceRevision, receipt.Outcome = next, "retired"
	}
	// Nobody can repair an account that was removed, so its rows leave Diagnostics.
	KeysTold.Over(a.log, source.SourceID)
	ClaudeTold.Over(a.log, source.SourceID)
	a.log.Info("credential source retired", "source_id", source.SourceID, "account_id", source.AccountID, "reason", request.Reason, "outcome", receipt.Outcome)
	return receipt, nil
}
