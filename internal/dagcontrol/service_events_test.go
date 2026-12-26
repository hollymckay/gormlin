package dagcontrol

import (
	"bytes"

	"strings"
	"sync"
)

type eventLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *eventLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *eventLog) passes(cause string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, line := range strings.Split(l.buf.String(), "\n") {
		if strings.Contains(line, `msg=unit.end`) && strings.Contains(line, `unit_kind=dag.pass`) && strings.Contains(line, cause) {
			n++
		}
	}
	return n
}
