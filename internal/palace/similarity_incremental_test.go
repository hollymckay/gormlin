package palace

// similarity_incremental_test.go — regression support for Option C (Jeff
// 2026-12-01 12:45 PT): the similarity projection is kept current per write
// (no full rebuild after an edit, archive or supersession), archived and
// superseded memories never enter the candidate set, and a policy change is
// the one thing that rebuilds. Real temporary Store; vectors written through
// the same snapshot path EmbedMemory uses.

import (
	"bytes"

	"strings"
	"sync"
)

type simcLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *simcLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *simcLogBuffer) count(substr string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Count(b.buf.String(), substr)
}
