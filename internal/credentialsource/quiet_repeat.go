package credentialsource

import (
	"log/slog"
	"sync"

	"github.com/jeffpierce/gormlin/internal/diag"
)

// failing remembers, per key, the cause a source was last reported failing
// with. A failure that can fire on every request or retry warns once on the
// transition into that cause, logs repeats at debug, and logs recovery at info.
var failing sync.Map

// warnTransition logs msg at WARN when key first fails or changes cause, and
// at DEBUG when the same cause repeats.
func warnTransition(logger *slog.Logger, key, cause, msg string, args ...any) {
	if logger != nil && !repeatedCause(logger, key, cause, msg, args) {
		logger.Warn(msg, args...)
	}
}

// infoTransition is warnTransition for a state Gormlin handles by itself: INFO
// on the transition, written whatever the log floor, and DEBUG when the same
// cause repeats.
func infoTransition(logger *slog.Logger, key, cause, msg string, args ...any) {
	if logger != nil && !repeatedCause(logger, key, cause, msg, args) {
		diag.LogDurable(logger, msg, args...)
	}
}

// repeatedCause records cause for key and, when it is the one key already had,
// logs msg at DEBUG and reports true.
func repeatedCause(logger *slog.Logger, key, cause, msg string, args []any) bool {
	prior, ok := failing.Swap(key, cause)
	if !ok || prior != cause {
		return false
	}
	logger.Debug(msg, append(args, "repeat", true)...)
	return true
}

// noteRecovered logs recovery at INFO once, when key was last reported failing.
func noteRecovered(logger *slog.Logger, key, msg string, args ...any) {
	if prior, ok := failing.LoadAndDelete(key); ok && logger != nil {
		logger.Info(msg, append(args, "prior_cause", prior)...)
	}
}
