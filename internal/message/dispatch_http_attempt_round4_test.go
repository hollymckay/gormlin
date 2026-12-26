package message

import (
	"bytes"

	"log/slog"

	"github.com/jeffpierce/gormlin/internal/diag"
)

// pagedLog writes every record as JSON to logs and to a Recent problems ring,
// the operator's alert list, so a test sees both what every sink got and how
// many rows the operator is paged with.
func pagedLog(logs *bytes.Buffer) (*slog.Logger, *diag.Ring) {
	ring := diag.NewRing()
	h := diag.New(diag.NewRingHandler(ring), slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h.SetLevel(slog.LevelDebug)
	return slog.New(h), ring
}

// pages is the number of unit-event rows in the Recent problems ring. Flat
// records (the pacer's route cooldown WARN) are not unit events and are left
// out; they are not part of the attempt pair this counts.
func pages(ring *diag.Ring) int {
	rows, _, _, _, _ := ring.Snapshot(0, 100)
	n := 0
	for _, row := range rows {
		if row.Attrs["event_id"] != "" {
			n++
		}
	}
	return n
}
