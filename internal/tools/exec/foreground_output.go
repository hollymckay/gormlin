package exec

import (
	"context"
	"errors"
	"strings"

	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const maxCapturedStreamBytes = int(objects.MaxSize)

var errPreviewCursor = errors.New("exec: retained foreground output cursor did not advance")

type foregroundOutput struct {
	coverage                   foregroundCoverage
	Stdout                     strings.Builder
	Stderr                     strings.Builder
	Truncated                  bool
	StdoutLimited              bool
	StderrLimited              bool
	LossSpans                  []outputLossSpan
	RedactedBytes              int64
	RedactionContextIncomplete bool
	// StdoutSpans and StderrSpans place each captured byte of a stream in the
	// job's common output address space, the cursor jobs output takes.
	StdoutSpans []streamSpan
	StderrSpans []streamSpan
	// ReadThrough is the cursor after the last byte this read covered.
	ReadThrough int64
}

// streamSpan is a run of one stream's captured bytes: stream bytes
// [StreamStart, StreamStart+Length) are job output bytes from Cursor on.
type streamSpan struct {
	StreamStart int64
	Cursor      int64
	Length      int64
}

// cursorOf returns the jobs output cursor of a captured stream byte. A byte
// past what was captured continues where this read stopped.
func (out *foregroundOutput) cursorOf(source seam.JobOutputSource, streamByte int64) int64 {
	spans := out.StdoutSpans
	if source == seam.JobStderr {
		spans = out.StderrSpans
	}
	for _, span := range spans {
		if streamByte >= span.StreamStart && streamByte < span.StreamStart+span.Length {
			return span.Cursor + streamByte - span.StreamStart
		}
	}
	return out.ReadThrough
}

func readForegroundOutput(ctx context.Context, service seam.CommandJobs, actor seam.JobControlActor, target seam.JobTarget, observation seam.JobForegroundResult) (foregroundOutput, error) {
	var out foregroundOutput
	out.coverage.observe(observation.ObservedQuota)
	out.coverage.observe(observation.Status.Output)
	if !out.coverage.canPreview(observation.Status) {
		return out, nil
	}
	cursor, readBytes := int64(0), 0
	maxReadBytes := 2 * maxCapturedStreamBytes
	for {
		remainingRead := maxReadBytes - readBytes
		if remainingRead <= 0 {
			out.Truncated = true
			out.ReadThrough = cursor
			return out, nil
		}
		page, err := service.Output(ctx, actor, seam.JobOutputQuery{JobTarget: target, Cursor: cursor,
			MaxBytes: min(seam.JobOutputQueryBytes, remainingRead)})
		if err != nil {
			// A page that failed after inspection can still carry the quota
			// loss it observed. Keep only that coverage; return no payload.
			if page.Coverage.JobTarget == target && hasQuotaLoss(&page.Coverage) {
				out.coverage.observe(&page.Coverage)
			}
			return foregroundOutput{coverage: out.coverage}, err
		}
		// A live job can cross its quota between any two reads. Drop even
		// earlier preview bytes before projecting or spilling either stream.
		coverage := page.Coverage
		out.coverage.observe(&coverage)
		if !out.coverage.canPreview(observation.Status) {
			return foregroundOutput{coverage: out.coverage}, nil
		}
		out.RedactedBytes += page.RedactedBytes
		out.RedactionContextIncomplete = out.RedactionContextIncomplete || page.RedactionContextIncomplete
		for _, part := range page.Parts {
			readBytes += int(part.End - part.Start)
			if part.Gap {
				out.LossSpans = append(out.LossSpans, outputLossSpan{Start: part.Start, End: part.End, Reason: part.GapReason})
				continue
			}
			dst, limited := outputBuilder(&out, part.Source)
			if dst == nil {
				out.Truncated = true
				continue
			}
			remaining := maxCapturedStreamBytes - dst.Len()
			if remaining <= 0 {
				*limited = true
				out.Truncated = true
				continue
			}
			data := part.Data
			if len(data) > remaining {
				data = data[:remaining]
				*limited = true
				out.Truncated = true
			}
			span := streamSpan{StreamStart: int64(dst.Len()), Cursor: part.Start, Length: int64(len(data))}
			if part.Source == seam.JobStderr {
				out.StderrSpans = append(out.StderrSpans, span)
			} else {
				out.StdoutSpans = append(out.StdoutSpans, span)
			}
			_, _ = dst.Write(data)
		}
		out.ReadThrough = page.NextCursor
		if !page.HasMore || readBytes >= maxReadBytes || (out.Stdout.Len() >= maxCapturedStreamBytes && out.Stderr.Len() >= maxCapturedStreamBytes) {
			out.Truncated = out.Truncated || page.HasMore
			return out, nil
		}
		if page.NextCursor <= cursor {
			return foregroundOutput{coverage: out.coverage}, errPreviewCursor
		}
		cursor = page.NextCursor
	}
}

func outputBuilder(out *foregroundOutput, source seam.JobOutputSource) (*strings.Builder, *bool) {
	switch source {
	case seam.JobStdout:
		return &out.Stdout, &out.StdoutLimited
	case seam.JobStderr:
		return &out.Stderr, &out.StderrLimited
	default:
		return nil, nil
	}
}
