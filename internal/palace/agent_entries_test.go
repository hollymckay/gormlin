package palace

import (
	"context"

	"log/slog"
	"path/filepath"

	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func agentEntriesStore(t *testing.T) (*Store, context.Context) {
	t.Helper()
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "palace"), "main", slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.EnsureAgentsDatabase(ctx); err != nil {
		t.Fatal(err)
	}
	return s, ctx
}

func saveAgentEntry(t *testing.T, s *Store, ctx context.Context, memoryType, subject, content string) int64 {
	t.Helper()
	saved, err := s.Set(ctx, AgentsDatabase, seam.PalaceMemory{MemoryType: memoryType, Subject: subject, Content: content})
	if err != nil {
		t.Fatal(err)
	}
	return saved.ID
}
