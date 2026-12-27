package inputchannel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// Class 6: T3 only the first sender may use a ticket, even during its stream.
func TestExclusive(t *testing.T) {
	f := setup(t)
	f.issue(maxBytes)
	r, w := io.Pipe()
	defer w.Close()
	a := f.start(r, f.arg)
	f.event(grantEvent)
	f.peer(refused)
	go func() { io.WriteString(w, f.marker); w.Close() }()
	f.expect(a, 0, fmt.Sprintf(success, utf8.RuneCountInString(f.marker)))
	check(t, take(t, f.calls) == f.marker, "winner lost its text")
	f.none()
}

// Class 6: T4 grant, expiry, cancellation and sink entry have one winner per order.
func TestOrder(t *testing.T) {
	t.Run("expiry first", func(t *testing.T) {
		f := setup(t)
		f.issue(maxBytes)
		f.timer(life) <- time.Now()
		f.event(expired)
		f.expect(f.start(strings.NewReader(f.marker), f.arg), 1, messages[refused])
		f.none()
	})
	t.Run("grant first", func(t *testing.T) {
		f := setup(t)
		f.issue(maxBytes)
		timer := f.timer(life)
		c := f.peer(granted)
		f.event(grantEvent)
		timer <- time.Now()
		c.Write(append(append(header(len(f.marker)), f.marker...), header(0)...))
		f.read(c, placed)
		check(t, take(t, f.calls) == f.marker, "expiry stopped grant")
	})
	t.Run("cancel first", func(t *testing.T) {
		f := setup(t)
		f.issue(maxBytes)
		check(t, f.cancel() && !f.cancel(), "cancel must win once")
		f.peer(refused)
		f.none()
	})
	t.Run("cancel granted", func(t *testing.T) {
		f := setup(t)
		f.issue(maxBytes)
		c := f.peer(granted)
		check(t, f.cancel(), "cancel missed grant")
		check(t, f.event(cancelEvent).Code == cancelled, "missing cancellation")
		_, err := answer(c)
		check(t, err != nil, "cancel left peer open")
		f.event(cut)
		f.none()
	})
	t.Run("cancel during removal", func(t *testing.T) {
		f := setup(t)
		held, release := make(chan struct{}), make(chan struct{})
		f.onStop = func() {
			close(held)
			select {
			case <-release:
			case <-time.After(wait):
				t.Error("grant release")
			}
		}
		f.issue(maxBytes)
		r, w := io.Pipe()
		defer w.Close()
		v := f.start(r, f.arg)
		take(t, held)
		ready, won := make(chan struct{}), make(chan bool, 1)
		go func() { close(ready); won <- f.cancel() }()
		take(t, ready)
		close(release)
		check(t, take(t, won), "cancel lost the stream during grant")
		f.event(cut)
		got := take(t, v)
		f.clean(got.err + got.out)
		check(t, got.exit == 1, "cancelled sender succeeded")
		f.none()
	})
	t.Run("sink first", func(t *testing.T) {
		f := setup(t)
		release := make(chan struct{})
		f.sink = func(_ context.Context, b []byte) (int, error) {
			f.calls <- string(b)
			select {
			case <-release:
			case <-time.After(wait):
				t.Error("sink release")
			}
			return utf8.RuneCount(b), nil
		}
		f.issue(maxBytes)
		v := f.start(strings.NewReader(f.marker), f.arg)
		check(t, take(t, f.calls) == f.marker && !f.cancel(), "cancel crossed sink entry")
		close(release)
		f.expect(v, 0, fmt.Sprintf(success, utf8.RuneCountInString(f.marker)))
	})
}

func (f *fixture) silent(kind int) {
	c, err := net.DialTimeout("unix", f.path, wait)
	check(f.t, err == nil, "silent dial")
	f.t.Cleanup(func() { c.Close() })
	f.event(kind)
	if kind == shed {
		c.SetReadDeadline(time.Now().Add(wait))
		_, err = c.Read(make([]byte, 1))
		check(f.t, err == io.EOF, "shed peer received data or remained open")
	}
}

// The loop arms its wait before it reports the failure, so the alarm is already queued.
func (f *fixture) failAccept() chan time.Time {
	check(f.t, f.listener.SetDeadline(time.Unix(1, 0)) == nil, "expire accept")
	f.event(acceptFailed)
	for {
		select {
		case a := <-f.timers:
			if a.d == time.Second {
				return a.fire
			}
		default:
			f.t.Fatal("no wait after a failed accept")
		}
	}
}

// Class 4: a sender whose key check passed is never told that no gormlin holds the key.
func TestHandshakeVerdict(t *testing.T) {
	const (
		denied  = "no gormlin with this ticket's key answered at the socket; nothing was sent"
		closed  = "the socket closed before the key check ended; neither ticket nor text was sent; if gormlin is running it may be at a connection limit, so retry"
		unknown = "gormlin did not confirm the ticket; no text was sent; ask for a new ticket"
	)
	for i, row := range []struct {
		err, ended error
		want       string
	}{
		{nil, nil, ""},
		{nil, context.Canceled, unknown},
		{io.EOF, nil, closed},
		{net.ErrClosed, nil, closed},
		{io.ErrUnexpectedEOF, nil, closed},
		{&net.OpError{Net: "unix", Err: io.ErrClosedPipe}, nil, closed},
		{&net.OpError{Net: "tcp", Err: io.ErrClosedPipe}, nil, denied},
		{errors.New("bad certificate"), nil, denied},
		{io.EOF, context.Canceled, denied},
	} {
		got := handshakeVerdict(row.err, row.ended)
		check(t, got == row.want, fmt.Sprintf("row %d: got %q, want %q", i, got, row.want))
	}
}

// Class 6: T7 limits unauthenticated peers, retained tickets, text and sink lifetime.
func TestBounds(t *testing.T) {
	t.Run("admission", func(t *testing.T) {
		f := setup(t)
		for range pending {
			f.silent(accepted)
		}
		f.silent(shed)
		f.issue(maxBytes)
		in := new(spy)
		f.expect(f.start(in, f.arg), 1, "the socket closed before the key check ended; neither ticket nor text was sent; if gormlin is running it may be at a connection limit, so retry")
		check(t, in.reads.Load() == 0, "reader called before authentication")
		f.event(shed)
		f.timer(admission) <- time.Now()
		f.event(handshakeFailed)
		f.silent(accepted)
	})
	// Class 6: failed accepts, even two in a row, must not end service for tickets still being issued.
	t.Run("accept error", func(t *testing.T) {
		f := setup(t)
		retry := f.failAccept()
		retry <- time.Now()
		retry = f.failAccept()
		check(t, f.listener.SetDeadline(time.Time{}) == nil, "clear deadline")
		retry <- time.Now()
		f.issue(maxBytes)
		f.expect(f.start(strings.NewReader(f.marker), f.arg), 0, fmt.Sprintf(success, utf8.RuneCountInString(f.marker)))
		check(t, take(t, f.calls) == f.marker, "text lost after a failed accept")
	})
	// Class 6: Close ends the wait at once, and a second Close is harmless.
	t.Run("close in the wait", func(t *testing.T) {
		f := setup(t)
		f.failAccept()
		f.Close()
		f.Close()
		take(t, f.halted)
		_, _, err := f.Issue(f.sink, maxBytes)
		check(t, err != nil, "closed channel issued a ticket")
	})
	t.Run("tickets", func(t *testing.T) {
		f := setup(t)
		for range maxTickets {
			f.issue(maxBytes)
		}
		_, _, err := f.Issue(f.sink, maxBytes)
		check(t, err != nil && err.Error() == fullText, "ticket overflow")
		_, _, err = f.Issue(f.sink, maxBytes+1)
		check(t, err != nil && err.Error() == messages[tooLarge], "oversized field")
	})
	for _, d := range []time.Duration{idle, streamLimit} {
		t.Run(d.String(), func(t *testing.T) {
			f := setup(t)
			f.issue(maxBytes)
			c := f.peer(granted)
			f.timer(d) <- time.Now()
			f.read(c, timedOut)
			f.none()
		})
	}
	for _, row := range []struct {
		data []byte
		code byte
	}{
		{header(0), malformed}, {header(11), tooLarge}, {header(piece + 1), malformed}, {append(header(1), 0xff), notUTF8},
	} {
		t.Run(messages[row.code], func(t *testing.T) {
			f := setup(t)
			f.issue(10)
			c := f.peer(granted)
			c.Write(row.data)
			f.read(c, row.code)
			f.none()
		})
	}
	t.Run("blocked sink", func(t *testing.T) {
		f := setup(t)
		for range slots - 1 {
			f.issue(maxBytes)
			f.peer(granted)
		}
		release, returned := make(chan struct{}), make(chan struct{})
		f.sink = func(ctx context.Context, b []byte) (int, error) {
			defer close(returned)
			select {
			case <-ctx.Done():
			case <-time.After(wait):
				t.Error("context not cancelled")
			}
			f.calls <- string(b)
			select {
			case <-release:
			case <-time.After(wait):
				t.Error("sink not released")
			}
			check(t, string(b) == f.marker, "live buffer erased")
			return 0, ctx.Err()
		}
		f.issue(maxBytes)
		v := f.start(strings.NewReader(f.marker), f.arg)
		f.timer(sinkLimit) <- time.Now()
		f.expect(v, 1, messages[unconfirmed])
		check(t, take(t, f.calls) == f.marker, "timeout changed sink bytes")
		f.silent(shed)
		close(release)
		take(t, returned)
	})
	for _, row := range []struct {
		err  error
		code byte
	}{{errors.New("nothing placed"), nothing}, {errors.New("unconfirmed"), unconfirmed}, {nil, placed}} {
		t.Run(fmt.Sprint(row.code), func(t *testing.T) {
			f := setup(t)
			f.sink = func(context.Context, []byte) (int, error) { return 1, row.err }
			f.issue(maxBytes)
			msg := messages[row.code]
			kind := failed
			if row.code == placed {
				kind = placeEvent
				msg = fmt.Sprintf(mismatch, 1, utf8.RuneCountInString(f.marker))
			}
			f.expect(f.start(strings.NewReader(f.marker), f.arg), 1, msg)
			check(t, f.event(kind).Code == row.code, "wrong sink outcome")
		})
	}
}
