package main

import (
	"flag"
	"fmt"
)

func printUsage(fs *flag.FlagSet) {
	out := fs.Output()
	fmt.Fprintln(out, "usage: gormlin [flags]")
	fmt.Fprintln(out, "  boots the host: diagnostics, configuration, homes, standing conversation,")
	fmt.Fprintln(out, "  then the shell window (unless --no-window or --dump-transcript).")
	fmt.Fprintln(out, "  exit codes: 0 ok, 1 boot failure (typed cause on stderr), 2 usage.")
	fs.PrintDefaults()
}
