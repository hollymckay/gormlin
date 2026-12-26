package dag

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// The index is an append-only job sidecar. The jobfiles placement lock keeps
// reads and appends ordered with archive, unarchive, and deletion.
func (s *Store) withLogExportIndex(run seam.OpaqueID, fn func(string) error) error {
	jobs, err := s.jobs()
	if err != nil {
		return err
	}
	return jobs.WithSidecarPath(string(run), jobfiles.DAGLogExportsExt, fn)
}

// readLogExportIndex is withLogExportIndex for a callback that only reads.
func (s *Store) readLogExportIndex(run seam.OpaqueID, fn func(string) error) error {
	jobs, err := s.jobs()
	if err != nil {
		return err
	}
	return jobs.WithSidecarPathReadOnly(string(run), jobfiles.DAGLogExportsExt, fn)
}

func ensureLogExportIndex(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	err = f.Sync()
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

// appendLogExport appends one receipt line. A final line left unterminated by
// an interrupted write is closed with a newline first, so it stays one
// unreadable line that readers skip; closedTail reports that it happened.
func appendLogExport(path string, receipt seam.DAGLogExportReceipt) (closedTail bool, err error) {
	raw, err := json.Marshal(receipt)
	if err != nil {
		return false, err
	}
	if len(raw) > filestore.MaxLineBytes {
		return false, fmt.Errorf("log export index record exceeds the line bound")
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		return false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return false, err
	}
	if info.Size() > 0 {
		var last [1]byte
		if _, err = f.ReadAt(last[:], info.Size()-1); err != nil {
			return false, err
		}
		if last[0] != '\n' {
			raw, closedTail = append([]byte{'\n'}, raw...), true
		}
	}
	if _, err = f.Seek(0, io.SeekEnd); err != nil {
		return closedTail, err
	}
	if _, err = f.Write(append(raw, '\n')); err != nil {
		return closedTail, err
	}
	return closedTail, f.Sync()
}

// readLogExportPage uses a byte cursor, so the index is never loaded whole.
// A line that does not decode to a receipt, and an unterminated final line,
// are skipped.
func readLogExportPage(path string, _ seam.OpaqueID, offset, cutoff int64, limit int, required bool) ([]seam.DAGLogExportReceipt, int64, bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) && !required {
		if offset != 0 {
			return nil, 0, false, fmt.Errorf("log export cursor is outside the index")
		}
		return nil, 0, false, nil
	}
	if err != nil {
		return nil, 0, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, 0, false, err
	}
	end := info.Size()
	if cutoff >= 0 {
		if cutoff > end {
			return nil, 0, false, fmt.Errorf("log export index was shortened during observation")
		}
		end = cutoff
	}
	if offset < 0 || offset > end {
		return nil, 0, false, fmt.Errorf("log export cursor is outside the index")
	}
	if offset > 0 {
		var previous [1]byte
		if _, err = f.ReadAt(previous[:], offset-1); err != nil || previous[0] != '\n' {
			return nil, 0, false, fmt.Errorf("log export cursor is not a record boundary")
		}
	}
	if _, err = f.Seek(offset, io.SeekStart); err != nil {
		return nil, 0, false, err
	}
	reader := bufio.NewReaderSize(io.LimitReader(f, end-offset), 64<<10)
	rows := make([]seam.DAGLogExportReceipt, 0, limit)
	next := offset
	for len(rows) < limit {
		line, readErr := readLogExportLine(reader)
		if errors.Is(readErr, io.EOF) && len(line) == 0 {
			return rows, next, false, nil
		}
		if readErr != nil {
			return rows, next, false, readErr
		}
		next += int64(len(line)) + 1
		var receipt seam.DAGLogExportReceipt
		if json.Unmarshal(line, &receipt) != nil || receipt.CommandID == "" || receipt.ReceiptID == "" || receipt.Digest == "" {
			continue
		}
		rows = append(rows, receipt)
	}
	_, err = reader.Peek(1)
	if errors.Is(err, io.EOF) {
		return rows, next, false, nil
	}
	if err != nil {
		return rows, next, false, err
	}
	return rows, next, true, nil
}

// logExportIndexEnd freezes the byte boundary before a catalog read.
func logExportIndexEnd(path string, required bool) (int64, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) && !required {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// readLatestLogExport reads only the final complete record for the run
// header; an unterminated or undecodable final line gives no latest export.
func readLatestLogExport(path string, _ seam.OpaqueID, required bool) (*seam.DAGLogExportReceipt, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) && !required {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return nil, err
	}
	end, err := lastNewline(f, info.Size())
	if err != nil || end < 0 {
		return nil, err
	}
	start, err := lastNewline(f, end)
	if err != nil {
		return nil, err
	}
	start++
	if end-start > filestore.MaxLineBytes {
		return nil, fmt.Errorf("log export index record exceeds the line bound")
	}
	buf := make([]byte, end-start)
	if _, err = f.ReadAt(buf, start); err != nil {
		return nil, err
	}
	var receipt seam.DAGLogExportReceipt
	if json.Unmarshal(buf, &receipt) != nil || receipt.Digest == "" {
		return nil, nil
	}
	return &receipt, nil
}

// lastNewline is the offset of the last '\n' before end, searched back at
// most one line bound; -1 when there is none.
func lastNewline(f *os.File, end int64) (int64, error) {
	limit := max(end-int64(filestore.MaxLineBytes)-1, 0)
	for pos := end; pos > limit; {
		from := max(pos-4096, limit)
		part := make([]byte, pos-from)
		if _, err := f.ReadAt(part, from); err != nil {
			return -1, err
		}
		if i := bytes.LastIndexByte(part, '\n'); i >= 0 {
			return from + int64(i), nil
		}
		pos = from
	}
	return -1, nil
}

// readLogExportLine reads one terminated line; an unterminated final line
// reads as the end of the index.
func readLogExportLine(reader *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := reader.ReadSlice('\n')
		line = append(line, part...)
		if len(line) > filestore.MaxLineBytes+1 {
			return nil, fmt.Errorf("log export index record exceeds the line bound")
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) {
			return nil, io.EOF
		}
		if err != nil {
			return nil, err
		}
		return line[:len(line)-1], nil
	}
}
