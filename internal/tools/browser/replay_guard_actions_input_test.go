package browser

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func TestReplayGuardTypeIntoSelectorBindsMeasuredDocument(t *testing.T) {
	target := Target{
		Context:    seam.BrowserReadContext{BrowserID: 7, FrameID: "frame", RendererID: "renderer", ContextID: "context"},
		ObservedAt: "now",
	}
	var dispatchID string
	var received []string
	family := Family{DOM: measuredInputDOM{target: target}, Host: measuredInputHost{observe: func(ctx context.Context, unit string) {
		received = append(received, unit)
		if expected, ok := seam.BrowserInputContext(ctx); !ok || expected != target.Context {
			t.Fatalf("%s got context %v (valid %t), want %v", unit, expected, ok, target.Context)
		}
		dispatch, ok := diag.DispatchFrom(ctx)
		if !ok || (dispatchID != "" && dispatch.ID != dispatchID) {
			t.Fatalf("%s got dispatch %v, want one common dispatch ID", unit, dispatch)
		}
		dispatchID = dispatch.ID
	}}}
	result, err := family.typeIntoSelector(context.Background(), map[string]any{"selector": "input", "text": "a", "submit": true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(received, ",") != "move,click,a,enter" {
		t.Fatalf("input units = %v", received)
	}
	var output actionResult
	if len(result.Blocks) != 1 || json.Unmarshal(result.Blocks[0].Data, &output) != nil || output.Outcome != "issued" {
		t.Fatalf("want issued outcome, got %s", result.Content)
	}
	for _, tc := range []struct {
		name      string
		hasValue  bool
		visibleAt int
		delay     time.Duration
		failAgain bool
	}{
		{name: "empty", hasValue: true},
		{name: "slow first read", hasValue: true, visibleAt: 1, delay: 1500 * time.Millisecond},
		{name: "failed repeat", hasValue: true, failAgain: true},
		{name: "delayed", hasValue: true, visibleAt: 2},
		{name: "wrapper"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				dispatchID, received = "", nil
				reads := 0
				family.DOM = observedInputDOM{measuredInputDOM: measuredInputDOM{target: target}, read: func(ctx context.Context) (TargetReadback, error) {
					reads++
					if reads == 1 && tc.delay > 0 {
						select {
						case <-ctx.Done():
							return TargetReadback{}, ctx.Err()
						case <-time.After(tc.delay):
						}
					}
					if reads > 1 && tc.failAgain {
						return TargetReadback{}, errors.New("read failed")
					}
					r := TargetReadback{Context: target.Context, HasValue: tc.hasValue}
					if tc.visibleAt > 0 && reads >= tc.visibleAt && received[len(received)-1] != "enter" {
						r.Value = "a"
					}
					return r, nil
				}}
				res, err := family.typeIntoSelector(context.Background(), map[string]any{"selector": "input", "text": "a", "submit": true})
				units := strings.Join(received, ",")
				if tc.hasValue && tc.visibleAt == 0 {
					var failure *Error
					want := "the field is empty after typing; read the page before you type again"
					if tc.failAgain {
						want = "the field could not be read again after typing; read the page before you type again"
					}
					if !errors.As(err, &failure) || !failure.EffectUncertain() || failure.Message != want || units != "move,click,a" || reads < 2 {
						t.Fatalf("submission refusal: err=%v units=%s reads=%d", err, units, reads)
					}
					return
				}
				if err != nil || units != "move,click,a,enter" {
					t.Fatalf("submit: err=%v units=%s", err, units)
				}
				var out actionResult
				if tc.hasValue && (json.Unmarshal(res.Blocks[0].Data, &out) != nil || out.Readback == nil || *out.Readback != "a") {
					t.Fatalf("missing pre-submit text after %d reads", reads)
				}
			})
		})
	}
}

type measuredInputDOM struct {
	DOM
	target Target
}

func (d measuredInputDOM) ResolveTarget(context.Context, string) (Target, error) {
	return d.target, nil
}

type measuredInputHost struct {
	BrowserHost
	observe func(context.Context, string)
}

func (h measuredInputHost) ConfirmsInputDelivery() bool { return true }

func (h measuredInputHost) MouseMove(ctx context.Context, _, _ float64) error {
	h.observe(ctx, "move")
	return nil
}

func (h measuredInputHost) MouseClick(ctx context.Context, _, _ float64) error {
	h.observe(ctx, "click")
	return nil
}

func (h measuredInputHost) Key(ctx context.Context, event KeyEvent) error {
	if event.IsEnter {
		h.observe(ctx, "enter")
	} else {
		h.observe(ctx, string(event.Character))
	}
	return nil
}

type observedInputDOM struct {
	measuredInputDOM
	QualifiedDOM
	read func(context.Context) (TargetReadback, error)
}

func (d observedInputDOM) ReadTargetValue(ctx context.Context, _ Target, _ string) (TargetReadback, error) {
	return d.read(ctx)
}
