package diaghost

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type Service struct {
	ring          *diag.Ring
	sessionID     string
	logPath       string
	logging       seam.HostLoggingDiagnostics
	loggingReader func() seam.HostLoggingDiagnostics
	mu            sync.RWMutex
	sections      map[seam.HostDiagnosticsSection]sectionFill
}

func (s *Service) SetLoggingState(state seam.HostLoggingDiagnostics) {
	s.SetLoggingSource(state, nil)
}

// SetLoggingSource publishes the cached intent and optional live writer reader.
// The reader is always called outside the service mutex.
func (s *Service) SetLoggingSource(state seam.HostLoggingDiagnostics, read func() seam.HostLoggingDiagnostics) {
	s.mu.Lock()
	s.logging = state
	s.loggingReader = read
	s.logPath = state.ObservedPath
	s.mu.Unlock()
}

var _ seam.HostDiagnostics = (*Service)(nil)
var secretAssignment = regexp.MustCompile(`(?i)(token|secret|password|api[_-]?key|authorization)=([^\s,;]+)`)

func New(ring *diag.Ring, sessionID, logPath string) *Service {
	return &Service{ring: ring, sessionID: sessionID, logPath: logPath,
		sections: make(map[seam.HostDiagnosticsSection]sectionFill)}
}

func (s *Service) ReadHostDiagnostics(ctx context.Context, request seam.HostDiagnosticsRequest) (seam.HostDiagnosticsReply, error) {
	if s.ring == nil {
		return seam.HostDiagnosticsReply{}, fmt.Errorf("host diagnostics ring is unavailable")
	}
	for _, name := range request.Sections {
		if !validSection(name) {
			return seam.HostDiagnosticsReply{}, fmt.Errorf("unknown host diagnostics section %q", name)
		}
	}
	limit := 200
	if request.Limit != nil {
		limit = *request.Limit
	}
	if limit < 0 {
		return seam.HostDiagnosticsReply{}, fmt.Errorf("diagnostics limit must not be negative")
	}
	countAfter := request.AfterSeq
	if request.CountErrorsAfterSeq != nil {
		countAfter = *request.CountErrorsAfterSeq
	}
	entries, newest, newestError, _, rolledOff := s.ring.Snapshot(request.AfterSeq, limit)
	logging, logPath := s.loggingState()
	reply := seam.HostDiagnosticsReply{
		CapturedAt: time.Now().UTC(), SessionID: s.sessionID,
		Recent: seam.HostRecentDiagnostics{Entries: convertEntries(entries), NewestSeq: newest,
			NewestErrorSeq: newestError, RolledOff: rolledOff, Capacity: diag.TotalRingCapacity, LogPath: logPath, Logging: logging},
	}
	_, _, _, errorsAfter, _ := s.ring.Snapshot(countAfter, 0)
	reply.Recent.ErrorsAfter = errorsAfter
	for _, name := range requestedSections(request.Sections) {
		fill := s.section(name)
		if fill == nil {
			reply.AddSectionError(name, seam.HostDiagnosticSectionError{
				Code: "diagnostic_source_unavailable", Message: "This diagnostics source is unavailable.",
				UnderlyingCause: seam.UnderlyingCause{Source: "internal/diaghost", Type: "source_not_registered", Message: "No owner registered this diagnostics section."},
			})
			continue
		}
		if err := fill(ctx, &reply); err != nil {
			reply.AddSectionError(name, sectionError(err))
		}
	}
	return reply, nil
}

func (s *Service) loggingState() (seam.HostLoggingDiagnostics, string) {
	s.mu.RLock()
	state, path, read := s.logging, s.logPath, s.loggingReader
	s.mu.RUnlock()
	if read != nil {
		state = read()
		path = state.ObservedPath
	}
	if path == "" || state.ObservedRetentionBudgetBytes <= 0 {
		return state, path
	}
	info, err := diag.InspectRetention(path, state.ObservedRetentionBudgetBytes, time.Duration(state.ObservedRetentionAgeDays)*24*time.Hour)
	if err != nil {
		state.RetentionError = err.Error()
		return state, path
	}
	state.RetentionError = ""
	state.RetainedCompressedBytes = info.CompressedBytes
	state.RetentionKeepingSeconds = int64(info.Keeping.Seconds())
	return state, path
}

// CurrentLoggingState returns the live observed target and its applied
// retention policy without taking a ring snapshot or reading any other section.
func (s *Service) CurrentLoggingState() (seam.HostLoggingDiagnostics, string) {
	return s.loggingState()
}

func (s *Service) section(name seam.HostDiagnosticsSection) sectionFill {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.sections[name]
}

func sectionError(err error) seam.HostDiagnosticSectionError {
	var typed seam.TypedError
	if errors.As(err, &typed) && typed.Code != "" {
		return seam.HostDiagnosticSectionError{Code: string(typed.Code), Message: bound(typed.Message, 240), UnderlyingCause: typed.UnderlyingCause}
	}
	var ptr *seam.TypedError
	if errors.As(err, &ptr) && ptr != nil && ptr.Code != "" {
		return seam.HostDiagnosticSectionError{Code: string(ptr.Code), Message: bound(ptr.Message, 240), UnderlyingCause: ptr.UnderlyingCause}
	}
	message := secretAssignment.ReplaceAllString(err.Error(), "$1=[REDACTED]")
	message = bound(message, 240)
	return seam.HostDiagnosticSectionError{Code: "diagnostic_section_failed", Message: message,
		UnderlyingCause: seam.UnderlyingCause{Source: "internal/diaghost", Type: fmt.Sprintf("%T", err), Message: message}}
}

func requestedSections(requested []seam.HostDiagnosticsSection) []seam.HostDiagnosticsSection {
	if len(requested) != 0 {
		return requested
	}
	return []seam.HostDiagnosticsSection{seam.DiagnosticsSession, seam.DiagnosticsBuild, seam.DiagnosticsMetrics, seam.DiagnosticsComponents, seam.DiagnosticsHostTasks,
		seam.DiagnosticsStorage, seam.DiagnosticsConfigFile}
}

func validSection(name seam.HostDiagnosticsSection) bool {
	switch name {
	case seam.DiagnosticsSession, seam.DiagnosticsBuild, seam.DiagnosticsMetrics, seam.DiagnosticsComponents, seam.DiagnosticsHostTasks, seam.DiagnosticsToolFaces,
		seam.DiagnosticsStorage, seam.DiagnosticsConfigFile:
		return true
	default:
		return false
	}
}

func convertEntries(entries []diag.Entry) []seam.HostDiagnosticEntry {
	out := make([]seam.HostDiagnosticEntry, len(entries))
	for i, entry := range entries {
		var seq *int64
		if !entry.PreviousSession {
			value := entry.Seq
			seq = &value
		}
		out[i] = seam.HostDiagnosticEntry{Seq: seq, Time: entry.Time, Level: entry.Level,
			Module: entry.Module, Message: entry.Message, OperationID: entry.OperationID,
			TraceID: entry.TraceID, ErrorType: entry.ErrorType, Cause: entry.Cause,
			Attrs: entry.Attrs, PersonCan: entry.PersonCan, PreviousSession: entry.PreviousSession}
	}
	return out
}

func bound(value string, max int) string {
	value = strings.TrimSpace(value)
	if len(value) <= max {
		return value
	}
	return value[:max]
}

// SetStateChangeSink gives the diagnostics ring the sink the host diagnostics view is pushed through.
func (s *Service) SetStateChangeSink(sink seam.StateChangeSink) { s.ring.SetStateChangeSink(sink) }
