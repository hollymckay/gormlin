//go:build darwin || linux

package singleinstance

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"sync"
	"syscall"
	"time"
)

const macMessageTerminator = '\n'

type macListenerState struct {
	mu       sync.Mutex
	listener net.Listener
	active   net.Conn
	closing  bool
}

func (s *macListenerState) setActive(conn net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return false
	}
	s.active = conn
	return true
}

func (s *macListenerState) clearActive(conn net.Conn) {
	s.mu.Lock()
	if s.active == conn {
		s.active = nil
	}
	s.mu.Unlock()
}

func (s *macListenerState) close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closing = true
	if s.active != nil {
		_ = s.active.Close()
	}
	return s.listener.Close()
}

func serveMac(holder *Holder, state *macListenerState) {
	defer holder.stopped.Done()
	for {
		conn, err := state.listener.Accept()
		if err != nil {
			select {
			case <-holder.stop:
				return
			default:
			}
			holder.logAcceptFailed("socket", holder.names.Pipe,
				"error_type", "socket_accept", "error", err.Error())
			time.Sleep(100 * time.Millisecond)
			continue
		}
		holder.logAcceptRecovered()
		if !state.setActive(conn) {
			_ = conn.Close()
			return
		}
		serveMacConnection(holder, conn)
		state.clearActive(conn)
	}
}

func serveMacConnection(holder *Holder, conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if writeMacMessage(conn, "singleinstance:primary_pid="+fmt.Sprint(os.Getpid())) != nil {
		return
	}
	payload, err := readMacMessage(conn)
	if err != nil {
		holder.log.Warn("single instance read failed", "effect", "this forwarded launch request was lost; the instance is not brought forward", "module", "singleinstance",
			"root_key", holder.names.Key, "error_type", "socket_read", "error", err.Error())
		return
	}
	if payload == pingPayload {
		_ = writeMacMessage(conn, holder.probeReply())
		return
	}
	if len(payload) == 0 {
		_ = writeMacMessage(conn, "singleinstance:dropped")
		return
	}
	if holder.shutdownReply(len(payload)) {
		_ = writeMacMessage(conn, shuttingDownPayload)
		return
	}
	delivered := holder.deliver(payload)
	holder.log.Info("single instance activation received", "module", "singleinstance",
		"receipt", true, "root_key", holder.names.Key, "payload_bytes", len(payload), "delivered", delivered)
	if !delivered {
		if holder.activations == nil {
			_ = writeMacMessage(conn, noWindowPayload)
		} else {
			_ = writeMacMessage(conn, "singleinstance:dropped")
		}
		return
	}
	_ = writeMacMessage(conn, ackPayload)
}

// ForwardPID is read-only when no root owner exists. A held lock marks a live
// owner during the short interval before its socket becomes available. It
// returns the primary's process id whenever its greeting was read (0
// otherwise); a quitting primary answers ErrOwnerShuttingDown.
func ForwardPID(dataRoot, payload string, timeout time.Duration, log *slog.Logger) (uint32, error) {
	if log == nil {
		log = slog.Default()
	}
	if len(payload) == 0 || len(payload) > maxPayloadBytes {
		return 0, errors.New("singleinstance: activation payload is empty or larger than the bounded limit")
	}
	names, _, err := unixNames(dataRoot, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, ErrNoPrimary
		}
		return 0, err
	}
	lock, held, err := lockRoot(names, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, ErrNoPrimary
		}
		return 0, err
	}
	if held {
		_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		_ = lock.Close()
		return 0, ErrNoPrimary
	}
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	deadline := time.Now().Add(timeout)
	var conn net.Conn
	for {
		conn, err = net.DialTimeout("unix", names.Pipe, time.Until(deadline))
		if err == nil {
			break
		}
		if time.Until(deadline) <= 0 {
			return 0, fmt.Errorf("singleinstance: primary socket unavailable after %s: %w", timeout, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	defer conn.Close()
	_ = conn.SetDeadline(deadline)
	reader := bufio.NewReaderSize(conn, 256)
	greeting, err := readMacLine(reader)
	if err != nil {
		return 0, err
	}
	pid, _ := parseGreeting(greeting)
	if err = writeMacMessage(conn, payload); err != nil {
		return pid, err
	}
	ack, err := readMacLine(reader)
	if err != nil {
		return pid, err
	}
	if ack == noWindowPayload {
		return pid, ErrNoWindowOwner
	}
	if ack == shuttingDownPayload {
		return pid, ErrOwnerShuttingDown
	}
	if ack == leaveQuestionPayload {
		return pid, ErrOwnerAsksLeaveOrStay
	}
	if ack != ackPayload {
		return pid, ErrForwardRefused
	}
	log.Info("single instance forwarded", "module", "singleinstance", "receipt", true,
		"root_key", names.Key, "socket", names.Pipe, "payload_bytes", len(payload), "acknowledged", true)
	return pid, nil
}

func writeMacMessage(w io.Writer, message string) error {
	if len(message)+1 > maxPayloadBytes {
		return errors.New("singleinstance: message exceeds the bounded limit")
	}
	_, err := io.WriteString(w, message+string(macMessageTerminator))
	return err
}

func readMacMessage(conn net.Conn) (string, error) {
	return readMacLine(bufio.NewReaderSize(conn, 256))
}

func readMacLine(reader *bufio.Reader) (string, error) {
	var line []byte
	for len(line) <= maxPayloadBytes {
		b, err := reader.ReadByte()
		if err != nil {
			return "", err
		}
		if b == macMessageTerminator {
			return string(line), nil
		}
		line = append(line, b)
	}
	return "", errors.New("singleinstance: message exceeded the bounded limit before its terminator")
}
