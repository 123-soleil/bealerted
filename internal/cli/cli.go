// Package cli handles the bealerted command line.
package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"

	"github.com/bealerted/bealerted/internal/config"
	"github.com/bealerted/bealerted/internal/evaluation"
	"github.com/bealerted/bealerted/internal/rules"
)

const usage = `Usage: bealerted <command>

Commands:
  check [--config <file>] [<rule file>...]
           Check the configuration and rule files. Patterns such as
           'rules/*.yml' are accepted. With a configuration, expressions are
           checked in the language of their data source.
  run --config <file> <rule file>...
           Evaluate the rules, log the changes of the alerts and send
           them to the Alertmanagers of the configuration.
  version  Show the version`

// Run executes the requested command and returns the exit code of the program:
// 0 on success, 1 on failure, 2 if the command line is wrong. Canceling the
// context stops the program properly.
func Run(ctx context.Context, args []string, version string, stdout, stderr io.Writer) int {
	switch {
	case len(args) == 1 && args[0] == "version":
		if _, err := fmt.Fprintln(stdout, "bealerted", version); err != nil {
			return 1
		}
		return 0
	case len(args) > 0 && (args[0] == "check" || args[0] == "run"):
		flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		configFile := flags.String("config", "", "")
		if err := flags.Parse(args[1:]); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			break
		}
		patterns := flags.Args()
		if args[0] == "run" && *configFile != "" && len(patterns) > 0 {
			return run(ctx, *configFile, patterns, stderr)
		}
		if args[0] == "check" && (*configFile != "" || len(patterns) > 0) {
			return check(*configFile, patterns, stdout, stderr)
		}
	}
	_, _ = fmt.Fprintln(stderr, usage)
	return 2
}

func check(configFile string, patterns []string, stdout, stderr io.Writer) int {
	var (
		resolve       rules.Resolver
		configuration *config.Config
	)
	if configFile != "" {
		// Rules cannot be checked without their data sources.
		c, err := config.Load(configFile)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
		configuration, resolve = c, c.Resolve
		if _, err := fmt.Fprintf(stdout, "%s: valid, data sources: %d, Alertmanagers: %d\n", configFile, len(c.Datasources), len(c.Alertmanagers)); err != nil {
			return 1
		}
	}
	code := 0
	files, err := rules.Load(resolve, patterns...)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		code = 1
	}
	if configuration != nil {
		if err := evaluation.Check(configuration, files); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			code = 1
		}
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

func run(ctx context.Context, configFile string, patterns []string, stderr io.Writer) int {
	fail := func(err error) int {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	c, err := config.Load(configFile)
	if err != nil {
		return fail(err)
	}
	files, err := rules.Load(c.Resolve, patterns...)
	if err != nil {
		return fail(err)
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	engine, err := evaluation.New(c, files, log)
	if err != nil {
		return fail(err)
	}
	log.Info("started", "groups", len(engine.Groups()))
	engine.Run(ctx)
	log.Info("stopped")
	return 0
}
