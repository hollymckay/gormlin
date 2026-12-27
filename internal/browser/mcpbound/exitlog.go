//go:build linux

package mcpbound

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"time"
)

type facts struct {
	identity
	Slot int   `json:"slot"`
	Age  int64 `json:"age_s"`
	Idle int64 `json:"idle_s"`
}

func (s slot) facts(r record, now time.Time) facts {
	return facts{r.identity, s.index, max(0, int64(now.Sub(r.Started)/time.Second)), max(0, int64(now.Sub(r.Last)/time.Second))}
}
func (s slot) end(now time.Time, reason string, clean bool) error {
	return serial(s.dir, func() error {
		r, err := s.read()
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		aside := s.path(".aside")
		if err = os.Rename(s.path(".json"), aside); err != nil {
			return err
		}
		if r.Stop != "" {
			reason = r.Stop
		}
		if err = s.log(r, now, reason, clean); err != nil {
			return err
		}
		return os.Remove(aside)
	})
}
func (s slot) log(r record, now time.Time, reason string, clean bool) error {
	f, err := regular(filepath.Join(s.dir, "exits.log"), os.O_CREATE|os.O_RDWR)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err = f.Seek(0, io.SeekEnd); err != nil {
		return err
	}
	line := struct {
		facts
		At     time.Time `json:"at"`
		Reason string    `json:"reason"`
		Clean  bool      `json:"clean"`
	}{s.facts(r, now), now, reason, clean}
	if err = json.NewEncoder(f).Encode(line); err != nil {
		return err
	}
	size, err := f.Seek(0, io.SeekCurrent)
	if err != nil || size <= 1<<20 {
		return err
	}
	data := make([]byte, 1<<19)
	if _, err = f.ReadAt(data, size-int64(len(data))); err != nil {
		return err
	}
	_, tail, _ := bytes.Cut(data, []byte{'\n'})
	if _, err = f.WriteAt(tail, 0); err != nil {
		return err
	}
	return f.Truncate(int64(len(tail)))
}
