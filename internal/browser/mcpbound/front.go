//go:build linux

package mcpbound

// front.go covers bounded worker forwarding.

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// StopBudget covers settling, the last write, page retirement, host stop and child drain.
const StopBudget = 50 * time.Second

const (
	idle      = 15 * time.Minute
	stall     = 5 * time.Second
	full      = "browser MCP: 3 headless browsers are already live on this machine (the bound is 3); none was stopped for this request; retry after one ends"
	restarted = "browser restarted: the previous browser was shut down after 15 minutes idle; its pages, tabs and session state are gone"
)

type Front struct {
	Home    func(int) (string, error)
	Command func() *exec.Cmd
	Now     func() time.Time
	After   func(time.Duration) (<-chan time.Time, func())
	Local   func([]byte) []byte
	Reap    func() error
}

func (f Front) Run(in io.Reader, out io.Writer) (err error) {
	dir, err := admission(f.Home)
	if err != nil {
		return err
	}
	owner := rand.Text()
	done := make(chan struct{})
	defer close(done)
	client := scan(in, 4<<20, done)
	output := pump(out, done)
	var e *engineRun
	var replies <-chan event
	var input writer
	var stopPump chan struct{}
	var timer <-chan time.Time
	var cancel func()
	var replay, first string
	var initLine, initialized []byte
	var restart bool
	pending := map[string]int{}
	var total int
	disarm := func() {
		if cancel != nil {
			cancel()
			cancel = nil
		}
		timer = nil
	}
	defer disarm()
	finish := func(reason string) error {
		disarm()
		defer e.lockFile.Close()
		defer e.output.Close()
		defer close(stopPump)
		pid := e.cmd.Process.Pid
		if reason != "error" {
			if up := e.update(pid, func(r *record) { r.Stop = reason }); up != nil {
				reason = "error"
			}
		}
		if reason == "idle" {
			_ = e.cmd.Process.Signal(syscall.SIGTERM)
		} else {
			e.input.Close()
		}
		defer e.input.Close()
		deadline, cancel := f.After(StopBudget)
		defer cancel()
		wait := make(chan error, 1)
		go func(cmd *exec.Cmd) { wait <- cmd.Wait() }(e.cmd)
		for {
			select {
			case ev, ok := <-replies:
				if !ok {
					replies = nil
				} else if ev.err == nil {
					_ = output.send(ev.line)
				}
			case <-deadline:
				_ = e.cmd.Process.Kill()
				deadline = nil
			case x := <-wait:
				if reason == "error" && x == nil {
					x = errors.New("browser MCP: unexpected engine exit")
				}
				var reapErr, logErr error
				if f.Reap != nil {
					reapErr = f.Reap()
				}
				if reapErr != nil {
					// A surviving record's stop reason overrides the fallback passed to end.
					logErr = e.update(pid, func(r *record) { r.Stop = "error" })
					if os.IsNotExist(logErr) {
						logErr = nil
					}
				}
				if logErr == nil {
					logErr = e.end(f.Now(), "error", false)
				}
				if reason == "idle" {
					restart = reapErr == nil && logErr == nil
					x = nil
				}
				e = nil
				replies = nil
				input = writer{}
				return errors.Join(x, reapErr, logErr)
			}
		}
	}
	defer func() {
		if e != nil {
			err = errors.Join(err, finish("error"))
		}
	}()
	for {
		select {
		case x := <-output.err:
			return x
		case x := <-input.err:
			return x
		case <-timer:
			if err = finish("idle"); err != nil {
				return err
			}
		case ev, ok := <-client:
			if !ok {
				if e != nil {
					err = finish("disconnect")
				}
				close(output.lines)
				select {
				case x := <-output.err:
					return errors.Join(err, x)
				case <-time.After(stall):
					return errors.Join(err, errors.New("browser MCP: stdout stalled"))
				}
			}
			if ev.err != nil {
				return ev.err
			}
			line := ev.line
			var p packet
			if json.Unmarshal(line, &p) != nil {
				p = packet{}
			}
			if p.method() == "initialize" && p.valid() {
				var reply packet
				if json.Unmarshal(f.local(p, line), &reply) == nil && reply.Result != nil {
					initLine = line
					initialized = nil
				}
			}
			if p.method() == "notifications/initialized" && p.JSONRPC == "2.0" && p.ID == nil {
				initialized = line
			}
			if e == nil {
				if !p.known() {
					if err = output.send(f.local(p, line)); err != nil {
						return err
					}
					continue
				}
				e, err = f.start(dir, owner)
				if err != nil {
					return err
				}
				if e == nil {
					if err = output.send(encode(map[string]any{"jsonrpc": "2.0", "id": p.ID, "result": map[string]any{"content": []any{text(full)}, "isError": true}})); err != nil {
						return err
					}
					continue
				}
				stopPump = make(chan struct{})
				input = pump(e.input, stopPump)
				replies = scan(e.output, 64<<20, stopPump)
				if initLine != nil {
					var init packet
					json.Unmarshal(initLine, &init)
					replay = digest(encode(init.ID))
					input.send(initLine)
				}
				input.send(initialized)
				if restart {
					first = digest(encode(p.ID))
					restart = false
				}
			}
			if p.valid() && p.method() == "tools/call" {
				disarm()
				pending[digest(encode(p.ID))]++
				total++
				if total > 4096 {
					return overflow
				}
			}
			if err = input.send(line); err != nil {
				return err
			}
		case ev, ok := <-replies:
			if !ok {
				return errors.New("browser MCP: engine output closed")
			}
			if ev.err != nil {
				return ev.err
			}
			line := ev.line
			var p packet
			if json.Unmarshal(line, &p) == nil && p.Method == nil && (p.Result != nil || p.Error != nil) {
				id := digest(encode(p.ID))
				if replay != "" && id == replay {
					replay = ""
					continue
				}
				if pending[id] > 0 {
					pending[id]--
					total--
					if pending[id] == 0 {
						delete(pending, id)
					}
					now := f.Now()
					if err = e.update(e.cmd.Process.Pid, func(r *record) { r.Last = now }); err != nil {
						return err
					}
					if total == 0 {
						timer, cancel = f.After(idle)
					}
					if first == id {
						line = notice(line)
						first = ""
					}
				}
			}
			if err = output.send(line); err != nil {
				return err
			}
		}
	}
}
