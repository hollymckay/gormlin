package config

import (
	"context"
	"errors"
	"sync/atomic"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// activeAuthority is the authority most recently opened in this process. It
// exists so the package-level ReadActiveRevision, which callers in other
// packages invoke, can reach the live configuration.
var activeAuthority atomic.Pointer[Authority]

func liveAuthority(cause string) (*Authority, error) {
	a := activeAuthority.Load()
	if a == nil {
		return nil, configError(seam.CodePolicyUnavailable, cause, "Durable configuration is unavailable.")
	}
	return a, nil
}

// ReadActiveRevision returns the live configuration for work accepted at
// revision. A moved revision is logged by readCurrent, never refused: the
// newest settings are the ones this app runs on.
func ReadActiveRevision(_ context.Context, revision uint64) (Snapshot, error) {
	a, err := liveAuthority("revision_authority_unopened")
	if err != nil {
		return Snapshot{}, err
	}
	return a.readCurrent(revision, "accepted revision read")
}

// ReadCurrent returns the live configuration for work that was started against
// observed. Settings that changed in between (even unrelated ones, such as a
// debug module) do not refuse the work: it runs on the live settings, and the
// difference is logged. The checks that matter (the binding, account and
// credential identities) are made by the callers against this snapshot.
func ReadCurrent(_ context.Context, observed uint64, operation string) (Snapshot, error) {
	a, err := liveAuthority("revision_authority_unopened")
	if err != nil {
		return Snapshot{}, err
	}
	return a.readCurrent(observed, operation)
}

// ReadCurrent is the package ReadCurrent on this authority: the live
// configuration for work accepted at observed, with a moved revision logged.
func (a *Authority) ReadCurrent(_ context.Context, observed uint64, operation string) (Snapshot, error) {
	return a.readCurrent(observed, operation)
}

func (a *Authority) readCurrent(observed uint64, operation string) (Snapshot, error) {
	snapshot, err := a.activeSnapshot()
	if err != nil {
		return Snapshot{}, err
	}
	if observed != snapshot.Revision && a.log != nil {
		a.log.Info("configuration moved on; acting on the current revision", "module", "config",
			"operation", operation, "observed_revision", observed, "live_revision", snapshot.Revision,
			"effect", "used the live settings; the older revision is only recorded")
	}
	return snapshot, nil
}

// ReadRevision reads current settings and records the revision observed by the
// caller. Configuration history is not retained.
func (a *Authority) ReadRevision(_ context.Context, revision uint64) (Snapshot, error) {
	return a.readCurrent(revision, "configuration file preview")
}

// Read returns the live configuration after its consumers have observed it.
func (a *Authority) Read(ctx context.Context) (Snapshot, error) {
	snapshot, err := a.readWithConsumerErrors(ctx)
	if onlyNonBlockingConsumerErrors(err) {
		err = nil
	}
	if err != nil {
		return snapshot, err
	}
	return snapshot, nil
}

func (a *Authority) readWithConsumerErrors(ctx context.Context) (Snapshot, error) {
	if a.homes == nil {
		a.mu.RLock()
		snapshot := a.snapshotLocked()
		a.mu.RUnlock()
		err := a.projectPalaceProfiles(ctx, &snapshot, true)
		return snapshot, errors.Join(err, ctx.Err())
	}
	// A save holds this lock while it writes the file. Wait for it here: the settings
	// read below are then the saved ones, not those from before the wait.
	a.palaceProfilesBindingMu.Lock()
	a.palaceProfilesBindingMu.Unlock()
	snapshot, err := a.activeSnapshot()
	if err != nil {
		return Snapshot{}, err
	}
	consumerErr := a.refreshConsumers(ctx, snapshot)
	profileErr := a.projectPalaceProfiles(ctx, &snapshot, true)
	return snapshot, errors.Join(withoutPalaceProfileErrors(consumerErr), profileErr, ctx.Err())
}
