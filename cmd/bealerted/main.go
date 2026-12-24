// Command bealerted is the entry point of the program.
package main

import (
	"context"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	_ "time/tzdata" // For the time zones of the time intervals, on systems without them.

	"github.com/bealerted/bealerted/internal/cli"
)

// version is set at build time by the Makefile (-ldflags).
var version string

// currentVersion also knows the version of a program built without the Makefile, such as
// with "go install".
func currentVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && strings.HasPrefix(info.Main.Version, "v") {
		return strings.TrimPrefix(info.Main.Version, "v")
	}
	return "dev"
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli.Run(ctx, os.Args[1:], currentVersion(), os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
