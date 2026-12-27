//go:build linux

package mcpbound

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"syscall"
	"time"
)

func Status(home func(int) (string, error), now time.Time, out io.Writer) error {
	dir, err := admission(home)
	if err != nil {
		return err
	}
	type live struct {
		facts
		Count int   `json:"process_count"`
		RSS   int64 `json:"rss_bytes"`
	}
	var list []live
	err = serial(dir, func() error {
		for i := range slots {
			s := slot{dir, i}
			lock, err := s.lock()
			if err == nil {
				lock.Close()
				continue
			}
			if !errors.Is(err, syscall.EWOULDBLOCK) {
				return err
			}
			r, err := s.read()
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return err
			}
			list = append(list, live{facts: s.facts(r, now)})
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, v := range list {
		v.Count, v.RSS = measure(v.Engine)
		if err = json.NewEncoder(out).Encode(v); err != nil {
			return err
		}
	}
	return nil
}
