package conversation

import (
	"context"
	"runtime"
	"strings"
	"sync"
)

// walkAppendContext runs append once, the first time the retained-history walk
// checks its context: the moment a reply streaming in another conversation
// lands while a work send reads every retained transcript.
type walkAppendContext struct {
	context.Context
	once   sync.Once
	append func()
}

func (c *walkAppendContext) Err() error {
	if pc, _, _, ok := runtime.Caller(1); ok {
		if fn := runtime.FuncForPC(pc); fn != nil && (strings.HasSuffix(fn.Name(), ".walkRetainedWorkHome") || strings.HasSuffix(fn.Name(), ".readIndexedWorkCommands")) {
			c.once.Do(c.append)
		}
	}
	return c.Context.Err()
}
