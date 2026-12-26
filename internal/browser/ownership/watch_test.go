package ownership

import (
	"context"
	"log/slog"

	"sync/atomic"
	"testing"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// passCounter counts the watch's own per-wake DEBUG line.
type passCounter struct{ passes atomic.Int64 }

func (c *passCounter) Enabled(context.Context, slog.Level) bool { return true }
func (c *passCounter) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "browser ownership watch pass" {
		c.passes.Add(1)
	}
	return nil
}
func (c *passCounter) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *passCounter) WithGroup(string) slog.Handler      { return c }

func newWatchedAuthority(t *testing.T) (*Authority, *passCounter) {
	t.Helper()
	counter := &passCounter{}
	log := slog.New(counter)
	db, err := homes.Open(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	a, err := New(context.Background(), NewStore(db), "target-1", 1, seam.SurfaceEndpoint{EndpointID: "endpoint-1"},
		func(context.Context, string) error { return nil }, nil, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return a, counter
}
