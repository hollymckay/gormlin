package inputchannel

import (
	"crypto/tls"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
)

type Channel struct {
	path     string
	pin      [32]byte
	cfg      *tls.Config
	listener *net.UnixListener
	emit     func(Event)
	clock    clock
	mu       sync.Mutex
	serial   uint64
	closed   bool
	closing  chan struct{}
	waiting  int
	tickets  map[[32]byte]*record
	open     map[*stream]bool
}

func Open(parent string, events func(Event)) (*Channel, error) {
	return listen(parent, events, after)
}

func listen(parent string, events func(Event), clock clock) (*Channel, error) {
	if len(parent) > maxPath-pathOverhead {
		return nil, errors.New(pathText)
	}
	if !filepath.IsAbs(parent) {
		return nil, errors.New(unavailable)
	}
	cfg, pin, err := identity()
	if err != nil {
		return nil, errors.New(unavailable)
	}
	dir, err := os.MkdirTemp(parent, "gormlin-input-")
	if err != nil {
		return nil, errors.New(unavailable)
	}
	path := dir + string(os.PathSeparator) + "s"
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, errors.New(unavailable)
	}
	l.SetUnlinkOnClose(false)
	if events == nil {
		events = func(Event) {}
	}
	c := &Channel{path: path, pin: pin, cfg: cfg, listener: l, emit: events, clock: clock, closing: make(chan struct{}), tickets: make(map[[32]byte]*record), open: make(map[*stream]bool)}
	go c.accept()
	return c, nil
}

func (c *Channel) Close() {
	c.mu.Lock()
	if !c.closed {
		c.closed = true
		close(c.closing)
	}
	c.listener.Close()
	for s := range c.open {
		s.abort(cancelled)
		s.raw.Close()
	}
	var left []*record
	for _, r := range c.tickets {
		left = append(left, r)
	}
	c.mu.Unlock()
	for _, r := range left {
		c.cancel(r)
	}
}

func (c *Channel) accept() {
	for {
		raw, err := c.listener.AcceptUnix()
		if err != nil {
			c.mu.Lock()
			closed := c.closed
			c.mu.Unlock()
			if closed {
				return
			}
			// Arm before reporting, so an observer of the event finds the wait in place.
			timer, stop := c.clock(acceptWait)
			c.emit(Event{Kind: acceptFailed})
			select {
			case <-timer:
			case <-c.closing:
			}
			stop()
			continue
		}
		c.mu.Lock()
		if c.closed || len(c.open) >= slots || c.waiting >= pending {
			c.mu.Unlock()
			raw.Close()
			c.emit(Event{Kind: shed})
			continue
		}
		s := &stream{Channel: c, raw: raw, conn: tls.Server(raw, c.cfg)}
		c.open[s] = true
		c.waiting++
		c.mu.Unlock()
		expired := false
		stop := c.clock.arm(admission, func() { expired = true; raw.Close() })
		go s.serve(func() bool { stop(); return expired })
	}
}

func (s *stream) serve(stop func() bool) {
	c := s.Channel
	bad := false
	defer func() {
		s.raw.Close()
		c.mu.Lock()
		delete(c.open, s)
		if s.record == nil {
			c.waiting--
		} else {
			s.record.active = nil
		}
		c.mu.Unlock()
		if bad {
			c.emit(Event{Kind: handshakeFailed})
		}
	}()
	c.emit(Event{Kind: accepted})
	var token [tokenSize]byte
	err := s.conn.Handshake()
	state := s.conn.ConnectionState()
	if err == nil && !state.DidResume && state.NegotiatedProtocol == protocol {
		_, err = io.ReadFull(s.conn, token[:])
	} else if err == nil {
		err = errors.New(noKey)
	}
	if stop() || err != nil {
		bad = true
		return
	}
	if !c.grant(s, token) {
		s.write(refused, 0)
		c.emit(Event{Kind: refuseEvent, Code: refused})
		return
	}
	s.run()
}
