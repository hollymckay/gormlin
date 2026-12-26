package dagcontrol_test

import (
	"github.com/jeffpierce/gormlin/internal/seam"
)

func (r *turnRig) cancel(id seam.OpaqueID, key string) {
	r.t.Helper()
	if _, err := r.service.ControlDAG(r.ctx, seam.DAGTaskCommand{Endpoint: r.endpoint, CommandID: seam.NewOpaqueID(), Action: seam.DAGActionCancel, RunID: id, TaskID: r.task(id, key).TaskID}); err != nil {
		r.t.Fatal(err)
	}
}
