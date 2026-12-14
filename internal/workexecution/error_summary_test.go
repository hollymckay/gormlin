package workexecution

import (
	"fmt"
	"strings"
	"testing"
)

// causeless wraps nothing, like a jobs.Error made without a cause.
type causeless struct{}

func (causeless) Error() string { return "job_conflict: publication identity changed" }
func (causeless) Unwrap() error { return nil }

// A wrapper whose cause is nil is the leaf; its text must reach the summary
// (the "job result delivery retention incomplete" error logged cause "").
func TestBoundedErrorKeepsAWrapperWithoutACause(t *testing.T) {
	for _, err := range []error{&causeless{}, fmt.Errorf("record delivery: %w", &causeless{})} {
		if got := boundedError(err); !strings.Contains(got, "publication identity changed") {
			t.Fatalf("boundedError(%v) = %q; want the wrapper's own text", err, got)
		}
	}
}
