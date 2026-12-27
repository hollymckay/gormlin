// Gormlin-native; nothing ported.
//
// browser_takeover_frames.go composes the takeover page and its frame stream
// on the takeover listener: GET /takeover serves a credential prompt that
// admits nothing, and the prompt's WebSocket upgrade on /frames carries the
// ticket in its URL and the credential beside a fixed subprotocol, so the listener's
// admit runs once before protocols switch. One viewer then gets the admitted
// page's retained paint as JPEGs: one write in flight and one pending frame,
// which the newest paint replaces.
package main

// browser_takeover_frames_stream.go covers live frame streams.

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jeffpierce/gormlin/internal/browser/cef"
)

// takeoverStream is one admitted viewer's socket and its workers.
type takeoverStream struct {
	f      *takeoverFrames
	conn   *websocket.Conn
	viewer *takeoverViewer
	source takeoverFrameSource
	ctx    context.Context
	cancel context.CancelFunc
	ending sync.Once
	done   chan struct{} // closed after the workers joined and the claim was released

	mu      sync.Mutex
	pending []byte        // the newest encoded frame not yet written
	wake    chan struct{} // capacity 1: a pending frame is waiting
}

// start activates the viewer; a listener already closing gets no stream.
func (f *takeoverFrames) start(conn *websocket.Conn, viewer *takeoverViewer, source takeoverFrameSource) {
	ctx, cancel := context.WithCancel(context.Background())
	s := &takeoverStream{f: f, conn: conn, viewer: viewer, source: source, ctx: ctx, cancel: cancel,
		done: make(chan struct{}), wake: make(chan struct{}, 1)}
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		cancel()
		_ = conn.Close()
		f.l.endViewer(viewer)
		return
	}
	f.streams[s] = struct{}{}
	f.notifyLocked()
	f.mu.Unlock()

	var workers sync.WaitGroup
	workers.Add(4)
	go func() { defer workers.Done(); s.read() }()
	go func() { defer workers.Done(); s.produce() }()
	go func() { defer workers.Done(); s.write() }()
	go func() {
		defer workers.Done()
		select {
		case <-ctx.Done():
		case <-viewer.park.done:
			s.end()
		}
	}()
	go func() {
		workers.Wait()
		f.l.endViewer(viewer)
		f.mu.Lock()
		delete(f.streams, s)
		f.notifyLocked()
		f.mu.Unlock()
		close(s.done)
	}()
}

// end cancels production and closes the socket, which ends a write in flight.
func (s *takeoverStream) end() {
	s.ending.Do(func() {
		s.cancel()
		_ = s.conn.Close()
	})
}

// read passes bounded text messages to input, when composed, until the viewer closes; it never waits for
// native work, so a leaving viewer cancels it, and it returns only after that work has ended.
func (s *takeoverStream) read() {
	limit := int64(takeoverInboundMaxBytes)
	var input *takeoverInput
	if s.f.cfg.inputs != nil {
		limit, input = takeoverInputMaxBytes, s.f.input
	}
	s.conn.SetReadLimit(limit)
	// The default close handler's reply can wait behind a frame write, so input is cancelled before it.
	reply := s.conn.CloseHandler()
	s.conn.SetCloseHandler(func(code int, text string) error {
		s.cancel()
		return reply(code, text)
	})
	var work sync.WaitGroup
	defer work.Wait()
	for {
		kind, message, err := s.conn.ReadMessage()
		if err != nil {
			s.end()
			return
		}
		if input != nil && kind == websocket.TextMessage {
			input.handle(s.ctx, s.viewer, message, &work) // the socket carries no answer yet
		}
	}
}

// produce reads only newer paints at the cadence, encodes each off the UI
// thread and replaces the pending frame; a read error is the target's end.
func (s *takeoverStream) produce() {
	tick, stop := s.f.ticks()
	defer stop()
	var last uint64
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-tick:
		}
		frame, ok, err := s.source.NewerFrame(s.ctx, last)
		if err != nil {
			s.end()
			return
		}
		if !ok {
			continue
		}
		last = frame.Seq
		encoded, err := encodeTakeoverJPEG(frame)
		if err != nil {
			continue
		}
		s.mu.Lock()
		s.pending = encoded
		s.mu.Unlock()
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
}

// write is the socket's single writer: one bounded binary message at a time.
func (s *takeoverStream) write() {
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.wake:
		}
		s.mu.Lock()
		frame := s.pending
		s.pending = nil
		s.mu.Unlock()
		if frame == nil {
			continue
		}
		if s.f.cfg.beforeWrite != nil {
			s.f.cfg.beforeWrite(s.ctx)
		}
		if s.revoked() {
			return
		}
		_ = s.conn.SetWriteDeadline(time.Now().Add(takeoverFrameWriteWait))
		if err := s.conn.WriteMessage(websocket.BinaryMessage, frame); err != nil {
			s.end()
			return
		}
	}
}

// revoked reads the park end directly, because endPark closes done before it
// returns and the watcher that cancels the stream may not have run yet.
func (s *takeoverStream) revoked() bool {
	select {
	case <-s.viewer.park.done:
		return true
	default:
		return s.ctx.Err() != nil
	}
}

func (f *takeoverFrames) ticks() (<-chan time.Time, func()) {
	if f.cfg.ticks != nil {
		return f.cfg.ticks()
	}
	t := time.NewTicker(takeoverFrameCadence)
	return t.C, t.Stop
}

func (f *takeoverFrames) notifyLocked() {
	close(f.changed)
	f.changed = make(chan struct{})
}

// active is what an operator or a test reads: the pending upgrade handlers
// plus the live streams, and a channel that closes at the next change.
func (f *takeoverFrames) active() (int, <-chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.handlers + len(f.streams), f.changed
}

// close refuses new handlers, ends every stream, drains every pending upgrade
// (whose start then refuses it) and waits for each stream to join and release.
func (f *takeoverFrames) close() {
	f.mu.Lock()
	if !f.closed {
		f.closed = true
		close(f.closing)
	}
	streams := make([]*takeoverStream, 0, len(f.streams))
	for s := range f.streams {
		streams = append(streams, s)
	}
	f.mu.Unlock()
	for _, s := range streams {
		s.end()
	}
	f.drained.Wait()
	for _, s := range streams {
		<-s.done
	}
}

// encodeTakeoverJPEG encodes packed BGRA into a JPEG of at most takeoverFrameMaxJPEG bytes.
func encodeTakeoverJPEG(f cef.AgentFrame) ([]byte, error) {
	if len(f.BGRA) != 4*f.Width*f.Height {
		return nil, errors.New("takeover frames: frame size does not match its dimensions")
	}
	img := image.NewRGBA(image.Rect(0, 0, f.Width, f.Height))
	for i := 0; i+3 < len(f.BGRA); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = f.BGRA[i+2], f.BGRA[i+1], f.BGRA[i], 255
	}
	out := &takeoverCappedBuffer{limit: takeoverFrameMaxJPEG}
	if err := jpeg.Encode(out, img, &jpeg.Options{Quality: takeoverJPEGQuality}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// takeoverCappedBuffer refuses a write past limit, so encoding stops there.
type takeoverCappedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *takeoverCappedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > b.limit {
		return 0, errors.New("takeover frames: encoded frame exceeds the byte bound")
	}
	return b.Buffer.Write(p)
}
