// Package cli handles the bealerted command line.
package cli

import (
	"fmt"
	"io"
)

const usage = "Usage: bealerted version"

// Run executes the requested command and returns the exit code of the program.
func Run(args []string, version string, stdout, stderr io.Writer) int {
	if len(args) == 1 && args[0] == "version" {
		if _, err := fmt.Fprintln(stdout, "bealerted", version); err != nil {
			return 1
		}
		return 0
	}
	_, _ = fmt.Fprintln(stderr, usage)
	return 2
}
