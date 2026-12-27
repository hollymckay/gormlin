//go:build linux

package main

// browser_mcp_service_peer.go covers service peer and input connections.

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// browserMCPPeerOther judges the kernel's answer for a connected Unix peer. Outside this pid
// namespace a peer shows as pid 0, as does no peer at all, whose uid the kernel gives as -1.
func browserMCPPeerOther(cred unix.Ucred, self int, outside bool) bool {
	if int(cred.Uid) == self {
		return false
	}
	if outside {
		return cred.Pid == 0 && cred.Uid != ^uint32(0)
	}
	return cred.Pid > 0
}

// checkBrowserMCPPeer refuses an input that is not a Unix socket whose peer is
// another account than self, so the profile never runs under its client's account.
func checkBrowserMCPPeer(in *os.File, self int, outside bool) error {
	refused := errors.New("gormlin: --browser-mcp-profile serves only a Unix socket from another account; connect with --browser-mcp-connect")
	raw, err := in.SyscallConn()
	if err != nil {
		return refused
	}
	other := false
	err = raw.Control(func(fd uintptr) {
		domain, err := unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_DOMAIN)
		if err != nil || domain != unix.AF_UNIX {
			return
		}
		if _, err := unix.Getpeername(int(fd)); err != nil {
			return
		}
		cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		other = err == nil && browserMCPPeerOther(*cred, self, outside)
	})
	if err != nil || !other {
		return refused
	}
	return nil
}

// browserMCPStopInput is in until SIGTERM, then at its end, so a service stop
// ends the engine in order. SIGPIPE is caught, not ignored (a child resets it):
// a client gone before its reply must not kill the front ahead of the last save.
func browserMCPStopInput(in io.Reader) (io.Reader, func()) {
	stop, pipes := make(chan os.Signal, 1), make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)
	signal.Notify(pipes, syscall.SIGPIPE)
	r, w := io.Pipe()
	go func() {
		_, err := io.Copy(w, in)
		w.CloseWithError(err)
	}()
	done := make(chan struct{})
	go func() {
		select {
		case <-stop:
			w.Close()
		case <-done:
		}
	}()
	return r, func() {
		close(done)
		signal.Stop(stop)
		signal.Stop(pipes)
		r.Close()
	}
}

// browserMCPConnect copies stdin and stdout to the service's socket and does
// nothing else. End of stdin closes the write side only, so the last save runs.
func browserMCPConnect(path string, in io.Reader, out, stderr io.Writer) int {
	if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
		fmt.Fprintln(stderr, "gormlin: --browser-mcp-connect needs an absolute socket path")
		return exitUsage
	}
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		fmt.Fprintln(stderr, "gormlin: the browser service did not accept the connection; check that its socket unit runs and that this account may use it")
		return exitFailure
	}
	defer conn.Close()
	go func() {
		_, _ = io.Copy(conn, in)
		_ = conn.CloseWrite()
	}()
	if _, err := io.Copy(out, conn); err != nil {
		fmt.Fprintln(stderr, "gormlin: the browser service connection broke")
		return exitFailure
	}
	return exitOK
}
