package jobs_test

import (
	"github.com/jeffpierce/gormlin/internal/seam"
)

type unusedLauncher struct{ seam.JobProcessLauncher }
