package palace

// bootstrap_scope_test.go — routing tests for scoped Palace bootstrap.
//
// PROVENANCE: adapted from the earlier implementation's
// palace_bootstrap_scope_test.go, 2026-09-21, minus every
// legacyScope case:
//
//   - TestBootstrapTool_ScopedCallReadsProjectHandoffNotPersonal used a legacy
//     (no scope, no profile) call to arm its positive control. Legacy mode
//     does not exist here, so
//     TestBootstrap_ScopedHandoffNeverLeaksAnotherProjectsHandoff below arms
//     with two independent single-role scope calls instead, preserving the
//     same "prove both handoffs exist, are distinguishable and are reachable
//     before trusting the negative assertion" discipline.
//   - TestBootstrapTool_LegacyModeStillDerivesSideDatabases tested legacy mode
//     exclusively and does not port.
//   - TestBootstrapTool_ScopedMailboxBelongsToPersonalNotProject does not
//     port: there is no mailbox arm in v1 (messaging is not carried in v1).
//   - TestBootstrapTool_UnreadableDatabasesAreNotReportedAbsent ports as
//     TestBootstrap_UnreadableDatabaseIsNotReportedAbsent, with one further
//     divergence: the earlier test asserted the note contains the corrupt
//     database's filesystem path. The projection seam's View/ProjectionSource
//     never exposes a path to a projection (projection.go declares no such
//     accessor), so that assertion cannot port; this leaf instead asserts the
//     role, the database name and "could not be read" appear, and reports the
//     path assertion as a divergence needing a decision rather than reinterpreting
//     it silently.
//   - TestBootstrapTool_ScopeRejectsUnusableInput ports only its database-name
//     regex case (TestScopeProfile_ValidateRejectsUnusableNames and
//     TestBootstrap_RefusesInvalidScopeDatabaseName below). Its unknown-role-
//     key and wrong-JSON-shape cases exercised the earlier raw
//     map[string]interface{} decode; the routing input is the typed
//     seam.PalaceBootstrapScope wire struct, so that rejection is strict JSON
//     decoding's job at the bridge/tool wire boundary (outside this leaf's
//     file), not a runtime check here.
//
// The profile-routing ports (TestBootstrap_ScopeRoutesEachRoleToItsOwnDatabase,
// TestBootstrap_UnknownProfileErrorsRatherThanFallingBack,
// TestBootstrap_ScopeOverridesProfilePerRole,
// TestBootstrap_ScopedModeCreatesNothing) live in bootstrap_profile_test.go,
// split out at the 300-line file limit; this file's fixtures are shared
// with it by package visibility.

import (
	"context"
	"log/slog"

	"testing"
)

// newBootstrapFixture opens one role name per call against the same
// directory, so the final Store's catalog carries every named role. Each
// Open call persists its own catalog entry to the shared catalog file
// (store.go's createLocked + saveCatalogLocked), so the last-opened Store
// sees every role that came before it; AcquireView reads durable bytes from
// disk, never from another Store instance's cache.
func newBootstrapFixture(t *testing.T, roles ...string) *Store {
	t.Helper()
	_, store := newBootstrapFixtureIn(t, t.TempDir(), roles...)
	return store
}

// newBootstrapFixtureIn is newBootstrapFixture over a caller-supplied
// directory, for tests that need to reach the durable bytes directly (the
// unreadable-database test truncates a .gob file after creation).
func newBootstrapFixtureIn(t *testing.T, dir string, roles ...string) (string, *Store) {
	t.Helper()
	ctx := context.Background()
	var store *Store
	for _, role := range roles {
		s, err := Open(ctx, dir, role, slog.Default())
		if err != nil {
			t.Fatalf("Open(%s): %v", role, err)
		}
		waitOpenSweep(t, s)
		store = s
	}
	return dir, store
}

// staticProfiles is a fixed ProfileSource test double: the configuration
// authority's palace.profiles wiring does not exist yet in this build
// (config-field-catalog.v1.json names it as an open request), so bootstrap.go
// takes ProfileSource as an injection point and this is what a test supplies.
type staticProfiles struct {
	registry ProfileRegistry
	revision uint64
}

func (s staticProfiles) PalaceProfiles(context.Context) (ProfileRegistry, uint64, error) {
	return s.registry, s.revision, nil
}
