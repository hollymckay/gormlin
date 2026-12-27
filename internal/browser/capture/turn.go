package capture

import (
	"context"
	"errors"
	"time"
)

// slot admits one picture at a time, of a page or of the whole window.
var slot = make(chan struct{}, 1)

// InTurn is the way to take any picture: it waits for the one slot, then asks
// allowed, and only then lets take touch the page. take keeps the slot until it
// returns, also after the caller stopped waiting (ctx ended, or eight seconds).
func InTurn(ctx context.Context, allowed func() error, take func(context.Context) (Result, error)) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	select {
	case slot <- struct{}{}:
	case <-ctx.Done():
		return Result{}, contextError(ctx, "capture_admission")
	}
	var result Result
	var err error
	done := make(chan struct{})
	go func() {
		defer func() { <-slot; close(done) }()
		if allowed != nil {
			err = allowed()
		}
		if err == nil {
			result, err = take(ctx)
		}
	}()
	select {
	case <-done:
		return result, err
	case <-ctx.Done():
		return Result{}, contextError(ctx, "capture_not_finished")
	}
}

func contextError(ctx context.Context, stage string) error {
	code := "cancelled"
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		code = "timeout"
	}
	return &Error{Code: code, Stage: stage}
}
