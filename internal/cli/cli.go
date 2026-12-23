// Package cli handles the bealerted command line.
package cli

import (
	"fmt"
	"io"

	"github.com/bealerted/bealerted/internal/rules"
)

const usage = `Usage: bealerted <command>

Commands:
  check <file>...  Check rule files, patterns such as 'rules/*.yml' are accepted
  version          Show the version`

// Run executes the requested command and returns the exit code of the program:
// 0 on success, 1 on failure, 2 if the command line is wrong.
func Run(args []string, version string, stdout, stderr io.Writer) int {
	switch {
	case len(args) == 1 && args[0] == "version":
		if _, err := fmt.Fprintln(stdout, "bealerted", version); err != nil {
			return 1
		}
		return 0
	case len(args) > 1 && args[0] == "check":
		return check(args[1:], stdout, stderr)
	}
	_, _ = fmt.Fprintln(stderr, usage)
	return 2
}

func check(patterns []string, stdout, stderr io.Writer) int {
	code := 0
	files, err := rules.Load(patterns...)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		code = 1
	}
	for _, file := range files {
		count := 0
		for _, group := range file.Groups {
			count += len(group.Rules)
		}
		if _, err := fmt.Fprintf(stdout, "%s: valid, groups: %d, rules: %d\n", file.Path, len(file.Groups), count); err != nil {
			return 1
		}
	}
	return code
}
