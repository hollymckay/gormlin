package credentialsource

import (
	"context"
	"log/slog"
	"sync"
)

// failing remembers, per key, the cause a source was last reported failing
// with. A failure that can fire on every request or retry warns once on the
// transition into that cause, logs repeats at debug, and logs recovery at info.
var failing sync.Map

// warnTransition logs msg at WARN when key first fails or changes cause, and
// at DEBUG when the same cause repeats.
func warnTransition(logger *slog.Logger, key, cause, msg string, args ...any) {
	logTransition(logger, slog.LevelWarn, key, cause, msg, args...)
}

// infoTransition is warnTransition for a state Gormlin handles by itself: INFO
// on the transition, DEBUG when the same cause repeats.
func infoTransition(logger *slog.Logger, key, cause, msg string, args ...any) {
	logTransition(logger, slog.LevelInfo, key, cause, msg, args...)
}

func logTransition(logger *slog.Logger, level slog.Level, key, cause, msg string, args ...any) {
	if logger == nil {
		return
	}
	if prior, ok := failing.Swap(key, cause); ok && prior == cause {
		level = slog.LevelDebug
		args = append(args, "repeat", true)
	}
	logger.Log(context.Background(), level, msg, args...)
}

// noteRecovered logs recovery at INFO once, when key was last reported failing.
func noteRecovered(logger *slog.Logger, key, msg string, args ...any) {
	if prior, ok := failing.LoadAndDelete(key); ok && logger != nil {
		logger.Info(msg, append(args, "prior_cause", prior)...)
	}
}
