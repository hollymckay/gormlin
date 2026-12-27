package usagelog

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// FindBilling streams durable history, retaining only the last matching report.
// Unlike startup replay it includes older months: cache eviction is not deletion.
// Serialize with appends so a live write cannot appear as a torn record.
func (l *Log) FindBilling(match func(seam.BillingReport) bool) (seam.BillingReport, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var found seam.BillingReport
	ok := false
	// On Windows List may classify a non-directory as missing. Only an
	// actually absent history directory is an empty history.
	path, err := l.files.Path("usage")
	if err != nil {
		return found, false, err
	}
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return found, false, nil
	}
	if err != nil {
		return found, false, err
	}
	if !info.IsDir() {
		return found, false, fmt.Errorf("billing history path is not a directory")
	}
	names, err := l.files.List("usage", ".jsonl")
	if err != nil {
		return found, false, err
	}
	for _, name := range names {
		torn, err := l.readReplayLines("usage/"+name, func(raw []byte) error {
			var line Line
			if err := json.Unmarshal(raw, &line); err != nil {
				return err
			}
			if line.Kind == "" || (line.Kind == KindBilling && (line.Billing == nil || line.Billing.ID == "")) {
				return fmt.Errorf("billing history contains malformed record in %s", name)
			}
			if line.Kind == KindBilling && line.Billing != nil && match(*line.Billing) {
				found, ok = *line.Billing, true
			}
			return nil
		})
		if err != nil {
			return seam.BillingReport{}, false, err
		}
		if torn != nil {
			return seam.BillingReport{}, false, fmt.Errorf("billing history contains torn record in %s", name)
		}
	}
	return found, ok, nil
}
