package workexecution

import (
	"fmt"
	"log/slog"

	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (r *recoveryRig) add(prefix string, n, kind int) {
	for i := 0; i < n; i++ {
		r.write(fmt.Sprintf("%s-%03d", prefix, i), kind)
	}
}

func (r *recoveryRig) publishedCounts() map[seam.OpaqueID]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[seam.OpaqueID]int{}
	for id, n := range r.published {
		out[id] = n
	}
	return out
}

// fire runs the recovery retry the executor armed, as the loop does when its timer is due, and returns the delay
// it had been armed for.
func (r *recoveryRig) fire() time.Duration {
	r.t.Helper()
	at := r.e.retry.next()
	if at.IsZero() {
		r.t.Fatal("no recovery retry is armed")
	}
	r.e.retry.mu.Lock()
	delay := r.e.retry.recovery.delay
	r.e.retry.mu.Unlock()
	r.e.retry.due(at)
	r.pass()
	return delay
}

func (r *recoveryRig) idleInfos() []logRec {
	var out []logRec
	for _, rec := range r.logs.find("job result recovery idle") {
		if rec.level == slog.LevelInfo {
			out = append(out, rec)
		}
	}
	return out
}

// finalHeldCount is final_held on the store's last DEBUG count line of a recovery pass that owed no read retry.
func (r *recoveryRig) finalHeldCount() int {
	lines := r.logs.find("job result recovery owes no read retry")
	if len(lines) == 0 {
		return -1
	}
	return asInt(lines[len(lines)-1].attrs["final_held"])
}
