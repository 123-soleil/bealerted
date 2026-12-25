// Package cli handles the bealerted command line.
package cli

import (
	"context"
	"fmt"
	"io"

	"github.com/bealerted/bealerted/internal/command"
)

const usage = `Usage: bealerted <command>

Commands:
  run --config <file> [--alertmanager-config <file>] [<option>...]
      [<rule file>...]
           Evaluate the rules, group the alerts and notify the receivers. The
           configuration has all the settings: rule_files, route, receivers...
           SIGHUP reloads the files.
           --alertmanager-config <file> is optional: it takes the file of an
           Alertmanager, as it is. What the configuration also has replaces it.
           Without a configuration, bealerted then only replaces Alertmanager.
           The other options replace a setting of the configuration:
           <rule file>... replaces rule_files. Patterns such as 'rules/*.yml'
           and 'rules/**/*.yml' are accepted.
           --templates <file>, repeated for each file or pattern, replaces
           rule_templates: the templates that the rules can call.
           --listen <address> is the address of the API, of ba-ui and of the
           metrics, localhost:8880 by default. If it is empty, there is none.
           --socket <path> is a Unix socket that gives the same, in addition to
           --listen.
           --web-config-file <file> protects them with HTTPS and passwords, in
           the format of the --web.config.file of Prometheus.
           --external-url <address> is the address of bealerted in the
           notifications, if the configuration has no external_url.
           --log-notifications logs the notifications instead of sending them.
           --storage-path <directory> keeps the silences, the alerts, what was
           notified and the history of the alerts after a restart. It is "data"
           by default. If it is empty, a restart loses them. Without a route, it
           only has the history, and is empty by default.
           --history-retention <duration> is how long the history keeps an alert
           that is over, 90d by default. 0 disables the history.
           --notifier-retention <duration> is how long the successes and the
           failures of the notifications are kept, 30d by default. 0 does not
           keep them.
           --cluster-peer <address>, repeated for each other instance, shares the
           silences and the notifications with bealerted that receive the same
           alerts. The address is the one of their API.
           --cluster-token-file <file> has a secret that all the instances share.
           --cluster-peer-timeout <duration> is how long each instance leaves to
           those before it to notify, 15s by default.
           --cluster-ca-file <file> has the authority of the certificates of the
           other instances, if it is private. --cluster-cert-file <file> and
           --cluster-key-file <file> are the certificate to show them.
  version, --version
           Show the version

ba-tool checks the files, tests them and replays the rules.`

// Run is a command.Runner.
func Run(ctx context.Context, args []string, version string, stdout, stderr io.Writer) int {
	switch {
	case command.IsVersion(args):
		return command.PrintVersion(stdout, "bealerted", version)
	case len(args) > 0 && args[0] == "run":
		if code, ok := runCommand(ctx, args[1:], version, stderr); ok {
			return code
		}
	}
	_, _ = fmt.Fprintln(stderr, usage)
	return 2
}
