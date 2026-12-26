//go:build windows || darwin || linux

package shell

import (
	"context"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type pageStateHostStub struct {
	active   bool
	closing  chan struct{}
	closed   chan struct{}
	messages []string
}

func (h *pageStateHostStub) PostShellMessage(_ context.Context, _ cef.Handle, message string, _ seam.ModuleName) error {
	if !h.active {
		return cef.ErrShellNotReady
	}
	h.messages = append(h.messages, message)
	return nil
}

func (h *pageStateHostStub) WindowClosing() <-chan struct{} { return h.closing }
func (h *pageStateHostStub) WindowClosed() <-chan struct{}  { return h.closed }
