// Package singleinstance decides which running Gormlin host owns one data root
// and forwards an OS activation to that owner.
//
// A Windows toast action with activationType="protocol" launches a NEW process
// with the activation URI in argv. Without this package that second process
// would open a second window against the same data root, and the operator's click
// would reach nothing.
//
// Identity is derived from the data root, never from the executable path or a
// fixed literal, so two hosts on two different roots never collide, and so a
// clean-room host can never claim the name of a sibling app's process.
package singleinstance

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Role is which side of the single-instance rule this process is on.
type Role string

const (
	// RolePrimary owns the data root and listens for forwarded activations.
	RolePrimary Role = "primary"
	// RoleSecondary found a live primary; it forwards and exits.
	RoleSecondary Role = "secondary"
	// RoleUnsupported is a host with no single-instance facility. The process
	// runs, and it says so rather than claiming primary ownership it has not
	// established.
	RoleUnsupported Role = "unsupported"
)

// ErrNoPrimary means no host is currently listening for this data root. The
// caller is then free to become the primary itself; it is not a failure.
var ErrNoPrimary = errors.New("singleinstance: no running host owns this data root")

// ErrUnsupported is returned by Forward on a host with no forwarding facility.
var ErrUnsupported = errors.New("singleinstance: forwarding is unsupported on this host")

// ErrForwardRefused means a primary was reachable but did not acknowledge the
// payload. The caller must not silently treat the activation as delivered.
var ErrForwardRefused = errors.New("singleinstance: the running host did not acknowledge the activation")

// ErrNoWindowOwner names a live writer that cannot deliver window activations.
var ErrNoWindowOwner = errors.New("singleinstance: this data is owned by a writer without a window; stop that writer before opening a window")

// ackPayload is the primary's acknowledgement. A forwarder that does not read
// it reports ErrForwardRefused rather than claiming the click was delivered.
const ackPayload = "singleinstance:ok"

const noWindowPayload = "singleinstance:no_window"

// shuttingDownPayload is the primary's typed answer to a forward that arrives
// after it has begun to quit. The payload was NOT delivered: nothing will act
// on it. The forwarder learns the owner is leaving and may wait for the root.
const shuttingDownPayload = "singleinstance:shutting_down"

// ErrOwnerShuttingDown means the primary answered the forward with the typed
// shutting_down reply. It is not a failure of the pipe: the owner is quitting
// and will release the root; the activation was not delivered to it.
var ErrOwnerShuttingDown = errors.New("singleinstance: the running host is shutting down and did not take the activation")

// leaveQuestionPayload answers a probe instead of shuttingDownPayload while a
// page of the quitting primary asks the person Leave or Stay. Only a probe gets
// it: a forwarder of an older version knows no answer but the ones above.
const leaveQuestionPayload = "singleinstance:leave_question"

// ErrOwnerAsksLeaveOrStay is ErrOwnerShuttingDown while the person has yet to say whether the owner may leave.
var ErrOwnerAsksLeaveOrStay = fmt.Errorf("%w: a page asks the person Leave or Stay", ErrOwnerShuttingDown)

const greetingPrefix = "singleinstance:primary_pid="

func greetingFor(pid uint32) string {
	return greetingPrefix + strconv.FormatUint(uint64(pid), 10)
}

// parseGreeting reads the primary's process id. A greeting this process does
// not recognise is reported as absent rather than guessed at.
func parseGreeting(greeting string) (uint32, bool) {
	rest, found := strings.CutPrefix(greeting, greetingPrefix)
	if !found {
		return 0, false
	}
	pid, err := strconv.ParseUint(strings.TrimSpace(rest), 10, 32)
	if err != nil {
		return 0, false
	}
	return uint32(pid), true
}

// Forward hands payload to the running primary and waits for its
// acknowledgement. See ForwardPID for the typed outcomes.
func Forward(dataRoot, payload string, timeout time.Duration, log *slog.Logger) error {
	_, err := ForwardPID(dataRoot, payload, timeout, log)
	return err
}

// Probe asks the running primary for its process id without delivering any
// activation. pid is 0 when the owner did not answer within timeout. The error
// is nil for an owner that is not quitting, ErrOwnerShuttingDown or
// ErrOwnerAsksLeaveOrStay for one that is. An owner of an older version answers
// nil in every state.
func Probe(dataRoot string, timeout time.Duration, log *slog.Logger) (uint32, error) {
	return ForwardPID(dataRoot, pingPayload, timeout, log)
}

// maxPayloadBytes bounds one newline-terminated forwarded message, including
// the terminator. An activation identity is a bounded event-coordinate string,
// so anything larger is rejected at the edge rather than read into the host.
const maxPayloadBytes = 4096

// pingPayload is a liveness probe. The listener answers it with what the host
// is doing (probeReply) and delivers nothing; shutdown cancels and drains the exact
// outstanding pipe operation instead of self-connecting.
const pingPayload = "singleinstance:ping"

// FocusPayload is an ordinary second launch, without an alert/event identity.
const FocusPayload = "singleinstance:focus"

// Names are the exact OS claim and forwarding names used for one data root.
// They are logged so a diagnosis never has to guess which owner was addressed.
type Names struct {
	// Key is the stable data-root identity both names embed.
	Key string
	// Mutex is the ownership primitive (named mutex on Windows, lock path on macOS).
	Mutex string
	// Pipe is the forwarding endpoint (named pipe on Windows, socket path on macOS).
	Pipe string
}

// NamesFor derives the OS object names for dataRoot. Unix uses its canonical
// path, including an absent root awaiting atomic profile adoption.
func NamesFor(dataRoot string) Names {
	if names, platformSpecific := platformNamesFor(dataRoot); platformSpecific {
		return names
	}
	key := textualRootKey(dataRoot)
	return Names{
		Key:   key,
		Mutex: `Local\Gormlin-` + key,
		Pipe:  `\\.\pipe\Gormlin-` + key,
	}
}

// RootKey is the platform's stable data-root identity. Windows uses a digest
// over a cleaned, case-folded path. Unix uses the resolved canonical path,
// stable across atomic directory replacement. Other platforms
// retain the cleaned-path digest while forwarding is unsupported.
func RootKey(dataRoot string) string {
	if names, platformSpecific := platformNamesFor(dataRoot); platformSpecific {
		return names.Key
	}
	return textualRootKey(dataRoot)
}

func textualRootKey(dataRoot string) string {
	normalized := strings.ToLower(filepath.Clean(strings.TrimSpace(dataRoot)))
	sum := sha256.Sum256([]byte(normalized))
	return hex.EncodeToString(sum[:8])
}
