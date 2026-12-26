package goalruntime

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// recordedUsage answers like the usage store: a request still running is
// reserved with no counters yet.
type recordedUsage struct {
	views map[seam.OpaqueID]seam.UsageAttemptView
	fail  error
}

func (u *recordedUsage) AttemptsByID(_ context.Context, ids []seam.OpaqueID) ([]seam.UsageAttemptView, error) {
	if u.fail != nil {
		return nil, u.fail
	}
	var out []seam.UsageAttemptView
	for _, id := range ids {
		if view, ok := u.views[id]; ok {
			out = append(out, view)
		}
	}
	return out, nil
}

// counted is a finished request as the usage store holds it: input includes
// its cache reads and cache writes, and the total is input plus output.
func counted(id string, read, write, fresh, output int64) seam.UsageAttemptView {
	input := read + write + fresh
	total := input + output
	return seam.UsageAttemptView{Attribution: seam.UsageAttribution{AttemptID: seam.OpaqueID(id)}, Coverage: "complete",
		Counters: seam.UsageCounters{InputTokens: &input, OutputTokens: &output, CacheReadTokens: &read, CacheWriteTokens: &write, TotalTokens: &total}}
}

func valueOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
