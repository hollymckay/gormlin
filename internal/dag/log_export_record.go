package dag

import (
	"context"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// findLogExportLocked finds an exact command in both legacy and indexed data;
// when one command has more than one receipt, the newest is the answer.
func (s *Store) findLogExportLocked(r *runDoc, command seam.OpaqueID) (seam.DAGLogExportReceipt, bool, error) {
	var found seam.DAGLogExportReceipt
	cursor := ""
	for {
		rows, next, err := s.logExportPage(r, cursor, logExportPageSize, -1)
		if err != nil {
			return found, false, err
		}
		for _, row := range rows {
			if row.CommandID != command {
				continue
			}
			found = row
		}
		if next == "" {
			return found, found.ReceiptID != "", nil
		}
		if next == cursor {
			return found, false, fmt.Errorf("log export cursor did not advance")
		}
		cursor = next
	}
}

func (s *Store) findLogExport(ctx context.Context, run, command seam.OpaqueID) (seam.DAGLogExportReceipt, bool, error) {
	var out seam.DAGLogExportReceipt
	var found bool
	err := s.read(run, func(r *runDoc) error { var err error; out, found, err = s.findLogExportLocked(r, command); return err })
	return out, found, err
}

// keepLogExport marks the index before appending the first record, so a
// missing sidecar after a successful append is never mistaken for no exports.
// A retry after an uncertain append returns the exact retained receipt.
func (s *Store) keepLogExport(receipt seam.DAGLogExportReceipt) (seam.DAGLogExportReceipt, error) {
	var notices []func()
	defer func() {
		original := recover()
		defer func() {
			if original != nil {
				panic(original)
			}
		}()
		flushRunNotices(&notices)
	}()
	if err := s.loadRegistry(&notices); err != nil {
		return seam.DAGLogExportReceipt{}, err
	}
	rl := s.runLock(receipt.RunID)
	rl.Lock()
	defer rl.Unlock()
	s.mu.Lock()
	row := s.reg.runs[receipt.RunID]
	s.mu.Unlock()
	if row == nil {
		return seam.DAGLogExportReceipt{}, invalid("run_missing", "The DAG run does not exist.")
	}
	r, _, err := s.readIndexedRun(receipt.RunID, row)
	if err != nil {
		return seam.DAGLogExportReceipt{}, err
	}
	prior, found, err := s.findLogExportLocked(r, receipt.CommandID)
	if err != nil {
		return seam.DAGLogExportReceipt{}, err
	}
	if found {
		return prior, nil
	}
	if !r.LogExportIndex {
		if err = s.withLogExportIndex(receipt.RunID, ensureLogExportIndex); err != nil {
			return seam.DAGLogExportReceipt{}, err
		}
		updated, cloneErr := cloneRun(r)
		if cloneErr != nil {
			return seam.DAGLogExportReceipt{}, cloneErr
		}
		updated.LogExportIndex = true
		if err = s.persistDeferred(updated, &notices); err != nil {
			return seam.DAGLogExportReceipt{}, err
		}
		s.mu.Lock()
		s.reg.runs[receipt.RunID] = liveRunHeader(updated)
		s.mu.Unlock()
		r = updated
	}
	closedTail := false
	if err = s.withLogExportIndex(receipt.RunID, func(path string) (appendErr error) {
		closedTail, appendErr = appendLogExport(path, receipt)
		return appendErr
	}); err != nil {
		return seam.DAGLogExportReceipt{}, err
	}
	if closedTail {
		s.log.Info("dag.run.log_export_tail_closed", "module", "dag", "run_id", receipt.RunID, "command_id", receipt.CommandID,
			"effect", "an unterminated earlier index line was closed with a newline and is skipped by readers")
	}
	s.mu.Lock()
	s.reg.catalog++
	s.mu.Unlock()
	if jobs, err := s.jobs(); err == nil {
		notices = append(notices, func() { jobs.SidecarChanged(kindDAG) })
	}
	notices = append(notices, func() {
		s.log.Info("dag.run.log_export_kept", "module", "dag", "run_id", receipt.RunID, "command_id", receipt.CommandID,
			"receipt_id", receipt.ReceiptID, "run_revision", receipt.RunRevision, "digest", receipt.Digest, "effect", "export indexed")
	})
	return receipt, nil
}
