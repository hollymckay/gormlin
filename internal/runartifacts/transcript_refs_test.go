package runartifacts

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type stateSources struct {
	truthSources
	state    string
	revision int64 // 0 reads as 1
}

func (s *stateSources) ReadRun(context.Context, seam.OpaqueID) (RunInfo, error) {
	return RunInfo{Principal: "p", Revision: max(s.revision, 1), State: s.state}, nil
}
