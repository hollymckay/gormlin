package conversation

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// FindOperationOutcome is the outcome on the result line of an operation, in
// the read window of an active conversation whose lines named the operation
// in this process (work_command_index.go). An operation it does not find is
// not known.
func (f *TranscriptFiles) FindOperationOutcome(ctx context.Context, operationID string) (string, time.Time, bool, error) {
	if operationID == "" {
		return "", time.Time{}, false, nil
	}
	for _, id := range workCommandIndexFor(f).names(indexKey{operation: true, id: seam.OpaqueID(operationID)}) {
		if _, err := os.Stat(filepath.Join(f.root, transcriptFileName(id))); err != nil {
			continue // archived or deleted since
		}
		results, _, _, err := f.TerminalResults(ctx, id)
		if err != nil {
			return "", time.Time{}, false, err
		}
		for _, line := range results {
			if line.OperationID != operationID {
				continue
			}
			var result struct {
				Outcome string `json:"outcome"`
			}
			if err := json.Unmarshal(line.Result, &result); err != nil {
				return "", time.Time{}, false, err
			}
			if result.Outcome != "" {
				return result.Outcome, line.At, true, nil
			}
		}
	}
	return "", time.Time{}, false, nil
}
