package inputchannel

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
)

// Sink.Place borrows the bytes until return; only "nothing placed" rules out a partial placement.
type Sink interface {
	Place(context.Context, []byte) (int, error)
}

type record struct {
	serial uint64
	hash   [32]byte
	sink   Sink
	limit  int
	done   chan struct{}
	stop   func()
	active *stream
}

func (c *Channel) Issue(sink Sink, maxText int) (string, func() bool, error) {
	if maxText < 1 || maxText > maxBytes {
		return "", nil, errors.New(messages[tooLarge])
	}
	if sink == nil {
		return "", nil, errors.New(unavailable)
	}
	t := ticket{path: c.path, pin: c.pin}
	rand.Read(t.token[:])
	r := &record{sink: sink, limit: maxText, hash: sha256.Sum256(t.token[:]), done: make(chan struct{})}
	c.mu.Lock()
	if c.closed || c.tickets[r.hash] != nil {
		c.mu.Unlock()
		return "", nil, errors.New(unavailable)
	}
	if len(c.tickets) >= maxTickets {
		c.mu.Unlock()
		return "", nil, errors.New(fullText)
	}
	c.serial++
	r.serial = c.serial
	timer, stop := c.clock(life)
	r.stop = stop
	c.tickets[r.hash] = r
	c.mu.Unlock()
	c.emit(Event{Kind: issued, Serial: r.serial})
	go func() {
		select {
		case <-timer:
			c.expire(r)
		case <-r.done:
		}
	}()
	return t.encode(), func() bool { return c.cancel(r) }, nil
}

// The caller holds mu through removal and publication of the winning stream.
func (c *Channel) remove(r *record) bool {
	if r == nil || c.tickets[r.hash] != r {
		return false
	}
	delete(c.tickets, r.hash)
	close(r.done)
	r.stop()
	return true
}

func (c *Channel) expire(r *record) {
	c.mu.Lock()
	won := c.remove(r)
	c.mu.Unlock()
	if won {
		c.emit(Event{Kind: expired, Serial: r.serial})
	}
}

func (c *Channel) grant(s *stream, token [tokenSize]byte) bool {
	hash := sha256.Sum256(token[:])
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.tickets[hash]
	if c.closed || !c.remove(r) {
		return false
	}
	r.active = s
	s.record = r
	c.waiting--
	return true
}

func (c *Channel) cancel(r *record) bool {
	c.mu.Lock()
	won := c.remove(r)
	s := r.active
	c.mu.Unlock()
	if s != nil {
		won = s.abort(cancelled)
	}
	if won {
		c.emit(Event{Kind: cancelEvent, Serial: r.serial, Code: cancelled})
	}
	return won
}
