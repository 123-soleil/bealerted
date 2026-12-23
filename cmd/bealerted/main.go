// Command bealerted is the entry point of the program.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/bealerted/bealerted/internal/cli"
)

// version is set at build time by the Makefile (-ldflags).
var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli.Run(ctx, os.Args[1:], version, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
