//go:build linux

package cef

// agent_webauthn_helper_linux.go -- one fresh SOCK_SEQPACKET connection per
// ceremony to the helper's abstract name: the listener's SO_PEERCRED uid is
// proven before the one request is sent, and one intact reply is read.

import (
	"context"
	"net"
	"syscall"
	"time"
)

// roundTrip sends packet once and returns the one reply read by deadline; ctx's end closes the connection, so a blocked read or write returns at once.
func (c *webAuthnHelperClient) roundTrip(ctx context.Context, deadline time.Time, packet []byte) ([]byte, error) {
	step := time.Now().Add(webAuthnHelperStep)
	if deadline.Before(step) {
		step = deadline
	}
	dialer := net.Dialer{Deadline: step}
	raw, err := dialer.DialContext(ctx, "unixpacket", c.socket)
	if err != nil {
		return nil, webAuthnFault("helper_unreachable")
	}
	conn := raw.(*net.UnixConn)
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if !c.peerProven(conn) {
		return nil, webAuthnFault("helper_unproven")
	}
	if conn.SetWriteDeadline(step) != nil {
		return nil, webAuthnFault("helper_send_failed")
	}
	if n, err := conn.Write(packet); err != nil || n != len(packet) {
		return nil, webAuthnFault("helper_send_failed")
	}
	if conn.SetReadDeadline(deadline) != nil {
		return nil, webAuthnFault("helper_send_failed")
	}
	buf := make([]byte, webAuthnHelperReplyMax+1)
	n, _, flags, _, err := conn.ReadMsgUnix(buf, nil)
	if err != nil || n == 0 || n > webAuthnHelperReplyMax || flags&syscall.MSG_TRUNC != 0 || ctx.Err() != nil {
		return nil, webAuthnFault("helper_reply_malformed")
	}
	return buf[:n], nil
}

// peerProven reports whether the listener's SO_PEERCRED uid is the helper's; an unreadable credential is no proof.
func (c *webAuthnHelperClient) peerProven(conn *net.UnixConn) bool {
	sc, err := conn.SyscallConn()
	if err != nil {
		return false
	}
	var cred *syscall.Ucred
	var credErr error
	if sc.Control(func(fd uintptr) {
		cred, credErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}) != nil {
		return false
	}
	return credErr == nil && cred != nil && cred.Uid == c.uid
}
