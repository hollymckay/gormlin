package ollama

import (
	"sync"
	"testing"

	"github.com/jeffpierce/gormlin/internal/diag"
)

// unitEvents records this package's events of the given kinds. The unit
// listener is process-wide, so tests that use it do not run in parallel.
func unitEvents(t *testing.T, kinds ...string) func() []diag.UnitEvent {
	t.Helper()
	var mu sync.Mutex
	var got []diag.UnitEvent
	diag.SetUnitListener(func(ev diag.UnitEvent) {
		for _, kind := range kinds {
			if ev.Kind == kind {
				mu.Lock()
				got = append(got, ev)
				mu.Unlock()
			}
		}
	})
	t.Cleanup(func() { diag.SetUnitListener(nil) })
	return func() []diag.UnitEvent {
		mu.Lock()
		defer mu.Unlock()
		return append([]diag.UnitEvent(nil), got...)
	}
}
