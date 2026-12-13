package conversation

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"time"
)

func transcriptReadAtError(n, want int, err error) error {
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if n != want {
		return io.ErrUnexpectedEOF
	}
	return nil
}

// transcriptLineAt reads the envelope timestamp without decoding its message
// body, so forward gzip streams can pass older lines without parsing them.
func transcriptLineAt(raw []byte) (time.Time, bool) {
	key := bytes.Index(raw, []byte(`"at":`))
	if key < 0 {
		return time.Time{}, false
	}
	value := raw[key+5:]
	for len(value) > 0 && (value[0] == ' ' || value[0] == '\t') {
		value = value[1:]
	}
	if len(value) == 0 || value[0] != '"' {
		return time.Time{}, false
	}
	end := bytes.IndexByte(value[1:], '"')
	if end < 0 {
		return time.Time{}, false
	}
	var at time.Time
	if json.Unmarshal(value[:end+2], &at) != nil {
		return time.Time{}, false
	}
	return at, true
}
