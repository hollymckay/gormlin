package usagelog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// ReplayCharges serializes all months with appends; discard visited evidence on error.
func (l *Log) ReplayCharges(visit func(seam.SubscriptionChargeEvidence)) error {
	return l.scanCharges(func(line Line) { visit(*line.Charge) })
}

func (l *Log) scanCharges(visit func(Line)) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	// On Windows List may treat a non-directory as missing.
	path, err := l.files.Path("usage")
	if err != nil {
		return err
	}
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("charge history path is not a directory")
	}
	names, err := l.files.List("usage", ".jsonl")
	if err != nil {
		return err
	}
	skipped := 0
	defer func() {
		if skipped > 0 {
			l.log.Warn("usage: unreadable non-charge records", "skipped", skipped)
		}
	}()
	damaged := func(raw []byte) error {
		if bytes.Contains(raw, []byte(`"charge"`)) {
			return errors.New("malformed charge history record")
		}
		skipped++
		return nil
	}
	for _, name := range names {
		torn, err := l.readReplayLines("usage/"+name, func(raw []byte) error {
			var line Line
			if err := json.Unmarshal(raw, &line); err != nil || line.Kind == "" {
				return damaged(raw)
			}
			if line.Kind != KindCharge {
				return nil
			}
			if line.Charge == nil || line.Charge.EvidenceID == "" {
				return errors.New("malformed charge history record")
			}
			visit(line)
			return nil
		})
		if err == nil && torn != nil {
			err = damaged(torn)
		}
		if err != nil {
			return fmt.Errorf("read charge history in %s: %w", name, err)
		}
	}
	return nil
}
