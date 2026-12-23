// Package cli handles the bealerted command line.
package cli

import (
	"flag"
	"fmt"
	"io"

	"github.com/bealerted/bealerted/internal/config"
	"github.com/bealerted/bealerted/internal/rules"
)

const usage = `Usage: bealerted <command>

Commands:
  check [--config <file>] [<rule file>...]
           Check the configuration and rule files. Patterns such as
           'rules/*.yml' are accepted. With a configuration, expressions are
           checked in the language of their data source.
  version  Show the version`

// Run executes the requested command and returns the exit code of the program:
// 0 on success, 1 on failure, 2 if the command line is wrong.
func Run(args []string, version string, stdout, stderr io.Writer) int {
	switch {
	case len(args) == 1 && args[0] == "version":
		if _, err := fmt.Fprintln(stdout, "bealerted", version); err != nil {
			return 1
		}
		return 0
	case len(args) > 0 && args[0] == "check":
		flags := flag.NewFlagSet("check", flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		configFile := flags.String("config", "", "")
		if err := flags.Parse(args[1:]); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			break
		}
		if *configFile == "" && flags.NArg() == 0 {
			break
		}
		return check(*configFile, flags.Args(), stdout, stderr)
	}
	_, _ = fmt.Fprintln(stderr, usage)
	return 2
}

func check(configFile string, patterns []string, stdout, stderr io.Writer) int {
	var resolve rules.Resolver
	if configFile != "" {
		// Rules cannot be checked without their data sources.
		c, err := config.Load(configFile)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
		resolve = c.Resolve
		if _, err := fmt.Fprintf(stdout, "%s: valid, data sources: %d\n", configFile, len(c.Datasources)); err != nil {
			return 1
		}
	}
	code := 0
	files, err := rules.Load(resolve, patterns...)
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
