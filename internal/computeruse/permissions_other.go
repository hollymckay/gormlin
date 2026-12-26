//go:build !darwin || !cgo

package computeruse

import "log/slog"

// OSPermissions reports every permission as held: only macOS gates computer use behind
// per-app grants.
func OSPermissions(bool) int { return permAll }

// ResetStaleOSPermissions does nothing here, for the same reason.
func ResetStaleOSPermissions(*slog.Logger) {}

// RequestOSPermissions does nothing here, for the same reason.
func RequestOSPermissions(*slog.Logger, PermissionAnswer) {}
