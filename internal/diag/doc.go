// Package diag owns Gormlin's diagnostic surface: the log/slog handler that
// filters records by registered module name and the live `--debug` selection,
// plus the bounded recent problem ring used by host diagnostics, which keeps a
// WARN or ERROR record only when it carries a person_can sentence. Its contract is
// that needing to read source to diagnose an
// ordinary issue is a smell, that a diagnostic is answerable from host-owned
// state while an executor is wedged, and that logging follows the standard
// ladder TRACE < DEBUG < INFO < WARN < ERROR (default WARN, live-configurable;
// see Handler.admit) with named debug modules reaching DEBUG at any level.
// Rolled log segments are kept for the configured age and budget at every level. It builds the
// filtering slog.Handler every other leaf logs through, using
// seam.LogKeyModule, seam.LogKeyOperationID, and seam.LogKeyTraceID. diaghost
// projects live host-owned values through named seam sections.
//
// Debug module name: seam.ModuleDiag. This package implements no seam
// interface; it provides a slog.Handler and the ring shared with diaghost.
package diag
