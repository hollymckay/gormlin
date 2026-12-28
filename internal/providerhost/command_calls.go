package providerhost

import (
	"errors"
	"sync"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// rememberedAnswers bounds the answers commandCalls keeps after their call ended.
const rememberedAnswers = 16

var errNoCommandAnswer = errors.New("the first call of this command ended without an answer")

// commandCalls runs each command once. A page whose connection dropped before the answer came sends
// the same command again on its next connection: a sign-in that still waits for the person goes on, in
// the browser page it already opened, and one that ended meanwhile gives its answer again.
// A new attempt therefore needs a new command ID.
type commandCalls[T any] struct {
	mu       sync.Mutex
	calls    map[seam.OpaqueID]*commandCall[T]
	answered []seam.OpaqueID // oldest first, at most rememberedAnswers
}

type commandCall[T any] struct {
	done  chan struct{}
	reply T
	err   error
}

// do answers a repeat with what the first call answers. A repeat needs no context of its own: a cancel
// goes by the command ID, and like a shutdown it ends the first call.
func (c *commandCalls[T]) do(id seam.OpaqueID, run func() (T, error)) (T, error) {
	c.mu.Lock()
	if first := c.calls[id]; first != nil {
		c.mu.Unlock()
		<-first.done
		return first.reply, first.err
	}
	call := &commandCall[T]{done: make(chan struct{}), err: errNoCommandAnswer}
	if c.calls == nil {
		c.calls = map[seam.OpaqueID]*commandCall[T]{}
	}
	c.calls[id] = call
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.answered) == rememberedAnswers {
			delete(c.calls, c.answered[0])
			c.answered = c.answered[1:]
		}
		c.answered = append(c.answered, id)
		close(call.done)
	}()
	call.reply, call.err = run()
	return call.reply, call.err
}
