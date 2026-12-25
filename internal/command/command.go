// Package command has what the programs of the project have in common: their start, their
// version and their options.
package command

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	_ "time/tzdata" // For the time zones of the time intervals, on systems without them.
)

// Runner executes a command line and returns the exit code of the program: 0 on success, 1 on
// failure, 2 if the command line is wrong. Canceling the context stops the program properly.
type Runner func(ctx context.Context, args []string, version string, stdout, stderr io.Writer) int

// Main runs a program and exits. The version is the one of the Makefile, or empty.
func Main(run Runner, version string) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], currentVersion(version), os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// currentVersion also knows the version of a program built without the Makefile, such as
// with "go install".
func currentVersion(version string) string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && strings.HasPrefix(info.Main.Version, "v") {
		return strings.TrimPrefix(info.Main.Version, "v")
	}
	return "dev"
}

// IsVersion tells whether the command line asks for the version.
func IsVersion(args []string) bool {
	return len(args) == 1 && (args[0] == "version" || args[0] == "--version")
}

// PrintVersion shows the version of a program, and returns its exit code.
func PrintVersion(stdout io.Writer, program, version string) int {
	if _, err := fmt.Fprintln(stdout, program, version); err != nil {
		return 1
	}
	return 0
}

// Repeated defines an option that can be given several times.
func Repeated(flags *flag.FlagSet, name string) *[]string {
	var values []string
	flags.Func(name, "", func(text string) error {
		values = append(values, text)
		return nil
	})
	return &values
}
