package seam

import "context"

type batchFirstDoneKey struct{}

// done closes when the first call of a batch of several parallel tool calls
// has finished. A foreground command that still runs then moves to the
// background, so that finished results do not wait for it.
func WithBatchFirstDone(ctx context.Context, done <-chan struct{}) context.Context {
	return context.WithValue(ctx, batchFirstDoneKey{}, done)
}

// BatchFirstDone returns that channel; nil means the call runs alone.
func BatchFirstDone(ctx context.Context) <-chan struct{} {
	if ctx == nil {
		return nil
	}
	done, ok := ctx.Value(batchFirstDoneKey{}).(<-chan struct{})
	if !ok {
		return nil
	}
	return done
}
