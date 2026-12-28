package palace

// bootstrap_assemble.go — payload assembly for scoped Palace bootstrap.
//
// Gormlin-native file, no provenance header: reference for payload shape
// only, rewritten against the projection seam. The earlier
// addHandoff/addStubList/addRecent call Engine.Recent under the engine's own
// lock; this file computes each arm as a deterministic recency selection over
// a View acquired through ProjectionSource.AcquireView, unlocked, and stamps
// it with that View's Generation: CreatedAt desc then ID desc for handoff and
// sessions, UpdatedAt desc then ID desc for the rest, archived rows excluded
// from every arm. The handoff body is bounded to the memory operator's
// 65536-byte content range with total, returned, next offset, complete, eof
// and a full-content SHA-256 (see internal/seam/palace_bootstrap.go; no such
// vocabulary exists elsewhere in this codebase yet to reuse, so it is defined
// there and not duplicated here — flagged in this leaf's report as a future
// dedup request to the memory-operator owner). addMailbox is dropped: messaging is not carried in v1.
// The earlier "first session for this workspace?" note is dropped: absence
// is reported as absence. The recall arm is removed entirely from v1 —
// bootstrap is explicit scope only.
//
// acquireRole distinguishes "no such database" from "database exists but
// could not be read" using only ProjectionSource.DatabaseNames (a
// catalog-name read, no snapshot load) plus AcquireView's opaque
// projection_unavailable — never a Store-internal detail such as a
// filesystem path, which the projection seam does not expose to a projection
// in the first place (projection.go's View/ProjectionSource carry no path).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"time"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// bootstrapBuild carries the per-call assembly state so Bootstrap reads as
// the shape of the payload rather than as projection plumbing.
type bootstrapBuild struct {
	source      ProjectionSource
	catalogued  map[string]bool
	log         *slog.Logger
	operationID string
}

func (b *bootstrapBuild) debug(ctx context.Context, message string, args ...any) {
	if b.log != nil {
		b.log.DebugContext(ctx, message, args...)
	}
}

// acquireRole acquires the named role's View, or reports why it could not.
// catalogued is read from a single DatabaseNames call the caller made before
// any role was acquired, so "no such database" and "exists but
// could not be read" are told apart without a second Store-internal signal.
func (b *bootstrapBuild) acquireRole(ctx context.Context, role, database string) (View, *seam.PalaceBootstrapProvenance, string, error) {
	started := time.Now()
	view, err := b.source.AcquireView(ctx, database)
	if ctxErr := ctx.Err(); ctxErr != nil {
		if view != nil {
			view.Release()
		}
		b.debug(ctx, "palace bootstrap role acquisition", "module", "palace", "operation", "palace_bootstrap", "operation_id", b.operationID, "role", role, "database", database, "outcome", "cancelled", "duration_ms", time.Since(started).Milliseconds())
		return nil, nil, "", ctxErr
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		if view != nil {
			view.Release()
		}
		b.debug(ctx, "palace bootstrap role acquisition", "module", "palace", "operation", "palace_bootstrap", "operation_id", b.operationID, "role", role, "database", database, "outcome", "cancelled", "duration_ms", time.Since(started).Milliseconds())
		return nil, nil, "", err
	}
	if err != nil {
		if view != nil {
			view.Release()
		}
		b.debug(ctx, "palace bootstrap role acquisition", "module", "palace", "operation", "palace_bootstrap", "operation_id", b.operationID, "role", role, "database", database, "outcome", "unavailable", "duration_ms", time.Since(started).Milliseconds(), "cause", "projection_unavailable")
		if b.catalogued[database] {
			return nil, nil, fmt.Sprintf("%s database %q exists but could not be read", role, database), nil
		}
		return nil, nil, fmt.Sprintf("no %s database %q", role, database), nil
	}
	gen := view.Generation()
	prov := &seam.PalaceBootstrapProvenance{Database: database, Digest: gen.Digest, Sequence: gen.Sequence}
	b.debug(ctx, "palace bootstrap role acquisition", "module", "palace", "operation", "palace_bootstrap", "operation_id", b.operationID, "role", role, "database", database, "outcome", "acquired", "sequence", gen.Sequence, "digest", projectionDigestPrefix(gen.Digest), "duration_ms", time.Since(started).Milliseconds())
	return view, prov, "", nil
}

// addHandoff attaches the latest handoff at bounded content plus the previous
// one as a stub. The handoff is the only entry returned at content: it is
// written to be read whole.
func (b *bootstrapBuild) addHandoff(ctx context.Context, resp *seam.PalaceBootstrapResponse, database string) error {
	if database == "" {
		return nil
	}
	view, prov, notice, err := b.acquireRole(ctx, "handoff", database)
	if err != nil {
		return err
	}
	status := seam.PalaceBootstrapRoleStatus{Role: "handoff", Database: database, Provenance: prov}
	if view == nil {
		status.Available, status.Notice = false, notice
		resp.Roles = append(resp.Roles, status)
		resp.Complete = false
		return nil
	}
	defer view.Release()
	status.Available = true

	rows, err := collectMemories(ctx, view, false, -1)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		status.Notice = fmt.Sprintf("handoff database %q exists but is empty", database)
		resp.Roles = append(resp.Roles, status)
		return nil
	}
	resp.Handoff = buildHandoff(b.source, rows[0])
	// An agent without a configured route keeps its handoffs in its personal
	// database, among its other memories: the previous one is of the same type.
	for _, row := range rows[1:] {
		if row.MemoryType == rows[0].MemoryType {
			previous := stubOf(b.source, row, false, false)
			resp.PreviousHandoff = &previous
			break
		}
	}
	resp.Roles = append(resp.Roles, status)
	return nil
}

// addStubs attaches one stub arm, or a per-role notice if the database could
// not be read. A role naming no database is skipped silently: it was not
// asked for. withType carries memory_type on arms whose entries differ in
// kind; the earlier sessions arm is the one exception (homogeneous type).
func (b *bootstrapBuild) addStubs(ctx context.Context, resp *seam.PalaceBootstrapResponse, role, database string, limit int, useUpdatedAt, withType bool) error {
	if database == "" {
		return nil
	}
	view, prov, notice, err := b.acquireRole(ctx, role, database)
	if err != nil {
		return err
	}
	if view == nil {
		resp.Roles = append(resp.Roles, seam.PalaceBootstrapRoleStatus{Role: role, Database: database, Available: false, Notice: notice})
		resp.Complete = false
		return nil
	}
	defer view.Release()

	rows, err := collectMemories(ctx, view, useUpdatedAt, limit)
	if err != nil {
		return err
	}
	stubs := make([]seam.PalaceBootstrapStub, 0, len(rows))
	for _, m := range rows {
		stubs = append(stubs, stubOf(b.source, m, useUpdatedAt, withType))
	}
	assignStubs(resp, role, stubs)
	resp.Roles = append(resp.Roles, seam.PalaceBootstrapRoleStatus{Role: role, Database: database, Available: true, Provenance: prov})
	return nil
}

func assignStubs(resp *seam.PalaceBootstrapResponse, role string, stubs []seam.PalaceBootstrapStub) {
	switch role {
	case "personal":
		resp.Recent = stubs
	case "sessions":
		resp.Sessions = stubs
	case "project":
		resp.Project = stubs
	case "shared":
		resp.Shared = stubs
	case "about":
		resp.About = stubs
	}
}

// collectMemories walks the View's memories in ascending-ID order (View's own
// deterministic order), excludes archived rows, then sorts by CreatedAt or
// UpdatedAt descending with ID descending as the tiebreak, and truncates to
// limit. A negative limit is unbounded (the handoff arm looks for the previous
// one of its type).
func collectMemories(ctx context.Context, view View, useUpdatedAt bool, limit int) ([]Memory, error) {
	rows := make([]Memory, 0, view.MemoryCount())
	if err := view.EachMemory(ctx, func(m Memory) bool {
		if !m.IsArchived {
			rows = append(rows, m)
		}
		return true
	}); err != nil {
		return nil, err
	}
	sort.Slice(rows, func(i, j int) bool {
		ti, tj := rows[i].CreatedAt, rows[j].CreatedAt
		if useUpdatedAt {
			ti, tj = rows[i].UpdatedAt, rows[j].UpdatedAt
		}
		if ti.Equal(tj) {
			return rows[i].ID > rows[j].ID
		}
		return ti.After(tj)
	})
	if limit >= 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	return rows, nil
}

// stubOf returns the compact projection bootstrap uses for everything except
// the latest handoff: id, subject, one timestamp, and memory_type where
// withType asks for it.
func stubOf(source ProjectionSource, m Memory, useUpdatedAt, withType bool) seam.PalaceBootstrapStub {
	s := seam.PalaceBootstrapStub{ID: m.ID, Subject: m.Subject, WrittenBy: writtenByFor(source, memoryWriter(m))}
	if useUpdatedAt {
		s.UpdatedAt = m.UpdatedAt.UTC().Format(time.RFC3339Nano)
	} else {
		s.CreatedAt = m.CreatedAt.UTC().Format(time.RFC3339Nano)
	}
	if withType {
		s.MemoryType = m.MemoryType
	}
	return s
}

// buildHandoff bounds the handoff body to the memory operator's content-range
// vocabulary and reports id/subject/created_at alongside it.
func buildHandoff(source ProjectionSource, m Memory) *seam.PalaceBootstrapHandoff {
	content, rng := chaseHandoffRange(m.Content)
	return &seam.PalaceBootstrapHandoff{
		ID: m.ID, Subject: m.Subject,
		CreatedAt: m.CreatedAt.UTC().Format(time.RFC3339Nano),
		Content:   content, Range: rng,
		WrittenBy: writtenByFor(source, memoryWriter(m)),
	}
}

// chaseHandoffRange returns the first page of content, bounded to
// PalaceBootstrapMaxHandoffBytes at a UTF-8 boundary, plus the range metadata
// a caller needs to chase the rest through palace_memory get. SHA256 is over
// the full content, not just the returned chunk, so a caller can verify
// integrity once it has chased every page.
func chaseHandoffRange(content string) (string, seam.PalaceBootstrapContentRange) {
	sum := sha256.Sum256([]byte(content))
	digest := hex.EncodeToString(sum[:])
	total := len(content)
	max := seam.PalaceBootstrapMaxHandoffBytes

	if total <= max {
		return content, seam.PalaceBootstrapContentRange{
			MaxBytes: max, TotalBytes: total, ReturnedBytes: total, NextOffset: total,
			Complete: true, EOF: true, SHA256: digest,
		}
	}
	cut := utf8SafeCut(content, max)
	return cut, seam.PalaceBootstrapContentRange{
		MaxBytes: max, TotalBytes: total, ReturnedBytes: len(cut), NextOffset: len(cut),
		Complete: false, EOF: false, Partial: true, SHA256: digest,
	}
}

// utf8SafeCut returns the longest prefix of s that is at most max bytes and
// never splits a multi-byte rune.
func utf8SafeCut(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
