package main

import (
	"os"

	"github.com/jeffpierce/gormlin/internal/inputchannel"
)

func sendInput(args []string) (bool, int) {
	if len(args) == 0 || args[0] != "send-input" {
		return false, 0
	}
	return true, inputchannel.SendMain(args[1:], os.Stdin, os.Stdout, os.Stderr)
}
