// Package cli handles the bealerted command line.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/bealerted/bealerted/internal/config"
	"github.com/bealerted/bealerted/internal/evaluation"
	"github.com/bealerted/bealerted/internal/rules"
	"github.com/bealerted/bealerted/internal/template"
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

// Run executes the requested command and returns the exit code of the program:
// 0 on success, 1 on failure, 2 if the command line is wrong. Canceling the
// context stops the program properly.
func Run(ctx context.Context, args []string, version string, stdout, stderr io.Writer) int {
	switch {
	case len(args) == 1 && (args[0] == "version" || args[0] == "--version"):
		if _, err := fmt.Fprintln(stdout, "bealerted", version); err != nil {
			return 1
		}
		return 0
	case len(args) > 0 && args[0] == "replay":
		if code, ok := replay(ctx, args[1:], stderr); ok {
			return code
		}
	case len(args) > 0 && args[0] == "test-rules":
		if code, ok := testRules(ctx, args[1:], stdout, stderr); ok {
			return code
		}
	case len(args) > 0 && args[0] == "test-receiver":
		if code, ok := testReceiver(ctx, args[1:], version, stdout, stderr); ok {
			return code
		}
	case len(args) > 0 && args[0] == "run":
		if code, ok := runCommand(ctx, args[1:], version, stderr); ok {
			return code
		}
	case len(args) > 0 && args[0] == "check":
		if code, ok := checkCommand(args[1:], stdout, stderr); ok {
			return code
		}
	}
	_, _ = fmt.Fprintln(stderr, usage)
	return 2
}

// repeated defines an option that can be given several times.
func repeated(flags *flag.FlagSet, name string) *[]string {
	var values []string
	flags.Func(name, "", func(text string) error {
		values = append(values, text)
		return nil
	})
	return &values
}

// replay returns false if the command line is wrong.
func replay(ctx context.Context, args []string, stderr io.Writer) (int, bool) {
	flags := flag.NewFlagSet("replay", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	configFile := flags.String("config", "", "")
	templatePatterns := repeated(flags, "templates")
	options := evaluation.ReplayOptions{To: time.Now(), RetryWait: time.Second}
	for name, value := range map[string]*time.Time{"from": &options.From, "to": &options.To} {
		flags.Func(name, "", func(text string) error {
			at, err := time.Parse(time.RFC3339, text)
			if err != nil {
				return errors.New("want a time such as 2026-01-31T08:00:00Z")
			}
			*value = at
			return nil
		})
	}
	flags.IntVar(&options.MaxPoints, "max-points", 1000, "")
	flags.DurationVar(&options.RulesDelay, "rules-delay", 5*time.Second, "")
	err := flags.Parse(args)
	switch {
	case err != nil:
	case *configFile == "" || options.From.IsZero():
		return 0, false
	case !options.From.Before(options.To):
		err = errors.New("--from must be before --to")
	case options.MaxPoints < 1:
		err = errors.New("--max-points must be at least 1")
	case options.RulesDelay < 0:
		err = errors.New("--rules-delay must not be negative")
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2, true
	}
	c, err := config.Load(*configFile)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1, true
	}
	patterns := c.RulePatterns(flags.Args())
	if len(patterns) == 0 {
		_, _ = fmt.Fprintln(stderr, "no rule file is given: set rule_files in the configuration, or name them")
		return 2, true
	}
	templates, err := template.Load(c.TemplatePatterns(*templatePatterns)...)
	var files []rules.File
	if err == nil {
		files, err = rules.Load(c.Resolve, templates, patterns...)
	}
	if err == nil {
		err = evaluation.Replay(ctx, c, files, options, slog.New(slog.NewTextHandler(stderr, nil)))
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1, true
	}
	return 0, true
}
