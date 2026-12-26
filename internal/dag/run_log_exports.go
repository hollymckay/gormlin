package dag

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const logExportPageSize = 100

// logExportPage reads a captured legacy prefix followed by the sidecar.
// Append-only byte offsets remain stable across separately read pages.
func (s *Store) logExportPage(r *runDoc, cursor string, limit int, cutoff int64) ([]seam.DAGLogExportReceipt, string, error) {
	legacy, offset := 0, int64(0)
	if cursor != "" {
		parts := strings.Split(cursor, ":")
		if len(parts) != 2 {
			return nil, "", fmt.Errorf("invalid log export cursor")
		}
		var err error
		legacy, err = strconv.Atoi(parts[0])
		if err != nil {
			return nil, "", fmt.Errorf("invalid log export cursor")
		}
		offset, err = strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			return nil, "", fmt.Errorf("invalid log export cursor")
		}
	}
	if legacy < 0 || legacy > len(r.LogExports) || offset < 0 || (legacy < len(r.LogExports) && offset != 0) {
		return nil, "", fmt.Errorf("invalid log export cursor")
	}
	end := min(legacy+limit, len(r.LogExports))
	rows := append([]seam.DAGLogExportReceipt(nil), r.LogExports[legacy:end]...)
	legacy = end
	if len(rows) == limit && legacy < len(r.LogExports) {
		return rows, fmt.Sprintf("%d:0", legacy), nil
	}
	var nextOffset int64
	var more bool
	err := s.readLogExportIndex(r.RunID, func(path string) error {
		// Even when the legacy page is full, inspect one index record so the
		// continuation does not claim there are no further exports.
		capacity := limit - len(rows)
		probe := capacity
		if probe == 0 {
			probe = 1
		}
		page, next, hasMore, readErr := readLogExportPage(path, r.RunID, offset, cutoff, probe, r.LogExportIndex)
		if capacity == 0 {
			if readErr != nil {
				return readErr
			}
			more = len(page) > 0
			nextOffset = offset
			return nil
		}
		rows = append(rows, page...)
		nextOffset, more = next, hasMore
		return readErr
	})
	if err != nil {
		return rows, "", err
	}
	if more {
		return rows, fmt.Sprintf("%d:%d", legacy, nextOffset), nil
	}
	return rows, "", nil
}

// RunLogExportsPage exposes bounded, oldest-first pages. The cursor is opaque
// and is valid while the run retains the same legacy receipt prefix.
func (s *Store) RunLogExportsPage(_ context.Context, runID seam.OpaqueID, cursor string, limit int) ([]seam.DAGLogExportReceipt, string, error) {
	if limit < 1 || limit > logExportPageSize {
		return nil, "", fmt.Errorf("log export page size must be 1..%d", logExportPageSize)
	}
	var rows []seam.DAGLogExportReceipt
	var next string
	err := s.read(runID, func(r *runDoc) error {
		var err error
		rows, next, err = s.logExportPage(r, cursor, limit, -1)
		return err
	})
	return rows, next, err
}

// RunLogExports returns one consistent traversal for existing catalog readers.
func (s *Store) RunLogExports(_ context.Context, runID seam.OpaqueID) ([]seam.DAGLogExportReceipt, error) {
	var captured runDoc
	if err := s.read(runID, func(r *runDoc) error {
		captured.RunID, captured.LogExportIndex = r.RunID, r.LogExportIndex
		captured.LogExports = append([]seam.DAGLogExportReceipt(nil), r.LogExports...)
		return nil
	}); err != nil {
		return nil, err
	}
	var end int64
	if err := s.readLogExportIndex(runID, func(path string) error {
		var err error
		end, err = logExportIndexEnd(path, captured.LogExportIndex)
		return err
	}); err != nil {
		return captured.LogExports, err
	}
	var out []seam.DAGLogExportReceipt
	cursor := ""
	for {
		rows, next, err := s.logExportPage(&captured, cursor, logExportPageSize, end)
		out = append(out, rows...)
		if err != nil {
			return out, err
		}
		if next == "" {
			return out, nil
		}
		if next == cursor {
			return out, fmt.Errorf("log export cursor did not advance")
		}
		cursor = next
	}
}

func (s *Store) latestLogExport(r *runDoc) (*seam.DAGLogExportReceipt, error) {
	var latest *seam.DAGLogExportReceipt
	err := s.readLogExportIndex(r.RunID, func(path string) error {
		var err error
		latest, err = readLatestLogExport(path, r.RunID, r.LogExportIndex)
		return err
	})
	if err != nil {
		return nil, err
	}
	if latest == nil && len(r.LogExports) > 0 {
		value := r.LogExports[len(r.LogExports)-1]
		latest = &value
	}
	return latest, nil
}
