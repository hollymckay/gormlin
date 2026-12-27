//go:build !linux

package cef

import (
	"context"
	"time"
)

// roundTrip has no transport off Linux, because the helper's abstract SOCK_SEQPACKET name and SO_PEERCRED are Linux's; every ceremony fails.
func (c *webAuthnHelperClient) roundTrip(context.Context, time.Time, []byte) ([]byte, error) {
	return nil, webAuthnFault("helper_unreachable")
}
