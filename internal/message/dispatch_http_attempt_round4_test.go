package message

import (
	"bytes"

	"log/slog"

	"github.com/jeffpierce/gormlin/internal/diag"
)

// pagedLog writes every record as JSON to logs, through the diagnostic
// handler so the level and module floor apply as they do in the host.
func pagedLog(logs *bytes.Buffer) *slog.Logger {
	h := diag.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h.SetLevel(slog.LevelDebug)
	return slog.New(h)
}
