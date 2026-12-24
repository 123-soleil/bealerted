// Package cli handles the bealerted command line.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/bealerted/bealerted/internal/alertmanager"
	"github.com/bealerted/bealerted/internal/config"
	"github.com/bealerted/bealerted/internal/evaluation"
	"github.com/bealerted/bealerted/internal/rules"
	"github.com/bealerted/bealerted/internal/service"
)

const usage = `Usage: bealerted <command>

Commands:
  check [--config <file>] [--alertmanager-config <file>] [<rule file>...]
           Check the configuration and rule files. Patterns such as
           'rules/*.yml' are accepted. With a configuration, expressions are
           checked in the language of their data source. The file of an
           Alertmanager can be checked too.
  run --config <file> [--listen <address>] <rule file>...
           Evaluate the rules, log the changes of the alerts and send
           them to the Alertmanagers of the configuration. The API and the
           metrics are on localhost:8880 by default, or disabled if the address
           is empty. SIGHUP reloads the configuration and the rules.
           With --alertmanager-config <file>, bealerted replaces an
           Alertmanager: it receives alerts, groups them and notifies the
           receivers. Then --config and the rules are optional.
           --external-url <address> is the address of bealerted in the
           notifications, if the configuration has no external_url.
           --log-notifications logs the notifications instead of sending them.
           --storage-path <directory> keeps the silences, the alerts and what was
           notified after a restart. It is "data" by default. If it is empty,
           a restart loses them.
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
		alertmanagerFile := flags.String("alertmanager-config", "", "")
		address, external, logNotifications, storage := new(string), new(string), new(bool), new(string)
		if args[0] == "run" {
			address = flags.String("listen", "localhost:8880", "")
			external = flags.String("external-url", "", "")
			logNotifications = flags.Bool("log-notifications", false, "")
			storage = flags.String("storage-path", "data", "")
		}
		if err := flags.Parse(args[1:]); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			break
		}
		patterns := flags.Args()
		if args[0] == "run" && (*configFile != "") == (len(patterns) > 0) && (*configFile != "" || *alertmanagerFile != "") {
			storageSet := false
			flags.Visit(func(f *flag.Flag) { storageSet = storageSet || f.Name == "storage-path" })
			if *alertmanagerFile == "" && (*external != "" || *logNotifications || storageSet) {
				_, _ = fmt.Fprintln(stderr, "--external-url, --log-notifications and --storage-path need --alertmanager-config")
				return 2
			}
			externalURL, err := externalAddress(*external, *address)
			if err != nil {
				_, _ = fmt.Fprintln(stderr, err)
				return 2
			}
			options := service.Options{
				Config: *configFile, Rules: patterns, Alertmanager: *alertmanagerFile,
				ExternalURL: externalURL, LogNotifications: *logNotifications, Storage: *storage, Version: version,
			}
			return run(ctx, options, *address, stderr)
		}
		if args[0] == "check" && (*configFile != "" || *alertmanagerFile != "" || len(patterns) > 0) {
			return max(checkAlertmanager(*alertmanagerFile, stdout, stderr), check(*configFile, patterns, stdout, stderr))
		}
	}
	_, _ = fmt.Fprintln(stderr, usage)
	return 2
}

// externalAddress returns the address of bealerted for the people. By default, it is the
// name of the machine with the port of the API, like in Alertmanager.
func externalAddress(text, listen string) (*url.URL, error) {
	if text != "" {
		u, err := url.Parse(strings.TrimRight(text, "/"))
		if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, errors.New("invalid --external-url, want an address such as https://alerts.example.com/path")
		}
		return u, nil
	}
	host, err := os.Hostname()
	if err != nil {
		host = "localhost"
	}
	if _, port, err := net.SplitHostPort(listen); err == nil && port != "" {
		host = net.JoinHostPort(host, port)
	}
	return &url.URL{Scheme: "http", Host: host}, nil
}

func checkAlertmanager(file string, stdout, stderr io.Writer) int {
	if file == "" {
		return 0
	}
	c, err := alertmanager.Load(file)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	if _, err := fmt.Fprintf(stdout, "%s: valid, routes: %d, receivers: %d, inhibition rules: %d\n", file, c.Route.Count(), len(c.Receivers), len(c.InhibitRules)); err != nil {
		return 1
	}
	return 0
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

func run(ctx context.Context, options service.Options, address string, stderr io.Writer) int {
	fail := func(err error) int {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	// First: until then, a signal to reload stops the program.
	reload := make(chan os.Signal, 1)
	signal.Notify(reload, syscall.SIGHUP)
	defer signal.Stop(reload)
	log := slog.New(slog.NewTextHandler(stderr, nil))
	if options.Config == "" && address == "" {
		return fail(errors.New("without rules, --listen must have an address to receive alerts"))
	}
	var listener net.Listener
	if address != "" {
		var err error
		if listener, err = (&net.ListenConfig{}).Listen(ctx, "tcp", address); err != nil {
			return fail(err)
		}
	}
	// Last, as it takes the storage.
	s, err := service.New(options, log)
	if err != nil {
		if listener != nil {
			_ = listener.Close()
		}
		return fail(err)
	}
	s.Run(ctx, listener, reload)
	return 0
}
