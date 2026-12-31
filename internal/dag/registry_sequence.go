package dag

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
)

// A cursor cannot be allocated from the recovery set: the largest prior
// sequence may already have left it. Reserve before writing the run, so a
// failed write or a crash can leave a gap but never reuse a published cursor.
// The old allocator started at one; use Unix milliseconds as a floor at
// upgrade (well within an exact JS number), then honor the saved watermark
// even if the clock steps back. Both kinds share this monotonic namespace.
const cursorPath = "dag-recovery/sequence.json"

var cursorMu sync.Mutex // also orders multiple stores for a profile in one host

func readSequence(files *filestore.Store) (int64, error) {
	var high int64
	err := files.ReadJSON(cursorPath, &high)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, fmt.Errorf("dag: read sequence: %w", err)
	}
	if high < 0 || high >= 1<<53-1 {
		return 0, errors.New("dag: invalid sequence watermark")
	}
	return high, nil
}

// Offline upgrade has exclusive ownership. Neither a restored run nor an
// old hold may have a cursor above the next reservation.
func seedSequence(files *filestore.Store, r *runDoc) error {
	high, err := readSequence(files)
	if err != nil {
		return err
	}
	top := r.Sequence
	for _, h := range r.Holds {
		top = max(top, h.Sequence)
	}
	if top <= high {
		return nil
	}
	if top >= 1<<53-1 {
		return errors.New("dag: invalid legacy sequence")
	}
	return files.WriteJSON(cursorPath, top)
}

func (s *Store) nextSequence() (int64, error) {
	cursorMu.Lock()
	defer cursorMu.Unlock()
	high, err := readSequence(s.homes.Files)
	if err != nil {
		return 0, err
	}
	next := max(time.Now().UnixMilli(), high+1)
	if err := s.homes.Files.WriteJSON(cursorPath, next); err != nil {
		return 0, fmt.Errorf("dag: reserve sequence: %w", err)
	}
	return next, nil
}
