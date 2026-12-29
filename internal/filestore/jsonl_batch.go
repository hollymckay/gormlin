package filestore

import (
	"encoding/json"
	"fmt"
)

// AppendJSONLBatch encodes all rows before opening the file and writes them
// with one append and sync. The batch, including newlines, fits in the same
// byte bound as one maximum-size line. A failed write can leave complete rows
// and a torn tail. On uncertainty the owner must reconcile the durable prefix
// before retrying or writing behind it.
func AppendJSONLBatch[T any](s *Store, rel string, rows []T) (uncertain bool, err error) {
	var batch []byte
	for _, row := range rows {
		data, err := encodeJSONLLine(rel, row)
		if err != nil {
			return false, err
		}
		if len(batch)+len(data)+1 > MaxLineBytes+1 {
			return false, fmt.Errorf("%s batch exceeds the %d-byte append bound", rel, MaxLineBytes+1)
		}
		batch = append(batch, data...)
		batch = append(batch, '\n')
	}
	return s.appendJSONL(rel, batch, new(int64))
}

func encodeJSONLLine(rel string, v any) ([]byte, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encode %s line: %w", rel, err)
	}
	if len(data) > MaxLineBytes {
		return nil, fmt.Errorf("%s line would be %d bytes, over the %d-byte line bound", rel, len(data), MaxLineBytes)
	}
	return data, nil
}
