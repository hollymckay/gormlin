package dagcontrol

import (
	"strings"
)

func (l *eventLog) unitLines(kind string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var lines []string
	for _, line := range strings.Split(l.buf.String(), "\n") {
		if strings.Contains(line, `msg=unit.end`) && strings.Contains(line, "unit_kind="+kind+" ") {
			lines = append(lines, line)
		}
	}
	return lines
}
