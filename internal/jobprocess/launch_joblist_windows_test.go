//go:build windows

package jobprocess

import (
	"context"
	"errors"

	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func startJobListFixture(t *testing.T, l *Launcher, ctx context.Context, spec seam.JobProcessSpec, sink seam.JobOutputSink) *process {
	t.Helper()
	owned, err := l.Start(ctx, spec, sink)
	if owned != nil {
		t.Cleanup(func() {
			if err := owned.Close(); err != nil {
				t.Errorf("owned fixture cleanup: %v (%v)", err, errors.Unwrap(err))
			}
		})
	}
	if err != nil {
		t.Fatalf("launch: %v (%v)", err, errors.Unwrap(err))
	}
	return owned.(*process)
}

func waitJobListFixture(t *testing.T, p *process) seam.JobProcessExit {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	exit, err := p.Wait(ctx)
	if err != nil || !exit.RootExited || !exit.GroupEmpty {
		t.Fatalf("owned fixture incomplete: exit=%+v error=%v", exit, err)
	}
	return exit
}
