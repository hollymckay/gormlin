//go:build !linux

package capture

import "context"

// HiddenHold is Linux work (hidden_linux.go): Windows and macOS compose a
// hidden page's window without help, and the capture itself takes a new frame.
type HiddenHold struct{}

func HoldHidden(context.Context, uintptr) (*HiddenHold, error) { return &HiddenHold{}, nil }
func (*HiddenHold) Settle(context.Context) error               { return nil }
func (*HiddenHold) Close()                                     {}
