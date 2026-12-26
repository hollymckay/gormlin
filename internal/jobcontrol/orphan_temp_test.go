package jobcontrol

import (
	"context"

	"os"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type noLauncher struct{}

func (noLauncher) Start(context.Context, seam.JobProcessSpec, seam.JobOutputSink) (seam.JobProcess, error) {
	return nil, os.ErrInvalid
}
