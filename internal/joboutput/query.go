package joboutput

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type captureRow struct {
	target         seam.JobTarget
	durableThrough int64
	retainedBytes  int64
	droppedBytes   int64
	reservedBytes  int64
	reservedChunks int64
	closed         bool
	drainComplete  bool
	unobservedTail bool
	lossReasons    []string
}

type segmentRow struct {
	start, end int64
	source     seam.JobOutputSource
	data       []byte
	masked     []bool
	// A model text projection has variable-width display bytes but keeps
	// the raw byte length and offset map for coverage and pagination.
	text      []byte
	widths    []uint8
	gapBefore bool // unretained output lies between this line and the one before it in the log
}

func rowFromCoverage(c seam.JobOutputCoverage) captureRow {
	return captureRow{
		target: c.JobTarget, durableThrough: c.DurableThrough, retainedBytes: c.RetainedBytes,
		droppedBytes: c.DroppedBytes, reservedBytes: c.ReservedBytes, reservedChunks: c.ReservedChunks,
		closed: c.Closed, drainComplete: c.DrainComplete, unobservedTail: c.UnobservedTail,
		lossReasons: append([]string{}, c.LossReasons...),
	}
}

// addReason records reason (at most eight are kept) and reports whether it is new.
func (r *captureRow) addReason(reason string) bool {
	for _, existing := range r.lossReasons {
		if existing == reason {
			return false
		}
	}
	if len(r.lossReasons) < 8 {
		r.lossReasons = append(r.lossReasons, reason)
	}
	return true
}

func (r *captureRow) removeReason(reason string) {
	kept := r.lossReasons[:0]
	for _, existing := range r.lossReasons {
		if existing != reason {
			kept = append(kept, existing)
		}
	}
	r.lossReasons = kept
}

func hasOutputReason(reasons []string, reason string) bool {
	for _, existing := range reasons {
		if existing == reason {
			return true
		}
	}
	return false
}

func (r captureRow) coverage() seam.JobOutputCoverage {
	lossReasons := make([]string, len(r.lossReasons))
	copy(lossReasons, r.lossReasons)
	return seam.JobOutputCoverage{
		JobTarget: r.target, DurableThrough: r.durableThrough, RetainedBytes: r.retainedBytes,
		DroppedBytes: r.droppedBytes, ReservedBytes: r.reservedBytes, ReservedChunks: r.reservedChunks,
		Closed: r.closed, DrainComplete: r.drainComplete, UnobservedTail: r.unobservedTail,
		LossReasons: lossReasons,
	}
}

func decodeLine(raw []byte, line *logLine) error {
	if err := json.Unmarshal(raw, line); err != nil {
		return outputErr(seam.CodeJobInvalid, "output log line is corrupt")
	}
	return nil
}

// inspect is the live capture's view while it runs, else the coverage in the
// job file. A capture that never closed has an unobserved tail.
func (s *Store) inspect(ctx context.Context, target seam.JobTarget) (seam.JobOutputCoverage, error) {
	if c := s.liveCapture(target); c != nil {
		return c.coverage(), nil
	}
	record, err := s.jobs.Get(ctx, target)
	if err != nil {
		return seam.JobOutputCoverage{}, err
	}
	if record.Output != nil && record.Output.Closed {
		// The coverage the capture recorded when it closed is its coverage;
		// every page of a read comes through here, so the log is not re-read.
		return rowFromCoverage(*record.Output).coverage(), nil
	}
	row := captureRow{target: target, lossReasons: []string{}}
	if record.Output != nil {
		row = rowFromCoverage(*record.Output)
		row.target = target
	}
	lines, err := s.fromLog(ctx, target, &row)
	if err != nil {
		return seam.JobOutputCoverage{}, err
	}
	if record.Output == nil && lines == 0 {
		return seam.JobOutputCoverage{}, outputErr(seam.CodeJobMissing, "output capture was not found")
	}
	if !row.closed {
		row.unobservedTail = true
		row.addReason(lossUnobservedTail)
	}
	return row.coverage(), nil
}

func (s *Store) Inspect(ctx context.Context, target seam.JobTarget) (seam.JobOutputCoverage, error) {
	if !validTarget(target) {
		return seam.JobOutputCoverage{}, outputErr(seam.CodeJobInvalid, "output target is incomplete")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	finish, err := s.beginOutputOwner(ctx, target)
	if err != nil {
		return seam.JobOutputCoverage{}, err
	}
	defer finish()
	return s.inspect(ctx, target)
}

var errPageFull = errors.New("page full")

func (s *Store) Read(ctx context.Context, query seam.JobOutputQuery) (seam.JobOutputPage, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !validTarget(query.JobTarget) || query.Cursor < 0 {
		return seam.JobOutputPage{}, outputErr(seam.CodeJobInvalid, "output query target or cursor is invalid")
	}
	finish, err := s.beginOutputOwner(ctx, query.JobTarget)
	if err != nil {
		return seam.JobOutputPage{}, err
	}
	defer finish()
	maxBytes := query.MaxBytes
	if maxBytes <= 0 || maxBytes > seam.JobOutputQueryBytes {
		maxBytes = seam.JobOutputQueryBytes
	}
	coverage, err := s.inspect(ctx, query.JobTarget)
	if err != nil {
		coverage, err = s.pendingCoverage(ctx, query.JobTarget, err)
	}
	if err != nil {
		return seam.JobOutputPage{}, err
	}
	row := rowFromCoverage(coverage)
	through := min(query.Cursor+int64(maxBytes), row.durableThrough)
	// A capture that closed with nothing unobserved has a finished log: a torn
	// last line is damage, and it fails this read rather than reading as
	// output that was not retained.
	finished := coverage.Closed && !coverage.UnobservedTail
	window := pageWindow{cursor: query.Cursor, through: through, durable: row.durableThrough,
		context: redactionContextBytes, finished: finished, required: row.retainedBytes > 0, decodeWindowsText: query.DecodeWindowsText}
	// Small output is masked whole, once, and every page is cut from that;
	// larger output reads the page plus each returned stream's context.
	read := s.projectedSegments
	if masksWhole(row) {
		read = s.wholeProjection
	}
	projected, err := read(ctx, query.JobTarget, window)
	if err != nil {
		return seam.JobOutputPage{Coverage: coverage}, err // coverage only: this page still failed
	}
	segments := projected.segments

	page := seam.JobOutputPage{Coverage: coverage, Parts: make([]seam.JobOutputPart, 0), RequestedCursor: query.Cursor, NextCursor: query.Cursor}
	page.RedactionContextIncomplete = coverage.UnobservedTail || !coverage.Closed || coverage.DroppedBytes > 0 || projected.gapSeen
	if projected.next < 0 && projected.lastEnd < row.durableThrough {
		page.RedactionContextIncomplete = true // the log ends before the covered output does
	}
	position, dataBytes := query.Cursor, 0
	stoppedBeforeEnd := false
	for _, segment := range segments {
		if segment.end <= position {
			continue
		}
		if segment.start >= through {
			break // context after the page: the next page returns it
		}
		if len(page.Parts) >= seam.JobOutputQueryParts {
			stoppedBeforeEnd = true
			break
		}
		if segment.start > position {
			page.RedactionContextIncomplete = true
			end := segment.start
			if end > row.durableThrough {
				end = row.durableThrough
			}
			if end > position {
				page.Parts = append(page.Parts, seam.JobOutputPart{Start: position, End: end, Gap: true, GapReason: gapReason(row)})
				position = end
			}
		}
		// A gap is a part too. If it used the final slot, leave this retained
		// segment at the next cursor instead of adding a 129th part or hiding it.
		if position >= row.durableThrough || dataBytes >= maxBytes || len(page.Parts) >= seam.JobOutputQueryParts {
			stoppedBeforeEnd = true
			break
		}
		if segment.end <= position {
			continue
		}
		start := segment.start
		if position > start {
			start = position
		}
		offset := int(start - segment.start)
		take := len(segment.data) - offset
		available := take
		if remaining := maxBytes - dataBytes; take > remaining {
			take = remaining
		}
		for _, masked := range segment.masked[offset : offset+take] {
			if masked {
				page.RedactedBytes++
			}
		}
		item := seam.JobOutputPart{Start: start, End: start + int64(take), Source: segment.source}
		if segment.widths != nil {
			from := projectedWidth(segment.widths[:offset])
			to := from + projectedWidth(segment.widths[offset:offset+take])
			item.Data = append([]byte(nil), segment.text[from:to]...)
			item.WindowsTextProjected = true
		} else {
			item.Data = append([]byte(nil), segment.data[offset:offset+take]...)
		}
		page.Parts = append(page.Parts, item)
		position, dataBytes = start+int64(take), dataBytes+take
		if take < available {
			stoppedBeforeEnd = true
			break
		}
	}
	if !stoppedBeforeEnd && position < row.durableThrough && len(page.Parts) < seam.JobOutputQueryParts {
		// Every line of the window is used up. What follows is unretained up to
		// the next line of the log, or to the end of the covered output when the
		// log has no more lines. A next line that starts here is simply the next page.
		end := row.durableThrough
		if projected.next >= 0 {
			end = projected.next
		}
		if end > position {
			page.Parts = append(page.Parts, seam.JobOutputPart{Start: position, End: end, Gap: true, GapReason: gapReason(row)})
			position = end
		}
	}
	page.NextCursor = position
	// UnobservedTail is a coverage gap, not a promise of another readable
	// committed page. Consumers can refresh a live job independently of paging.
	page.HasMore = page.NextCursor < row.durableThrough
	return page, nil
}

func gapReason(row captureRow) string {
	if len(row.lossReasons) > 0 {
		return row.lossReasons[0]
	}
	return "not_retained"
}

// pendingCoverage answers a read in the gap between admission and the launch
// goroutine opening the capture: the job exists and has produced nothing, which
// is an empty open capture, not a missing one. Recovery still treats a job with
// no capture as never launched through Inspect, which stays strict.
func (s *Store) pendingCoverage(ctx context.Context, target seam.JobTarget, cause error) (seam.JobOutputCoverage, error) {
	var typed *Error
	if !errors.As(cause, &typed) || typed.Code != seam.CodeJobMissing {
		return seam.JobOutputCoverage{}, cause
	}
	record, err := s.jobs.Get(ctx, target)
	if err != nil || (record.State != seam.JobAccepted && record.State != seam.JobStarting) {
		return seam.JobOutputCoverage{}, cause
	}
	return seam.JobOutputCoverage{JobTarget: target, LossReasons: []string{}}, nil
}
