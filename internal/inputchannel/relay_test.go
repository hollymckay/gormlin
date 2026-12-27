package inputchannel

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

type spy struct{ reads atomic.Int32 }

func (s *spy) Read([]byte) (int, error) { s.reads.Add(1); return 0, io.EOF }

func socket(t *testing.T, path string) *net.UnixListener {
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	check(t, err == nil, "test listener")
	l.SetUnlinkOnClose(false)
	l.SetDeadline(time.Now().Add(wait))
	t.Cleanup(func() { l.Close() })
	return l
}

// Class 6: T5 neither a substituted endpoint nor a copied certificate receives a token.
// Class 4: once the key is proved, a lost grant is not reported as a missing key.
func TestImpostor(t *testing.T) {
	for _, row := range []string{"before", "after", "copied", "closed"} {
		t.Run(row, func(t *testing.T) {
			f := setup(t)
			cfg, _, err := identity()
			check(t, err == nil, "alternate identity")
			path := f.dir + "/alt"
			if row == "after" {
				f.issue(maxBytes)
				path = f.path
				check(t, os.Rename(path, f.dir+"/old") == nil, "move genuine socket")
			}
			l := socket(t, path)
			if row != "after" {
				f.issue(maxBytes)
			}
			f.key.path = path
			alert := "bad certificate"
			if row == "copied" {
				cfg.Certificates[0].Certificate = f.cfg.Certificates[0].Certificate
				cfg.Certificates[0].Leaf = f.cfg.Certificates[0].Leaf
				alert = "error decrypting message"
			}
			if row == "closed" {
				cfg = f.cfg
			}
			f.arg = f.key.encode()
			in := new(spy)
			v := f.start(in, f.arg)
			raw, err := l.Accept()
			check(t, err == nil, "impostor accept")
			defer raw.Close()
			raw.SetDeadline(time.Now().Add(wait))
			conn := tls.Server(raw, cfg)
			err = conn.Handshake()
			var buf [tokenSize]byte
			n, _ := io.ReadFull(conn, buf[:])
			if row == "closed" {
				check(t, err == nil && n == tokenSize, "genuine peer got no token")
				raw.Close()
				f.expect(v, 1, "gormlin did not confirm the ticket; no text was sent; ask for a new ticket")
				check(t, in.reads.Load() == 0, "reader called before the grant")
				return
			}
			check(t, n == 0, "impostor received application bytes")
			var code tls.AlertError
			if row == "copied" && errors.As(err, &code) {
				check(t, code == tls.AlertError(51), "expected TLS alert: "+alert)
			} else {
				check(t, err != nil && strings.Contains(err.Error(), alert), "expected TLS alert: "+alert)
			}
			check(t, in.reads.Load() == 0, "reader called before authentication")
			f.expect(v, 1, noKey)
		})
	}
}

type relay struct {
	front, back net.Conn
	in, out     bytes.Buffer
	done        chan bool
}

func (r *relay) cut() { r.front.Close(); r.back.Close() }

func (f *fixture) relay(l *net.UnixListener) *relay {
	t := f.t
	front, err := l.Accept()
	check(t, err == nil, "relay accept")
	back, err := net.DialTimeout("unix", f.path, wait)
	check(t, err == nil, "relay dial")
	r := &relay{front: front, back: back, done: make(chan bool, 2)}
	t.Cleanup(r.cut)
	front.SetDeadline(time.Now().Add(wait))
	back.SetDeadline(time.Now().Add(wait))
	copyStream := func(dst, src net.Conn, buf *bytes.Buffer) {
		io.Copy(io.MultiWriter(buf, dst), io.LimitReader(src, maxBytes))
		r.cut()
		r.done <- true
	}
	go copyStream(front, back, &r.out)
	go copyStream(back, front, &r.in)
	return r
}

// Class 6: T6 only an explicit end commits; a transparent relay sees no plaintext.
func TestRelay(t *testing.T) {
	for _, row := range []string{"one", "two", "middle", "reply", "whole"} {
		t.Run(row, func(t *testing.T) {
			f := setup(t)
			l := socket(t, f.dir+"/r")
			entered, release := make(chan struct{}), make(chan struct{})
			if row == "reply" {
				sink := f.sink
				f.sink = func(ctx context.Context, b []byte) (int, error) {
					close(entered)
					select {
					case <-release:
					case <-time.After(wait):
						t.Error("relay did not release sink")
					}
					return sink(ctx, b)
				}
			}
			f.issue(maxBytes)
			f.key.path = l.Addr().String()
			f.arg = f.key.encode()
			pr, pw := io.Pipe()
			defer pw.Close()
			var v <-chan verdict
			var peer *tls.Conn
			if row == "middle" {
				raw, err := net.DialTimeout("unix", f.key.path, wait)
				check(t, err == nil, "partial peer")
				defer raw.Close()
				raw.SetDeadline(time.Now().Add(wait))
				peer = tls.Client(raw, client(f.pin))
			} else {
				v = f.start(pr, f.arg)
			}
			r := f.relay(l)
			if peer != nil {
				peer.Write(f.key.token[:])
				f.read(peer, granted)
				peer.Write(append(header(len(f.marker)+1), f.marker...))
				peer.NetConn().Close()
			} else {
				for i := 1; i <= 2; i++ {
					written := make(chan bool, 1)
					go func() { _, err := io.WriteString(pw, f.marker); written <- err == nil }()
					check(t, take(t, written), "producer interrupted")
					check(t, f.event(gathered).Bytes == len(f.marker), "piece length")
					if row == "one" || row == "two" && i == 2 {
						r.cut()
						break
					}
				}
				if row == "whole" || row == "reply" {
					pw.Close()
				}
				if row == "reply" {
					take(t, entered)
					r.cut()
					close(release)
				}
				if row == "whole" {
					f.expect(v, 0, fmt.Sprintf(success, 2*utf8.RuneCountInString(f.marker)))
				} else {
					f.expect(v, 1, noAnswer)
				}
			}
			take(t, r.done)
			take(t, r.done)
			for _, b := range [][]byte{r.in.Bytes(), r.out.Bytes()} {
				check(t, !bytes.Contains(b, f.key.token[:]) && !bytes.Contains(b, []byte(f.marker)), "plaintext at relay")
			}
			if row == "whole" || row == "reply" {
				check(t, take(t, f.calls) == f.marker+f.marker, "incomplete sink text")
			} else {
				select {
				case <-f.calls:
					t.Fatal("cut committed a prefix")
				case <-time.After(wait):
					t.Fatal("no cut event")
				case e := <-f.events:
					for e.Kind != cut {
						if e.Kind == placeEvent {
							t.Fatal("cut committed a prefix")
						}
						e = take(t, f.events)
					}
				}
			}
			f.none()
		})
	}
}
