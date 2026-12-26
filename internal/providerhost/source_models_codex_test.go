package providerhost

// Value-level cover for the codex arm of gormlin.source-models.v1: what the
// catalog becomes on the wire, and what each failure becomes in the closed
// cause vocabulary. The app-server itself is covered through a scripted stdio
// transport in internal/provider/codex/appserver/model_list_test.go; the real
// executable is exercised by source_models_codex_host_test.go.

import (
	"io"
	"log/slog"
)

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelDebug}))
}
