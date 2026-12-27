package main

import (
	"errors"
	"net"
	"os"
	"strings"
)

// remoteListenerSentence is what the person is told when the remote address
// cannot be opened. The log call that adds the row and the call that
// withdraws it both take it from here.
func remoteListenerSentence(address string, err error) string {
	const effect = " Phones and other computers cannot open Gormlin until then."
	reason := listenReason(err)
	if strings.Contains(reason, "address already in use") || strings.Contains(reason, "only one usage of each socket address") {
		return "Free " + address + " or start Gormlin on another address with --remote-listen." + effect
	}
	return "Gormlin cannot open " + address + " (" + reason + "). Start Gormlin with another address in --remote-listen." + effect
}

// listenReason is the operating system's own plain reason for a failed
// listen, without the "listen tcp host:port: bind:" prefix.
func listenReason(err error) string {
	var op *net.OpError
	if errors.As(err, &op) && op.Err != nil {
		err = op.Err
	}
	var sys *os.SyscallError
	if errors.As(err, &sys) && sys.Err != nil {
		err = sys.Err
	}
	return strings.ToLower(err.Error())
}
