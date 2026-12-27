package inputchannel

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"io"
	"net"
	"sync"
	"unicode/utf8"
)

type stream struct {
	*Channel
	raw     *net.UnixConn
	conn    *tls.Conn
	record  *record
	mu      sync.Mutex
	stopped byte
	entered bool
}

func (s *stream) abort(code byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entered || s.stopped != 0 {
		return false
	}
	s.stopped = code
	if code == timedOut {
		s.raw.CloseRead()
	} else {
		s.raw.Close()
	}
	return true
}

func (s *stream) write(code byte, n int) error {
	defer s.clock.arm(grantLimit, func() { s.raw.Close() })()
	return respond(s.conn, code, n)
}

func (s *stream) run() {
	r := s.record
	timeout := func() { s.abort(timedOut) }
	stop := s.clock.arm(streamLimit, timeout)
	s.emit(Event{Kind: grantEvent, Serial: r.serial, Code: granted})
	buf := make([]byte, r.limit)
	defer clear(buf)
	code, total := byte(cancelled), 0
	if s.write(granted, 0) == nil {
		code, total = s.gather(buf, timeout)
	}
	stop()
	s.mu.Lock()
	if s.stopped != 0 {
		code = s.stopped
	} else if code == placed {
		s.entered = true
	} else {
		s.stopped = code
	}
	s.mu.Unlock()
	if code == cancelled {
		s.emit(Event{Kind: cut, Serial: r.serial, Code: code, Bytes: total})
		return
	}
	if code != placed {
		s.finish(code, total, 0)
		return
	}
	s.place(buf[:total:total])
}

func (s *stream) gather(buf []byte, timeout func()) (byte, int) {
	total := 0
	for {
		stop := s.clock.arm(idle, timeout)
		code, n := s.readPiece(buf[total:])
		stop()
		if code != placed {
			return code, total
		}
		if n == 0 {
			if total == 0 {
				return malformed, 0
			}
			return placed, total
		}
		total += n
		s.emit(Event{Kind: gathered, Serial: s.record.serial, Bytes: n})
	}
}

func (s *stream) readPiece(dst []byte) (byte, int) {
	var h [4]byte
	if _, err := io.ReadFull(s.conn, h[:]); err != nil {
		return cancelled, 0
	}
	n := binary.BigEndian.Uint32(h[:])
	if n > piece {
		return malformed, 0
	}
	if int(n) > len(dst) {
		return tooLarge, 0
	}
	if _, err := io.ReadFull(s.conn, dst[:n]); err != nil {
		return cancelled, 0
	}
	if !utf8.Valid(dst[:n]) {
		return notUTF8, 0
	}
	return placed, int(n)
}

func (s *stream) finish(code byte, total, n int) {
	kind := failed
	if code == placed {
		kind = placeEvent
	}
	s.write(code, n)
	s.emit(Event{Kind: kind, Serial: s.record.serial, Code: code, Bytes: total, Characters: n})
}

func (s *stream) place(text []byte) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	timer, stop := s.clock(sinkLimit)
	defer stop()
	result := make(chan reply, 1)
	go func() {
		n, err := s.record.sink.Place(ctx, text)
		clear(text)
		if err != nil || n < 0 {
			code := byte(unconfirmed)
			if err != nil && err.Error() == noPlacement {
				code = nothing
			}
			result <- reply{code: code}
			return
		}
		result <- reply{placed, uint64(n)}
	}()
	select {
	case got := <-result:
		s.finish(got.code, len(text), int(got.count))
	case <-timer:
		cancel()
		s.finish(unconfirmed, len(text), 0)
		s.raw.Close()
		<-result
	}
}
