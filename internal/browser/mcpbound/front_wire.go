//go:build linux

package mcpbound

// front_wire.go covers front protocol input and output.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

type packet struct {
	JSONRPC               string
	ID                    json.RawMessage
	Method                *string
	Params, Result, Error json.RawMessage
}

func (p packet) method() string {
	if p.Method == nil {
		return ""
	}
	return *p.Method
}

func (p packet) valid() bool {
	return p.JSONRPC == "2.0" && len(p.ID) > 0 && bytes.IndexByte([]byte(`"-0123456789`), p.ID[0]) >= 0
}

func (p packet) known() bool {
	var a struct{ Name *string }
	return p.valid() && p.method() == "tools/call" && json.Unmarshal(p.Params, &a) == nil && a.Name != nil && (*a.Name == "browser" || *a.Name == "generate_image")
}

func encode(v any) []byte             { b, _ := json.Marshal(v); return b }
func text(s string) map[string]string { return map[string]string{"type": "text", "text": s} }
func (f Front) local(p packet, line []byte) []byte {
	if len(bytes.TrimSpace(line)) == 0 || p.JSONRPC == "2.0" && p.Method == nil && (p.Result != nil || p.Error != nil) {
		return nil
	}
	fail := func(code int, msg string) []byte {
		return encode(map[string]any{"jsonrpc": "2.0", "id": p.ID, "error": map[string]any{"code": code, "message": msg}})
	}
	if !json.Valid(line) {
		return fail(-32700, "parse error: the line is not JSON")
	}
	if p.valid() && p.Method != nil && p.method() != "initialize" && p.method() != "tools/list" && p.method() != "tools/call" {
		return fail(-32601, fmt.Sprintf("method not found: %q", p.method()))
	}
	if f.Local == nil {
		return nil
	}
	return f.Local(line)
}

func notice(line []byte) []byte {
	var obj, result map[string]json.RawMessage
	var content []json.RawMessage
	if json.Unmarshal(line, &obj) != nil || json.Unmarshal(obj["result"], &result) != nil || json.Unmarshal(result["content"], &content) != nil {
		return line
	}
	result["content"] = encode(append([]json.RawMessage{encode(text(restarted))}, content...))
	obj["result"] = encode(result)
	return encode(obj)
}

type event struct {
	line []byte
	err  error
}

func scan(r io.Reader, limit int, done <-chan struct{}) <-chan event {
	ch := make(chan event)
	go func() {
		defer close(ch)
		s := bufio.NewScanner(r)
		s.Buffer(nil, limit)
		for s.Scan() {
			select {
			case ch <- event{line: bytes.Clone(s.Bytes())}:
			case <-done:
				return
			}
		}
		if s.Err() != nil {
			select {
			case ch <- event{err: s.Err()}:
			case <-done:
			}
		}
	}()
	return ch
}

var overflow = errors.New("browser MCP: relay queue full")

// A stalled writer must not prevent the supervisor from observing EOF or the idle deadline.
type writer struct {
	lines chan []byte
	err   chan error
}

func pump(w io.Writer, done <-chan struct{}) writer {
	q := writer{make(chan []byte, 8), make(chan error, 1)}
	go func() {
		for {
			select {
			case <-done:
				return
			case b, ok := <-q.lines:
				if !ok {
					q.err <- nil
					return
				}
				if _, err := w.Write(append(b, '\n')); err != nil {
					q.err <- err
					return
				}
			}
		}
	}()
	return q
}

func (w writer) send(b []byte) error {
	if b == nil {
		return nil
	}
	select {
	case w.lines <- b:
		return nil
	default:
		return overflow
	}
}
