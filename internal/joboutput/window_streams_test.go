package joboutput

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type piece struct {
	source seam.JobOutputSource
	data   []byte
}

// writeClosed leaves pieces as a finished capture does: one log line each and
// the closed coverage in the job file.
func (r *captureRig) writeClosed(pieces []piece) seam.JobTarget {
	r.t.Helper()
	target := r.admit()
	var at int64
	for _, p := range pieces {
		line := logLine{Start: at, End: at + int64(len(p.data)), Source: p.source, Data: p.data}
		if err := r.h.Files.AppendJSONL(logPath(target), line); err != nil {
			r.t.Fatal(err)
		}
		at = line.End
	}
	cov := seam.JobOutputCoverage{JobTarget: target, DurableThrough: at, RetainedBytes: at,
		ReservedBytes: at + int64(len(pieces))*seam.JobOutputChunkOverheadBytes, ReservedChunks: int64(len(pieces)), Closed: true, DrainComplete: true}
	if err := r.repo.RecordOutput(context.Background(), target, cov); err != nil {
		r.t.Fatal(err)
	}
	return target
}
