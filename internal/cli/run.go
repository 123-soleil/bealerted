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
	"syscall"
	"time"

	"github.com/prometheus/common/model"

	"github.com/bealerted/bealerted/internal/alertmanager"
	"github.com/bealerted/bealerted/internal/cluster"
	"github.com/bealerted/bealerted/internal/config"
	"github.com/bealerted/bealerted/internal/httpclient"
	"github.com/bealerted/bealerted/internal/service"
	"github.com/bealerted/bealerted/internal/webconfig"
)

const (
	defaultListen            = "localhost:8880"
	defaultSocketMode        = 0o660
	defaultStorage           = "data"
	defaultHistoryRetention  = 90 * 24 * time.Hour
	defaultNotifierRetention = 30 * 24 * time.Hour
)

// runOptions are the options of the command run. Each one wins over the same setting of the
// configuration.
type runOptions struct {
	configFile, alertmanagerFile, webFile string
	external, listen, socket, storage     string
	templates                             *[]string
	logNotifications                      bool
	retention, notifierRetention          model.Duration
	peers                                 []string
	cluster                               config.Cluster
	// set has the names of the options that are given.
	set map[string]bool
}

// settingNames has the setting of the configuration that each option replaces.
var settingNames = map[string][]string{
	"listen": {"web.listen"}, "socket": {"web.socket"}, "web-config-file": {"web", "web.config_file"}, "storage-path": {"storage.path"},
	"history-retention": {"storage.history_retention"}, "notifier-retention": {"storage.notifier_retention"},
	"log-notifications": {"log_notifications"},
}

// runCommand returns false if the command line is wrong.
func runCommand(ctx context.Context, args []string, version string, stderr io.Writer) (int, bool) {
	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	o := runOptions{set: map[string]bool{}}
	flags.StringVar(&o.configFile, "config", "", "")
	flags.StringVar(&o.alertmanagerFile, "alertmanager-config", "", "")
	flags.StringVar(&o.webFile, "web-config-file", "", "")
	flags.StringVar(&o.external, "external-url", "", "")
	flags.StringVar(&o.listen, "listen", "", "")
	flags.StringVar(&o.socket, "socket", "", "")
	flags.StringVar(&o.storage, "storage-path", "", "")
	o.templates = repeated(flags, "templates")
	flags.BoolVar(&o.logNotifications, "log-notifications", false, "")
	flags.Var(&o.retention, "history-retention", "")
	flags.Var(&o.notifierRetention, "notifier-retention", "")
	flags.Func("cluster-peer", "", func(text string) error {
		o.peers = append(o.peers, text) // Read later: an error here would show a password.
		return nil
	})
	flags.StringVar(&o.cluster.TokenFile, "cluster-token-file", "", "")
	flags.StringVar(&o.cluster.TLS.CAFile, "cluster-ca-file", "", "")
	flags.StringVar(&o.cluster.TLS.CertFile, "cluster-cert-file", "", "")
	flags.StringVar(&o.cluster.TLS.KeyFile, "cluster-key-file", "", "")
	flags.DurationVar(&o.cluster.PeerTimeout, "cluster-peer-timeout", 0, "")
	if err := flags.Parse(args); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 0, false
	}
	flags.Visit(func(f *flag.Flag) { o.set[f.Name] = true })
	if o.configFile == "" && (o.alertmanagerFile == "" || flags.NArg() > 0) {
		return 0, false
	}
	wrong := func(err error) (int, bool) {
		_, _ = fmt.Fprintln(stderr, err)
		return 2, true
	}
	if len(*o.templates) > 0 && o.configFile == "" {
		return wrong(errors.New("--templates needs --config: they are the templates of the rules"))
	}
	for _, text := range o.peers {
		u, err := config.BaseAddress(text)
		if err != nil {
			return wrong(errors.New("invalid --cluster-peer, want an address such as http://bealerted-2:8880"))
		}
		o.cluster.Peers = append(o.cluster.Peers, u)
	}

	c := &config.Config{}
	if o.configFile != "" {
		var err error
		if c, err = config.Load(o.configFile); err != nil {
			if c != nil && (c.Sections != nil || o.alertmanagerFile != "") {
				// All the problems are shown at once.
				_, routingErr := alertmanager.Merge(c.Sections, o.alertmanagerFile)
				err = errors.Join(err, routingErr)
			}
			_, _ = fmt.Fprintln(stderr, err)
			return 1, true
		}
	}
	notifies := c.Sections != nil || o.alertmanagerFile != ""
	settings := o.settings(c.Settings, notifies)
	externalURL, err := externalAddress(o.external, *settings.Listen)
	if err == nil {
		err = o.check(settings, notifies)
	}
	if err != nil {
		return wrong(err)
	}
	options := service.Options{
		Config: o.configFile, Rules: flags.Args(), Templates: *o.templates, Alertmanager: o.alertmanagerFile,
		ExternalURL: externalURL, LogNotifications: settings.LogNotifications, Storage: *settings.StoragePath,
		HistoryRetention: *settings.HistoryRetention, NotifierRetention: *settings.NotifierRetention, Version: version,
		Peers: settings.Cluster.Peers, PeerTimeout: settings.Cluster.PeerTimeout,
	}
	for name := range o.set {
		options.CommandLine = append(options.CommandLine, settingNames[name]...)
	}
	return run(ctx, options, settings, o.external == "", len(c.RulePatterns(flags.Args())) > 0, stderr), true
}

// settings returns the settings of the configuration, with the options and the default values.
func (o *runOptions) settings(s config.Settings, notifies bool) config.Settings {
	replace := func(name string, target **string, value, byDefault string) {
		if o.set[name] {
			*target = &value
		} else if *target == nil {
			*target = &byDefault
		}
	}
	storage := defaultStorage
	if !notifies {
		storage = "" // Only the history would use it.
	}
	replace("listen", &s.Listen, o.listen, defaultListen)
	if o.set["socket"] {
		s.Socket = o.socket
	}
	if s.SocketMode == 0 {
		s.SocketMode = defaultSocketMode
	}
	replace("storage-path", &s.StoragePath, o.storage, storage)
	keep := func(name string, target **time.Duration, value model.Duration, byDefault time.Duration) {
		if o.set[name] {
			byDefault = time.Duration(value)
		} else if *target != nil {
			return
		}
		*target = &byDefault
	}
	keep("history-retention", &s.HistoryRetention, o.retention, defaultHistoryRetention)
	keep("notifier-retention", &s.NotifierRetention, o.notifierRetention, defaultNotifierRetention)
	if o.set["web-config-file"] {
		s.WebFile, s.WebInline = o.webFile, false
	}
	if o.set["log-notifications"] {
		s.LogNotifications = o.logNotifications
	}
	c := &s.Cluster
	if o.set["cluster-peer"] {
		c.Peers = o.cluster.Peers
	}
	if o.set["cluster-peer-timeout"] {
		c.PeerTimeout = o.cluster.PeerTimeout
	} else if c.PeerTimeout == 0 {
		c.PeerTimeout = cluster.DefaultPeerTimeout
	}
	for name, field := range map[string]struct {
		target *string
		value  string
	}{
		"cluster-token-file": {&c.TokenFile, o.cluster.TokenFile}, "cluster-ca-file": {&c.TLS.CAFile, o.cluster.TLS.CAFile},
		"cluster-cert-file": {&c.TLS.CertFile, o.cluster.TLS.CertFile}, "cluster-key-file": {&c.TLS.KeyFile, o.cluster.TLS.KeyFile},
	} {
		if o.set[name] {
			*field.target = field.value
		}
	}
	return s
}

var errLoggingCluster = errors.New("a cluster cannot be used with --log-notifications: the other instances would believe that the notifications are sent")

// check reports the settings that cannot be used together, wherever they come from.
func (o *runOptions) check(s config.Settings, notifies bool) error {
	const routes = "route and receivers in the configuration, or --alertmanager-config"
	c := s.Cluster
	switch {
	case !notifies && o.external != "":
		return errors.New("--external-url needs " + routes)
	case !notifies && s.LogNotifications:
		return errors.New("log_notifications, or --log-notifications, needs " + routes)
	case *s.Listen == "" && s.Socket == "" && (s.WebFile != "" || s.WebInline):
		return errors.New("the web configuration needs --listen or --socket, or listen or socket in the section web: there is nothing to protect")
	case len(c.Peers) == 0 && (c.TokenFile != "" || c.PeerTimeout != cluster.DefaultPeerTimeout || c.TLS != httpclient.TLS{}):
		return errors.New("the other --cluster options need --cluster-peer, or peers in the section cluster")
	case (c.TLS.CertFile == "") != (c.TLS.KeyFile == ""):
		return errors.New("--cluster-cert-file and --cluster-key-file need each other")
	case len(c.Peers) == 0:
		return nil
	case !notifies:
		return errors.New("a cluster needs " + routes + ": instances that only evaluate rules have nothing to share")
	case s.LogNotifications:
		return errLoggingCluster
	case *s.Listen == "" && s.Socket == "":
		return errors.New("a cluster needs --listen, or listen in the section web, for the other instances")
	case c.PeerTimeout < time.Second:
		return errors.New("--cluster-peer-timeout must be at least 1s")
	}
	return nil
}

// externalAddress returns the address of bealerted for the people. By default, it is the
// name of the machine with the port of the API, like in Alertmanager.
func externalAddress(text, listen string) (*url.URL, error) {
	if text != "" {
		u, err := config.BaseAddress(text)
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

// run starts the service. Guessed tells that the external address is not an option of the user.
func run(ctx context.Context, options service.Options, settings config.Settings, guessed, evaluates bool, stderr io.Writer) int {
	fail := func(err error) int {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	// First: until then, a signal to reload stops the program.
	reload := make(chan os.Signal, 1)
	signal.Notify(reload, syscall.SIGHUP)
	defer signal.Stop(reload)
	log := slog.New(slog.NewTextHandler(stderr, nil))
	if !evaluates && *settings.Listen == "" && settings.Socket == "" {
		return fail(errors.New("without rules, --listen must have an address to receive alerts, or --socket a path"))
	}
	var err error
	if options.Web, err = loadWeb(options.Config, settings, log); err != nil {
		return fail(err)
	}
	if guessed && options.Web.TLS() {
		options.ExternalURL.Scheme = "https"
	}
	if len(options.Peers) > 0 {
		if options.PeerTLS, err = settings.Cluster.TLS.Load(); err != nil {
			return fail(err)
		}
	}
	if options.PeerToken, err = settings.Cluster.PeerToken(); err != nil {
		return fail(err)
	}
	listeners, err := listen(ctx, settings)
	if err != nil {
		return fail(err)
	}
	// Last, as it takes the storage.
	s, err := service.New(options, log)
	if err != nil {
		closeAll(listeners)
		return fail(err)
	}
	s.Run(ctx, reload, listeners...)
	return 0
}

// loadWeb returns nil if nothing protects the API.
func loadWeb(configFile string, settings config.Settings, log *slog.Logger) (*webconfig.Web, error) {
	switch {
	case settings.WebFile != "":
		return webconfig.Load(settings.WebFile, log)
	case settings.WebInline:
		return webconfig.LoadSection(configFile, "web", log)
	}
	return nil, nil //nolint:nilnil // A nil Web protects nothing.
}
