package inputchannel

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"
	"unicode/utf8"
)

const wait = 5 * time.Second

func check(t *testing.T, ok bool, why string) {
	t.Helper()
	if !ok {
		t.Fatal(why)
	}
}

func take[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(wait):
		t.Fatal("rendezvous timed out")
		panic("unreachable")
	}
}

func scratch(t *testing.T) string {
	dir, err := os.MkdirTemp("", "i")
	check(t, err == nil, "scratch parent")
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

type sinkFunc func(context.Context, []byte) (int, error)

func (f sinkFunc) Place(ctx context.Context, b []byte) (int, error) { return f(ctx, b) }

type alarm struct {
	d    time.Duration
	fire chan time.Time
}

type fixture struct {
	*Channel
	t           *testing.T
	dir, marker string
	events      chan Event
	calls       chan string
	timers      chan alarm
	halted      chan struct{}
	onStop      func()
	sink        sinkFunc
	arg         string
	key         ticket
	keys        []ticket
	cancel      func() bool
	log         bytes.Buffer
	mu          sync.Mutex
	seen        []Event
}

func setup(t *testing.T) *fixture {
	f := &fixture{t: t, dir: scratch(t), marker: "界" + rand.Text(), events: make(chan Event, 256), calls: make(chan string, 32), timers: make(chan alarm, 256), halted: make(chan struct{}, 8)}
	f.sink = func(_ context.Context, b []byte) (int, error) {
		f.calls <- string(b)
		return utf8.RuneCount(b), nil
	}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&f.log, nil)))
	t.Cleanup(func() { slog.SetDefault(old); f.clean(f.log.String()) })
	var err error
	f.Channel, err = listen(f.dir, func(e Event) {
		f.mu.Lock()
		f.seen = append(f.seen, e)
		f.mu.Unlock()
		f.events <- e
	}, func(d time.Duration) (<-chan time.Time, func()) {
		a := alarm{d, make(chan time.Time, 1)}
		f.timers <- a
		return a.fire, func() {
			if d == life && f.onStop != nil {
				f.onStop()
			}
			if d == time.Second {
				f.halted <- struct{}{}
			}
		}
	})
	check(t, err == nil, "open channel")
	t.Cleanup(f.Close)
	return f
}

func (f *fixture) timer(d time.Duration) chan time.Time {
	for {
		a := take(f.t, f.timers)
		if a.d == d {
			return a.fire
		}
	}
}

func (f *fixture) event(kind int) Event {
	for {
		e := take(f.t, f.events)
		if e.Kind == kind {
			return e
		}
	}
}

func (f *fixture) issue(limit int) {
	var err error
	f.arg, f.cancel, err = f.Issue(f.sink, limit)
	check(f.t, err == nil, "issue")
	var msg string
	f.key, msg = decode(f.arg)
	check(f.t, msg == "", "decode issued ticket")
	f.keys = append(f.keys, f.key)
}

// Class 4 and 6: T7b keeps credentials and text out of diagnostics on every route.
func (f *fixture) clean(s string) {
	f.mu.Lock()
	s += fmt.Sprint(f.seen)
	f.mu.Unlock()
	check(f.t, !strings.Contains(s, f.marker) && (f.arg == "" || !strings.Contains(s, f.arg)), "sensitive diagnostic")
	for _, key := range f.keys {
		b := key.token[:]
		for _, secret := range []string{key.encode(), string(b), hex.EncodeToString(b), base64.StdEncoding.EncodeToString(b), base64.RawStdEncoding.EncodeToString(b), base64.URLEncoding.EncodeToString(b), base64.RawURLEncoding.EncodeToString(b)} {
			if secret != "" && strings.Contains(s, secret) {
				f.t.Error("sensitive diagnostic")
			}
		}
	}
}

type verdict struct {
	exit     int
	out, err string
}

func (f *fixture) start(in io.Reader, args ...string) <-chan verdict {
	ch := make(chan verdict, 1)
	go func() {
		var out, err bytes.Buffer
		exit := SendMain(args, in, &out, &err)
		ch <- verdict{exit, out.String(), err.String()}
	}()
	return ch
}

func (f *fixture) expect(ch <-chan verdict, exit int, text string) {
	f.t.Helper()
	v := take(f.t, ch)
	f.clean(v.out + v.err)
	want := verdict{exit: exit, err: text + "\n"}
	if exit == 0 {
		want.out, want.err = want.err, ""
	}
	check(f.t, v == want, "unexpected sender verdict: "+text)
}

func (f *fixture) none() {
	select {
	case <-f.calls:
		f.t.Fatal("unexpected sink call")
	default:
	}
}

func (f *fixture) peer(code byte) *tls.Conn {
	t := f.t
	raw, err := net.DialTimeout("unix", f.path, wait)
	check(t, err == nil, "peer dial")
	t.Cleanup(func() { raw.Close() })
	raw.SetDeadline(time.Now().Add(wait))
	conn := tls.Client(raw, client(f.pin))
	_, err = conn.Write(f.key.token[:])
	check(t, err == nil && !conn.ConnectionState().DidResume, "fresh authenticated peer")
	f.read(conn, code)
	return conn
}

func (f *fixture) read(c *tls.Conn, code byte) {
	f.t.Helper()
	r, err := answer(c)
	check(f.t, err == nil && r.code == code, fmt.Sprintf("expected reply code %d", code))
}

// Class 6: T1 rejects unsafe parents before creating anything and never unlinks by name.
func TestParents(t *testing.T) {
	dir := scratch(t)
	t.Chdir(dir)
	for _, n := range []int{77, 76} {
		parent := filepath.Join(dir, strings.Repeat("p", n-len(dir)-1))
		check(t, os.Mkdir(parent, 0700) == nil, "create parent")
		for _, p := range []string{filepath.Base(parent), parent} {
			c, err := Open(p, nil)
			if p != parent || n == 77 {
				entries, e := os.ReadDir(parent)
				check(t, c == nil && err != nil && e == nil && len(entries) == 0, "invalid parent created a channel")
				continue
			}
			check(t, err == nil, "76-byte parent must open")
			c.Close()
			st, e := os.Stat(filepath.Dir(c.path))
			check(t, e == nil && st.Mode().Perm() == 0700, "private directory retained")
			_, e = os.Stat(c.path)
			check(t, e == nil, "socket name retained")
			next, e := Open(parent, nil)
			check(t, e == nil && next.path != c.path, "fresh directory")
			next.Close()
		}
	}
}

// Class 6: T2 authenticates before reading, then places exactly one normalized UTF-8 value.
func TestSend(t *testing.T) {
	f := setup(t)
	f.issue(maxBytes)
	wrong, _ := base64.RawURLEncoding.DecodeString(f.arg)
	wrong[0]++
	for _, row := range []struct {
		args []string
		exit int
		text string
	}{
		{nil, 2, usage}, {[]string{f.arg, f.arg}, 2, usage},
		{[]string{base64.RawURLEncoding.EncodeToString(wrong)}, 1, badTicket},
		{[]string{strings.Repeat("a", 225)}, 1, pathText},
		{[]string{ticket{path: "relative"}.encode()}, 1, badTicket},
		{[]string{ticket{path: "@abstract"}.encode()}, 1, badTicket},
	} {
		f.expect(f.start(nil, row.args...), row.exit, row.text)
	}
	check(t, len(f.events) == 1, "invalid argument reached listener")
	f.cancel()
	m := f.marker
	full := m + strings.Repeat("x", piece-len(m)-1)
	for _, row := range [][2]string{{m, m}, {m + "\n", m}, {m + "\r\n", m}, {m + "\n\n", m + "\n"}, {m + "\r", m + "\r"}, {full + "\n", full}, {full + "\nX", full + "\nX"}, {full + "\r\n", full}, {full + "界", full + "界"}, {full + "\r", full + "\r"}} {
		for _, split := range []bool{false, true} {
			var in io.Reader = strings.NewReader(row[0])
			if split {
				in = iotest.OneByteReader(in)
				if len(row[0]) >= piece {
					in = io.MultiReader(strings.NewReader(full), iotest.OneByteReader(strings.NewReader(row[0][len(full):])))
				}
			}
			f.issue(maxBytes)
			f.expect(f.start(in, f.arg), 0, fmt.Sprintf(success, utf8.RuneCountInString(row[1])))
			check(t, take(t, f.calls) == row[1], "sink text changed")
			f.none()
			f.event(placeEvent)
			for len(f.timers) > 0 {
				<-f.timers
			}
		}
	}
	for _, s := range []string{"", "\r\n", "\n", "\xff"} {
		f.issue(maxBytes)
		msg := empty
		if s == "\xff" {
			msg = messages[notUTF8]
		}
		f.expect(f.start(strings.NewReader(s), f.arg), 1, msg)
		f.event(cut)
		f.none()
	}
	cfg := client(f.pin)
	cfg.NextProtos = []string{"gormlin-input/2"}
	_, err := tls.DialWithDialer(&net.Dialer{Timeout: wait}, "unix", f.path, cfg)
	check(t, err != nil, "wrong protocol accepted")
}
