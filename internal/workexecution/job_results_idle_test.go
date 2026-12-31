package workexecution

import (
	"fmt"
	"log/slog"
	"testing"
)

// Jeff's idle profile (2026-12-02 17:58-18:05 PT): 7970 retained jobs, about 19 results held final for the
// operator (parent chat active) and 9 waiting on archived chats, and a recovery pass every ~63 s that read all of
// them. Nothing those results wait for changes with time, so after the boot catch-up an idle executor must arm
// no recovery timer and read no job.
func TestIdleRecoveryArmsNoTimerForFinalHoldsAndArchivedParents(t *testing.T) {
	r := newRecoveryRig(t)
	retained := 0
	add := func(prefix string, n, kind int) {
		for i := 0; i < n; i++ {
			r.write(fmt.Sprintf("%s-%03d", prefix, i), kind)
			retained++
		}
	}
	add("plain", 250, plainJob)
	add("delivered", 50, deliveredJob)
	add("final", 19, finalHeldJob)
	add("archived", 9, archivedJob)

	examined, listed, lookups := r.pass() // the boot catch-up
	t.Logf("boot catch-up: retained=%d examined=%d listed_by_store_scans=%d parent_status_reads=%d", retained, examined, listed, lookups)
	if examined != 19+9 || listed != 0 {
		t.Errorf("boot catch-up examined %d of %d retained jobs and scanned %d, want only 19 final holds and 9 archived parents without a scan", examined, retained, listed)
	}
	armed := !r.e.retry.next().IsZero()
	passes, read := r.idleHour()
	t.Logf("idle hour after boot: recovery timer armed=%v, passes=%d, jobs read=%d", armed, passes, read)
	if armed || passes != 0 || read != 0 {
		t.Errorf("an idle executor with only final holds and archived parents ran %d recovery passes reading %d jobs in an hour (timer armed after boot: %v); want none", passes, read, armed)
	}
	infos, counts := r.logs.find("job result recovery idle"), r.logs.find("job result recovery owes no read retry")
	for _, rec := range append(infos, counts...) {
		t.Logf("%s %q %v", rec.level, rec.msg, rec.attrs)
	}
	if len(infos) != 1 || infos[0].level != slog.LevelInfo {
		t.Errorf("want one INFO 'job result recovery idle', got %d lines", len(infos))
	}
	if len(counts) != 1 || counts[0].level != slog.LevelDebug || asInt(counts[0].attrs["final_held"]) != 19 {
		t.Errorf("want one DEBUG count line with final_held=19, got %d lines", len(counts))
	}
}
