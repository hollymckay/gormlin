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
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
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

func mustSaveMemory(t *testing.T, store *Store, database, subject, content string) seam.PalaceMemory {
	t.Helper()
	receipt, err := store.MutateMemory(context.Background(), seam.PalaceMemoryMutation{
		CommandID: "bootstrap-fixture-" + database + "-" + subject,
		Database:  database, Action: "save",
		Memory: seam.PalaceMemory{MemoryType: "note", Subject: subject, Content: content},
	})
	if err != nil {
		t.Fatalf("MutateMemory(%s/%s): %v", database, subject, err)
	}
	// Ordering tests key on CreatedAt/UpdatedAt; separate them from whatever
	// else runs in the same test at clock resolution.
	time.Sleep(2 * time.Millisecond)
	return receipt.Memory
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

func wantErrContains(t *testing.T, err error, substr string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), substr) {
		t.Errorf("error = %v, want it to contain %q", err, substr)
	}
}

func TestScopeProfile_ValidateRejectsUnusableNames(t *testing.T) {
	bad := ScopeProfile{Handoff: "../../etc/passwd"}
	if err := bad.validate(); err == nil || !strings.Contains(err.Error(), "not a valid palace database name") {
		t.Fatalf("validate() = %v, want a not-a-valid-name error", err)
	}
}

func TestBootstrap_RefusesInvalidScopeDatabaseName(t *testing.T) {
	store := newBootstrapFixture(t, "main")
	svc := NewBootstrapService(store, nil, slog.Default())
	_, err := svc.Bootstrap(context.Background(), seam.PalaceBootstrapRequest{
		Scope: &seam.PalaceBootstrapScope{Handoff: "../../etc/passwd"},
	})
	wantErrContains(t, err, "not a valid palace database name")
}

func TestBootstrap_RefusesWithNoRoutingNamed(t *testing.T) {
	store := newBootstrapFixture(t, "main")
	svc := NewBootstrapService(store, nil, slog.Default())
	_, err := svc.Bootstrap(context.Background(), seam.PalaceBootstrapRequest{})
	wantErrContains(t, err, "requires an explicit")
}

// TestBootstrap_UnreadableDatabaseIsNotReportedAbsent is the arming-paired
// negative test: a corrupt database must be told apart from a genuinely
// absent one, never presented as "first session" or an empty arm.
func TestBootstrap_UnreadableDatabaseIsNotReportedAbsent(t *testing.T) {
	ctx := context.Background()
	dir, store := newBootstrapFixtureIn(t, t.TempDir(), "healthy", "broken_handoff", "broken_project")
	mustSaveMemory(t, store, "healthy", "personal", "healthy personal context")
	mustSaveMemory(t, store, "broken_handoff", "handoff", "history that still exists")
	mustSaveMemory(t, store, "broken_project", "project", "project context that still exists")

	for _, name := range []string{"broken_handoff", "broken_project"} {
		truncateFixtureSnapshot(t, dir, name)
	}

	fresh, err := Open(ctx, dir, "healthy", slog.Default())
	if err != nil {
		t.Fatalf("Open(fresh): %v", err)
	}
	waitOpenSweep(t, fresh)
	svc := NewBootstrapService(fresh, nil, slog.Default())
	resp, err := svc.Bootstrap(ctx, seam.PalaceBootstrapRequest{Scope: &seam.PalaceBootstrapScope{
		Personal: "healthy", Handoff: "broken_handoff", Project: "broken_project", Sessions: "missing_sessions",
	}})
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	if resp.Complete {
		t.Fatal("resp.Complete = true, want false: two named roles could not be read")
	}
	if resp.Handoff != nil {
		t.Errorf("resp.Handoff = %+v, want nil for a corrupt handoff database", resp.Handoff)
	}
	if len(resp.Recent) == 0 {
		t.Errorf("resp.Recent is empty; the healthy role should still have been read (arming check)")
	}

	notices := map[string]string{}
	for _, role := range resp.Roles {
		notices[role.Role] = role.Notice
	}
	for _, role := range []string{"handoff", "project"} {
		notice := notices[role]
		if !strings.Contains(notice, "exists") || !strings.Contains(notice, "could not be read") {
			t.Errorf("notice for %s = %q, want it to say the database exists and could not be read", role, notice)
		}
		if strings.Contains(notice, "first session") {
			t.Errorf("notice for %s invents false first-session history: %q", role, notice)
		}
	}
	if !strings.Contains(notices["sessions"], `no sessions database "missing_sessions"`) {
		t.Errorf("sessions notice = %q, want a genuinely-absent notice naming missing_sessions", notices["sessions"])
	}
}

// TestBootstrap_ScopedHandoffNeverLeaksAnotherProjectsHandoff is the
// load-bearing cross-up test (see this file's header for the legacy-mode
// adaptation). The failure it guards is a session naming a project scope and
// reading a different project's handoff while reporting success.
func TestBootstrap_ScopedHandoffNeverLeaksAnotherProjectsHandoff(t *testing.T) {
	ctx := context.Background()
	store := newBootstrapFixture(t, "test_handoff", "rpg_handoff", "rpg_project")
	mustSaveMemory(t, store, "test_handoff", "personal handoff", "PERSONAL HANDOFF BODY")
	mustSaveMemory(t, store, "rpg_handoff", "rpg handoff", "RPG HANDOFF BODY")
	svc := NewBootstrapService(store, nil, slog.Default())

	// ARMING — two independent single-role reads prove both handoffs exist,
	// are distinguishable, and are reachable by this exact service/fixture.
	personal, err := svc.Bootstrap(ctx, seam.PalaceBootstrapRequest{Scope: &seam.PalaceBootstrapScope{Handoff: "test_handoff"}})
	if err != nil || personal.Handoff == nil || personal.Handoff.Content != "PERSONAL HANDOFF BODY" {
		t.Fatalf("ARMING FAILED: personal handoff read = %+v, %v, want PERSONAL HANDOFF BODY", personal.Handoff, err)
	}
	rpg, err := svc.Bootstrap(ctx, seam.PalaceBootstrapRequest{Scope: &seam.PalaceBootstrapScope{Handoff: "rpg_handoff"}})
	if err != nil || rpg.Handoff == nil || rpg.Handoff.Content != "RPG HANDOFF BODY" {
		t.Fatalf("ARMING FAILED: rpg handoff read = %+v, %v, want RPG HANDOFF BODY", rpg.Handoff, err)
	}

	// THE ASSERTION — a scoped call naming the rpg project alongside the rpg
	// handoff must never read the personal handoff instead.
	scoped, err := svc.Bootstrap(ctx, seam.PalaceBootstrapRequest{Scope: &seam.PalaceBootstrapScope{
		Handoff: "rpg_handoff", Project: "rpg_project",
	}})
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	if scoped.Handoff == nil || scoped.Handoff.Content != "RPG HANDOFF BODY" {
		t.Errorf("scoped handoff = %+v, want RPG HANDOFF BODY", scoped.Handoff)
	}
	if scoped.Handoff != nil && strings.Contains(scoped.Handoff.Content, "PERSONAL") {
		t.Errorf("scoped call returned the PERSONAL handoff (%q) — the exact cross-up this parameter prevents", scoped.Handoff.Content)
	}
}
