//go:build darwin

package singleinstance

import "log/slog"

func acquire(dataRoot string, log *slog.Logger, window bool) (*Holder, error) {
	return acquireUnix(dataRoot, log, window, true)
}
