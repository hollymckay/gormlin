package jobcontrol

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type panicBoundaryProcess struct {
	panicErr                   error
	terminateCalls, closeCalls int
}

func (*panicBoundaryProcess) Identity() seam.HostProcessIdentity {
	return seam.HostProcessIdentity{MachineID: "machine", PID: 42, CreationToken: "token"}
}
func (p *panicBoundaryProcess) Terminate(context.Context) error {
	p.terminateCalls++
	panic(p.panicErr)
}
func (p *panicBoundaryProcess) Close() error { p.closeCalls++; panic(p.panicErr) }
func (*panicBoundaryProcess) Wait(ctx context.Context) (seam.JobProcessExit, error) {
	<-ctx.Done()
	return seam.JobProcessExit{}, ctx.Err()
}
func (*panicBoundaryProcess) ObserveCleanup(ctx context.Context) (seam.JobProcessExit, error) {
	<-ctx.Done()
	return seam.JobProcessExit{}, ctx.Err()
}
