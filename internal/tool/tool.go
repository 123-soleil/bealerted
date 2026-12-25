// Package tool handles the ba-tool command line.
package tool

import (
	"context"
	"fmt"
	"io"

	"github.com/bealerted/bealerted/internal/command"
)

const usage = `Usage: ba-tool <command>

Commands:
  check [--config <file>] [--alertmanager-config <file>]
        [--web-config-file <file>] [--templates <file>] [<rule file>...]
           Check the files, without starting anything. With a configuration, the
           files that it names are checked too, and the expressions in the
           language of their data source.
  replay --config <file> --from <time> [--to <time>] [--templates <file>]
         [<rule file>...]
           Evaluate the rules in the past, and write the series of the recording
           rules and the states of the alerts to the remote_write of the
           configuration. No alert is sent. The times are like
           2026-01-31T08:00:00Z, and --to is now by default.
           --max-points <number> is how many evaluations are asked for together,
           1000 by default. --rules-delay <duration> is the wait after each rule,
           until the storage shows its series to the next ones, 5s by default.
  test-rules [--config <file>] [--templates <file>] [--run <regexp>]
             <test file>...
           Run the unit tests of rules, in the format of "promtool test rules" or
           "vmalert-tool unittest", without any server. With a configuration,
           each rule is evaluated in the language of its data source. --run only
           runs the tests whose name matches.
  test-receiver [--config <file>] [--alertmanager-config <file>]
                [--channel <name>] [--label <name>=<value>]
                [--annotation <name>=<value>] [--external-url <address>]
                <receiver>
           Send a test alert to the channels of a receiver, then its end, and
           show the result of each one. --channel only tests one, such as
           'slack[0]'. --label and --annotation, repeated, change the alert.
  version, --version
           Show the version`

// Run is a command.Runner.
func Run(ctx context.Context, args []string, version string, stdout, stderr io.Writer) int {
	if command.IsVersion(args) {
		return command.PrintVersion(stdout, "ba-tool", version)
	}
	commands := map[string]func(args []string) (int, bool){
		"check":         func(args []string) (int, bool) { return checkCommand(args, stdout, stderr) },
		"replay":        func(args []string) (int, bool) { return replay(ctx, args, stderr) },
		"test-rules":    func(args []string) (int, bool) { return testRules(ctx, args, stdout, stderr) },
		"test-receiver": func(args []string) (int, bool) { return testReceiver(ctx, args, version, stdout, stderr) },
	}
	if len(args) > 0 && commands[args[0]] != nil {
		if code, ok := commands[args[0]](args[1:]); ok {
			return code
		}
	}
	_, _ = fmt.Fprintln(stderr, usage)
	return 2
}
