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
	"time"

	"github.com/prometheus/common/model"

	"github.com/bealerted/bealerted/internal/alertmanager"
	"github.com/bealerted/bealerted/internal/cluster"
	"github.com/bealerted/bealerted/internal/config"
	"github.com/bealerted/bealerted/internal/evaluation"
	"github.com/bealerted/bealerted/internal/httpclient"
	"github.com/bealerted/bealerted/internal/rules"
	"github.com/bealerted/bealerted/internal/service"
	"github.com/bealerted/bealerted/internal/template"
	"github.com/bealerted/bealerted/internal/webconfig"
)

const usage = `Usage: bealerted <command>

Commands:
  check [--config <file>] [--alertmanager-config <file>]
        [--web-config-file <file>] [--templates <file>] [<rule file>...]
           Check the configuration and rule files. Patterns such as
           'rules/*.yml' and 'rules/**/*.yml' are accepted. With a configuration, expressions are
           checked in the language of their data source. The file of an
           Alertmanager can be checked too.
  run --config <file> [--listen <address>] [--templates <file>] <rule file>...
           Evaluate the rules, log the changes of the alerts and send
           them to the Alertmanagers of the configuration. The API and the
           metrics are on localhost:8880 by default, or disabled if the address
           is empty. SIGHUP reloads the configuration and the rules.
           --web-config-file <file> protects them with HTTPS and passwords, in
           the format of the --web.config.file of Prometheus.
           --templates <file>, repeated for each file or pattern, has templates
           that the labels and annotations of the rules can call.
           With --alertmanager-config <file>, bealerted replaces an
           Alertmanager: it receives alerts, groups them and notifies the
           receivers. Then --config and the rules are optional. Without
           rules, the configuration can only have "features".
           --external-url <address> is the address of bealerted in the
           notifications, if the configuration has no external_url.
           --log-notifications logs the notifications instead of sending them.
           --storage-path <directory> keeps the silences, the alerts, what was
           notified and the history of the alerts after a restart. It is "data"
           by default. If it is empty, a restart loses them. Without
           --alertmanager-config, it only has the history, and is empty by
           default.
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
  replay --config <file> --from <time> [--to <time>] [--templates <file>]
         <rule file>...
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
  test-receiver --alertmanager-config <file> [--channel <name>]
                [--label <name>=<value>] [--annotation <name>=<value>]
                [--external-url <address>] <receiver>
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
	case len(args) > 0 && (args[0] == "check" || args[0] == "run"):
		flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		configFile := flags.String("config", "", "")
		alertmanagerFile := flags.String("alertmanager-config", "", "")
		webFile := flags.String("web-config-file", "", "")
		templates := repeated(flags, "templates")
		address, external, logNotifications, storage := new(string), new(string), new(bool), new(string)
		var retention, notifierRetention model.Duration
		var instances clusterOptions
		if args[0] == "run" {
			address = flags.String("listen", "localhost:8880", "")
			external = flags.String("external-url", "", "")
			logNotifications = flags.Bool("log-notifications", false, "")
			storage = flags.String("storage-path", "data", "")
			_ = retention.Set("90d")
			flags.Var(&retention, "history-retention", "")
			_ = notifierRetention.Set("30d")
			flags.Var(&notifierRetention, "notifier-retention", "")
			instances.define(flags)
		}
		if err := flags.Parse(args[1:]); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			break
		}
		patterns := flags.Args()
		if args[0] == "run" && (*alertmanagerFile != "" || *configFile != "" && len(patterns) > 0) && (*configFile != "" || len(patterns) == 0) {
			storageSet := false
			flags.Visit(func(f *flag.Flag) { storageSet = storageSet || f.Name == "storage-path" })
			if *alertmanagerFile == "" && (*external != "" || *logNotifications) {
				_, _ = fmt.Fprintln(stderr, "--external-url and --log-notifications need --alertmanager-config")
				return 2
			}
			if *alertmanagerFile == "" && !storageSet {
				*storage = "" // Only the history would use it.
			}
			externalURL, err := externalAddress(*external, *address)
			if err == nil && len(*templates) > 0 && *configFile == "" {
				err = errors.New("--templates needs --config: they are the templates of the rules")
			}
			if err == nil && *webFile != "" && *address == "" {
				err = errors.New("--web-config-file needs --listen")
			}
			if err == nil {
				err = instances.check(*alertmanagerFile, *address, *logNotifications)
			}
			if err != nil {
				_, _ = fmt.Fprintln(stderr, err)
				return 2
			}
			options := service.Options{
				Config: *configFile, Rules: patterns, Templates: *templates, Alertmanager: *alertmanagerFile,
				ExternalURL: externalURL, LogNotifications: *logNotifications, Storage: *storage, HistoryRetention: time.Duration(retention), NotifierRetention: time.Duration(notifierRetention), Version: version,
			}
			options.Peers, options.PeerTimeout = instances.peers, instances.timeout
			return run(ctx, options, *address, instances, webOptions{*webFile, *external == ""}, stderr)
		}
		if args[0] == "check" && (*configFile != "" || *alertmanagerFile != "" || *webFile != "" || len(*templates)+len(patterns) > 0) {
			return max(checkWeb(*webFile, stdout, stderr), checkAlertmanager(*alertmanagerFile, stdout, stderr), check(*configFile, *templates, patterns, stdout, stderr))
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

// clusterOptions are the options about the other instances.
type clusterOptions struct {
	addresses []string
	peers     []*url.URL
	tokenFile string
	timeout   time.Duration
	tls       httpclient.TLS
}

func (o *clusterOptions) define(flags *flag.FlagSet) {
	flags.Func("cluster-peer", "", func(text string) error {
		o.addresses = append(o.addresses, text) // Read later: an error here would show a password.
		return nil
	})
	flags.StringVar(&o.tokenFile, "cluster-token-file", "", "")
	flags.StringVar(&o.tls.CAFile, "cluster-ca-file", "", "")
	flags.StringVar(&o.tls.CertFile, "cluster-cert-file", "", "")
	flags.StringVar(&o.tls.KeyFile, "cluster-key-file", "", "")
	flags.DurationVar(&o.timeout, "cluster-peer-timeout", cluster.DefaultPeerTimeout, "")
}

func (o *clusterOptions) check(alertmanagerFile, listen string, logNotifications bool) error {
	for _, text := range o.addresses {
		u, err := baseAddress(text)
		if err != nil {
			return errors.New("invalid --cluster-peer, want an address such as http://bealerted-2:8880")
		}
		o.peers = append(o.peers, u)
	}
	switch {
	case len(o.peers) == 0 && (o.tokenFile != "" || o.timeout != cluster.DefaultPeerTimeout || o.tls != httpclient.TLS{}):
		return errors.New("the other --cluster options need --cluster-peer")
	case (o.tls.CertFile == "") != (o.tls.KeyFile == ""):
		return errors.New("--cluster-cert-file and --cluster-key-file need each other")
	case len(o.peers) == 0:
		return nil
	case alertmanagerFile == "":
		return errors.New("--cluster-peer needs --alertmanager-config: instances that only evaluate rules have nothing to share")
	case logNotifications:
		return errors.New("--cluster-peer cannot be used with --log-notifications: the other instances would believe that the notifications are sent")
	case listen == "":
		return errors.New("--cluster-peer needs --listen, for the other instances")
	case o.timeout < time.Second:
		return errors.New("--cluster-peer-timeout must be at least 1s")
	}
	return nil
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
	case *configFile == "" || options.From.IsZero() || flags.NArg() == 0:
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
	templates, err := template.Load(*templatePatterns...)
	var files []rules.File
	if err == nil {
		files, err = rules.Load(c.Resolve, templates, flags.Args()...)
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

func baseAddress(text string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(text, "/"))
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("invalid address")
	}
	return u, nil
}

// externalAddress returns the address of bealerted for the people. By default, it is the
// name of the machine with the port of the API, like in Alertmanager.
func externalAddress(text, listen string) (*url.URL, error) {
	if text != "" {
		u, err := baseAddress(text)
		if err != nil {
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

func checkWeb(file string, stdout, stderr io.Writer) int {
	if file == "" {
		return 0
	}
	web, err := webconfig.Load(file, slog.New(slog.DiscardHandler))
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	if _, err := fmt.Fprintf(stdout, "%s: valid, HTTPS: %t, users: %d\n", file, web.TLS(), web.Users()); err != nil {
		return 1
	}
	return 0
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

func check(configFile string, templatePatterns, patterns []string, stdout, stderr io.Writer) int {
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
	templates, err := template.Load(templatePatterns...)
	if err != nil {
		// Without them, valid rules would have errors.
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	if templates != nil {
		for _, file := range templates.Files {
			if _, err := fmt.Fprintf(stdout, "%s: valid\n", file); err != nil {
				return 1
			}
		}
	}
	files, err := rules.Load(resolve, templates, patterns...)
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

// webOptions are the options about the protection of the API.
type webOptions struct {
	file string
	// guessed tells that the external address is not an option of the user.
	guessed bool
}

func run(ctx context.Context, options service.Options, address string, instances clusterOptions, web webOptions, stderr io.Writer) int {
	fail := func(err error) int {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	// First: until then, a signal to reload stops the program.
	reload := make(chan os.Signal, 1)
	signal.Notify(reload, syscall.SIGHUP)
	defer signal.Stop(reload)
	log := slog.New(slog.NewTextHandler(stderr, nil))
	if len(options.Rules) == 0 && address == "" {
		return fail(errors.New("without rules, --listen must have an address to receive alerts"))
	}
	if web.file != "" {
		var err error
		if options.Web, err = webconfig.Load(web.file, log); err != nil {
			return fail(err)
		}
		if web.guessed && options.Web.TLS() {
			options.ExternalURL.Scheme = "https"
		}
	}
	if len(options.Peers) > 0 {
		var err error
		if options.PeerTLS, err = instances.tls.Load(); err != nil {
			return fail(err)
		}
	}
	if tokenFile := instances.tokenFile; tokenFile != "" {
		token, err := os.ReadFile(tokenFile)
		if err != nil {
			return fail(err)
		}
		if options.PeerToken = strings.TrimSpace(string(token)); options.PeerToken == "" {
			return fail(fmt.Errorf("%s is empty, it must have the token of the cluster", tokenFile))
		}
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
