// Package dashboard is ba-dashboard: a web page with the alerts that fire on one or several
// bealerted. It only uses their API, and only changes their silences.
package dashboard

import (
	"context"
	"embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/bealerted/bealerted/internal/command"
	"github.com/bealerted/bealerted/internal/web"
	"github.com/bealerted/bealerted/internal/webconfig"
)

const usage = `Usage: ba-dashboard <command>

Commands:
  run --config <file>
           Show the alerts of the servers of the configuration on a web page,
           http://localhost:8881 by default. SIGHUP reloads the file.
  check --config <file>
           Check the configuration, without connecting to the servers
  version, --version
           Show the version`

// Path is the address of the page.
const Path = "/ba-dashboard/"

//go:embed static
var embedded embed.FS

// Run is a command.Runner.
func Run(ctx context.Context, args []string, version string, stdout, stderr io.Writer) int {
	if command.IsVersion(args) {
		return command.PrintVersion(stdout, "ba-dashboard", version)
	}
	wrong := func(err error) int {
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
		}
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	if len(args) == 0 || args[0] != "run" && args[0] != "check" {
		return wrong(nil)
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("config", "", "")
	if err := flags.Parse(args[1:]); err != nil {
		return wrong(err)
	}
	if *path == "" || flags.NArg() > 0 {
		return wrong(nil)
	}
	var err error
	if args[0] == "check" {
		err = check(*path, stdout)
	} else {
		err = run(ctx, *path, version, slog.New(slog.NewTextHandler(stderr, nil)))
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

// prepare reads everything that can be wrong in a configuration.
func prepare(path string, log *slog.Logger) (*Config, *webconfig.Web, error) {
	c, err := Load(path)
	if err != nil {
		return nil, nil, err
	}
	protection, err := webconfig.LoadFor(path, c.Web.WebFile, c.Web.WebInline, log)
	for _, server := range c.Servers {
		_, serverErr := newSource(server)
		err = errors.Join(err, serverErr)
	}
	return c, protection, err
}

func check(path string, stdout io.Writer) error {
	c, protection, err := prepare(path, slog.New(slog.DiscardHandler))
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "%s: valid, servers: %d, HTTPS: %t, users: %d\n", path, len(c.Servers), protection.TLS(), protection.Users())
	return err
}

func run(ctx context.Context, path, version string, log *slog.Logger) error {
	// First: until then, a signal to reload stops the program.
	reload := make(chan os.Signal, 1)
	signal.Notify(reload, syscall.SIGHUP)
	defer signal.Stop(reload)
	c, protection, err := prepare(path, log)
	if err != nil {
		return err
	}
	listeners, err := web.Listen(ctx, c.Web)
	if err != nil {
		return err
	}
	d := &dashboard{path: path, web: protection, log: log, watcher: watcher{version: version, log: log}}
	if err := d.watcher.update(ctx, c); err != nil {
		web.CloseAll(listeners)
		return err
	}
	var wg sync.WaitGroup
	web.Serve(ctx, &wg, d.handler(), protection, log, listeners...)
	log.Info("started", "servers", len(c.Servers))
	for {
		select {
		case <-reload:
			if err := d.reload(ctx); err != nil {
				log.Error("reload failed, the previous configuration remains", "error", err)
			} else {
				log.Info("configuration reloaded")
			}
		case <-ctx.Done():
			wg.Wait()
			d.watcher.loops.Wait()
			log.Info("stopped")
			return nil
		}
	}
}

type dashboard struct {
	path    string
	web     *webconfig.Web
	log     *slog.Logger
	watcher watcher
	// reloadFailed tells whether the last reload failed.
	reloadFailed atomic.Bool
}

// reload reads the configuration again. If it is invalid, the previous one remains.
func (d *dashboard) reload(ctx context.Context) (err error) {
	defer func() { d.reloadFailed.Store(err != nil) }()
	c, _, err := prepare(d.path, d.log)
	if err != nil {
		return err
	}
	before, after := d.config().Web.Values(), c.Web.Values()
	var changed []string
	for name := range before {
		if !reflect.DeepEqual(before[name], after[name]) {
			changed = append(changed, name)
		}
	}
	if len(changed) > 0 {
		slices.Sort(changed)
		return fmt.Errorf("%s: a restart is needed to change %s", d.path, strings.Join(changed, ", "))
	}
	if err := d.web.Reload(); err != nil {
		return err
	}
	return d.watcher.update(ctx, c)
}

func (d *dashboard) config() *Config {
	d.watcher.mu.Lock()
	defer d.watcher.mu.Unlock()
	return d.watcher.config
}

var healthPaths = []string{"/-/healthy", "/-/ready"}

func (d *dashboard) handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /{$}", web.Redirect(Path))
	mux.Handle("GET "+strings.TrimSuffix(Path, "/"), web.Redirect(Path))
	mux.Handle("GET "+Path, web.Interface(Path, embedded))
	mux.HandleFunc("GET /api/ba-dashboard/v1/alerts", d.alerts)
	mux.HandleFunc("GET /api/ba-dashboard/v1/session", d.session)
	mux.HandleFunc("POST /api/ba-dashboard/v1/silences", d.change(d.setSilence))
	mux.HandleFunc("POST /api/ba-dashboard/v1/silences/end", d.change(d.endSilence))
	mux.Handle("GET /metrics", d.metrics())
	for _, path := range healthPaths {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "OK\n") })
	}
	open := func(r *http.Request) bool { return slices.Contains(healthPaths, r.URL.Path) }
	// Web pages of other sites must not change the silences.
	protected := http.NewCrossOriginProtection().Handler(mux)
	return d.web.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !open(r) && !web.KnownHost(r.Host, d.config().Web.AllowedHosts) {
			web.RefuseHost(w)
			return
		}
		protected.ServeHTTP(w, r)
	}), open)
}

func (d *dashboard) alerts(w http.ResponseWriter, r *http.Request) {
	content, etag := d.watcher.page()
	for name, value := range map[string]string{"Content-Type": "application/json", "ETag": etag, "Cache-Control": "no-cache", "X-Content-Type-Options": "nosniff"} {
		w.Header().Set(name, value)
	}
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(content)
}

func desc(name, help string, labels ...string) *prometheus.Desc {
	return prometheus.NewDesc("ba_dashboard_"+name, help, labels, nil)
}

var (
	buildInfo     = desc("build_info", "Version of ba-dashboard.", "version", "goversion")
	reloadSuccess = desc("config_last_reload_successful", "Whether the last load of the configuration succeeded.")
	serverUp      = desc("server_up", "Whether the server answered to the last request.", "server")
	serverRead    = desc("server_last_success_timestamp_seconds", "When the alerts of the server were read. Zero if they never were.", "server")
	serverFailed  = desc("server_failures_total", "Reads of the alerts of the server that failed.", "server")
	serverAlerts  = desc("server_alerts", "Alerts of the server, muted ones included.", "server")
)

func (d *dashboard) metrics() http.Handler {
	registry := prometheus.NewRegistry()
	registry.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}), collector{d})
	return promhttp.HandlerFor(registry, promhttp.HandlerOpts{})
}

type collector struct{ *dashboard }

// Describe implements prometheus.Collector.
func (c collector) Describe(descs chan<- *prometheus.Desc) { prometheus.DescribeByCollect(c, descs) }

// Collect implements prometheus.Collector.
func (c collector) Collect(metrics chan<- prometheus.Metric) {
	gauge := func(desc *prometheus.Desc, value float64, labels ...string) {
		metrics <- prometheus.MustNewConstMetric(desc, prometheus.GaugeValue, value, labels...)
	}
	yes := map[bool]float64{true: 1}
	gauge(buildInfo, 1, c.watcher.version, runtime.Version())
	gauge(reloadSuccess, yes[!c.reloadFailed.Load()])
	c.watcher.mu.Lock()
	defer c.watcher.mu.Unlock()
	for _, s := range c.watcher.sources {
		name, r := s.server.Name, &s.result
		gauge(serverUp, yes[r.state() == "up"], name)
		read := 0.0
		if !r.readAt.IsZero() {
			read = float64(r.readAt.UnixMilli()) / 1000
		}
		gauge(serverRead, read, name)
		gauge(serverAlerts, float64(len(r.alerts)), name)
		metrics <- prometheus.MustNewConstMetric(serverFailed, prometheus.CounterValue, float64(r.failures), name)
	}
}
