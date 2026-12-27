package mcpbound

import (
	"io"
	"os"
	"strconv"
	"strings"
)

// Linux proc_pid_stat(5) fields 4 and 24 follow the final parenthesis of comm.
func measure(root int) (int, int64) {
	dir, err := os.Open("/proc")
	if err != nil {
		return 0, 0
	}
	defer dir.Close()
	children := map[int][]int{}
	pages := map[int]int64{}
	for {
		names, err := dir.Readdirnames(256)
		for _, name := range names {
			pid, e := strconv.Atoi(name)
			if e != nil {
				continue
			}
			f, e := os.Open("/proc/" + name + "/stat")
			if e != nil {
				continue
			}
			b, e := io.ReadAll(io.LimitReader(f, 4096))
			f.Close()
			if e != nil {
				continue
			}
			text := string(b)
			fields := strings.Fields(text[strings.LastIndexByte(text, ')')+1:])
			if len(fields) < 22 {
				continue
			}
			parent, _ := strconv.Atoi(fields[1])
			pages[pid], _ = strconv.ParseInt(fields[21], 10, 64)
			children[parent] = append(children[parent], pid)
		}
		if err != nil {
			break
		}
	}
	pending := []int{root}
	var count int
	var rss int64
	for len(pending) > 0 {
		pid := pending[0]
		pending = pending[1:]
		if n, ok := pages[pid]; ok {
			delete(pages, pid)
			count++
			rss += n
			pending = append(pending, children[pid]...)
		}
	}
	return count, rss * int64(os.Getpagesize())
}
