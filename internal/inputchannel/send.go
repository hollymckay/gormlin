package inputchannel

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"unicode/utf8"
)

func SendMain(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	t, msg := decode(args[0])
	var count uint64
	if msg == "" {
		count, msg = send(t, stdin, after)
	}
	if msg != "" {
		fmt.Fprintln(stderr, msg)
		return 1
	}
	fmt.Fprintf(stdout, success+"\n", count)
	return 0
}

func connect(t ticket, clock clock) (*tls.Conn, string) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := clock.arm(connectLimit, cancel)
	raw, err := new(net.Dialer).DialContext(ctx, "unix", t.path)
	if err != nil {
		stop()
		return nil, noKey
	}
	conn := tls.Client(raw, client(t.pin))
	err = conn.HandshakeContext(ctx)
	stop()
	if msg := handshakeVerdict(err, ctx.Err()); msg != "" {
		raw.Close()
		return nil, msg
	}
	return conn, ""
}

// The limit can fire after the key is proved, so a good handshake never yields noKey.
func handshakeVerdict(err, ended error) string {
	var op *net.OpError
	switch {
	case err == nil && ended == nil:
		return ""
	case err == nil:
		return noGrant
	case ended != nil:
		return noKey
	case errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrUnexpectedEOF), errors.As(err, &op) && op.Net == "unix":
		return busy
	}
	return noKey
}

func failure(code byte) string {
	if int(code) < len(messages) && messages[code] != "" {
		return messages[code]
	}
	return noAnswer
}

func send(t ticket, in io.Reader, clock clock) (uint64, string) {
	conn, msg := connect(t, clock)
	if msg != "" {
		return 0, msg
	}
	raw := conn.NetConn()
	defer raw.Close()
	stop := clock.arm(grantLimit, func() { raw.Close() })
	_, err := conn.Write(t.token[:])
	var r reply
	if err == nil {
		r, err = answer(conn)
	}
	stop()
	if err != nil {
		return 0, noGrant
	}
	if r.code != granted || r.count != 0 {
		return 0, failure(r.code)
	}
	return transfer(conn, in, clock)
}

func transfer(conn *tls.Conn, in io.Reader, clock clock) (uint64, string) {
	done := make(chan struct{})
	defer close(done)
	replies := make(chan reply, 1)
	go func() {
		r, err := answer(conn)
		if err != nil {
			r = reply{code: 255}
		}
		replies <- r
	}()
	type outcome struct {
		count uint64
		msg   string
	}
	sent := make(chan outcome, 1)
	go func() {
		n, msg := produce(conn, in, done)
		sent <- outcome{n, msg}
	}()
	var out outcome
	select {
	case r := <-replies:
		return 0, failure(r.code)
	case out = <-sent:
	}
	if out.msg != "" && out.msg != noAnswer {
		return 0, out.msg
	}
	defer clock.arm(answerLimit, func() { conn.NetConn().Close() })()
	if out.msg == "" {
		if _, err := conn.Write(header(0)); err != nil {
			out.msg = noAnswer
		}
	}
	r := <-replies
	if r.code != placed || out.msg != "" {
		return 0, failure(r.code)
	}
	if r.count != out.count {
		return 0, fmt.Sprintf(mismatch, r.count, out.count)
	}
	return r.count, ""
}

// Keep a partial rune or a possible final line ending across short reads.
func produce(w io.Writer, in io.Reader, done <-chan struct{}) (uint64, string) {
	buf := make([]byte, piece)
	defer clear(buf)
	var count uint64
	held := 0
	for {
		select {
		case <-done:
			return 0, noAnswer
		default:
		}
		n, err := in.Read(buf[held:])
		if err != nil && err != io.EOF {
			return 0, unreadable
		}
		n += held
		end := n
		if end > 0 && buf[end-1] == '\n' {
			end--
			if end > 0 && buf[end-1] == '\r' {
				end--
			}
		} else if end > 0 && buf[end-1] == '\r' && err == nil {
			end--
		} else if end > 0 && err == nil {
			start := end - 1
			for start > 0 && !utf8.RuneStart(buf[start]) && end-start < utf8.UTFMax {
				start--
			}
			if !utf8.FullRune(buf[start:end]) {
				end = start
			}
		}
		if end > 0 {
			if !utf8.Valid(buf[:end]) {
				return 0, messages[notUTF8]
			}
			count += uint64(utf8.RuneCount(buf[:end]))
			if _, e := w.Write(header(end)); e != nil {
				return 0, noAnswer
			}
			if _, e := w.Write(buf[:end]); e != nil {
				return 0, noAnswer
			}
		}
		if err == io.EOF {
			if count == 0 {
				return 0, empty
			}
			return count, ""
		}
		held = copy(buf, buf[end:n])
	}
}
