// Package dashboard is ba-dashboard: a web page with the alerts that fire on one or several
// bealerted. It only uses their API, and only changes their silences.
package dashboard

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"sync"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/bealerted/bealerted/internal/program"
	"github.com/bealerted/bealerted/internal/watch"
	"github.com/bealerted/bealerted/internal/web"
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
var Run = program.Program[*Config]{Name: "ba-dashboard", Usage: usage, Load: Load, New: newDashboard}.Run

// Page is what the page shows.
type Page struct {
	Version string   `json:"version"`
	GroupBy []string `json:"groupBy"`
	// ReadOnly tells that the silences cannot be changed.
	ReadOnly bool                   `json:"readOnly"`
	Servers  []watch.ServerStatus   `json:"servers"`
	Alerts   []*watch.Alert         `json:"alerts"`
	Silences []*watch.MergedSilence `json:"silences"`
}

type dashboard struct {
	program.Host
	watcher *watch.Watcher

	mu      sync.Mutex
	current *Config
	// content is the page in JSON, and etag its hash.
	content []byte
	etag    string
}

func newDashboard(host program.Host) program.Service[*Config] {
	d := &dashboard{Host: host}
	d.watcher = watch.New(host.Log, d.render)
	return d
}

// Update implements program.Service.
func (d *dashboard) Update(ctx context.Context, c *Config) error {
	return d.watcher.Update(ctx, c.Config, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.current = c
	})
}

// Wait implements program.Service.
func (d *dashboard) Wait() { d.watcher.Wait() }

// Metrics implements program.Service.
func (d *dashboard) Metrics(prefix string) prometheus.Collector { return d.watcher.Metrics(prefix) }

func (d *dashboard) config() *Config {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.current
}

// render writes the page once for everyone.
func (d *dashboard) render(state watch.State) {
	d.mu.Lock()
	defer d.mu.Unlock()
	content, err := json.Marshal(Page{d.Version, d.current.GroupBy, d.current.ReadOnly, state.Servers, state.Alerts, state.Silences})
	if err != nil {
		d.Log.Error("the page cannot be written", "error", err)
		return
	}
	sum := sha256.Sum256(content)
	d.content, d.etag = content, `"`+hex.EncodeToString(sum[:8])+`"`
}

// Public implements program.Service.
func (d *dashboard) Public(*http.Request) bool { return false }

// Handle implements program.Service.
func (d *dashboard) Handle(mux *http.ServeMux) {
	mux.Handle("GET /{$}", web.Redirect(Path))
	mux.Handle("GET "+strings.TrimSuffix(Path, "/"), web.Redirect(Path))
	mux.Handle("GET "+Path, web.Interface(Path, embedded))
	mux.HandleFunc("GET /api/ba-dashboard/v1/alerts", d.alerts)
	mux.HandleFunc("GET /api/ba-dashboard/v1/session", d.session)
	mux.HandleFunc("POST /api/ba-dashboard/v1/silences", d.change(d.setSilence))
	mux.HandleFunc("POST /api/ba-dashboard/v1/silences/end", d.change(d.endSilence))
}

func (d *dashboard) alerts(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	content, etag := d.content, d.etag
	d.mu.Unlock()
	for name, value := range map[string]string{"Content-Type": "application/json", "ETag": etag, "Cache-Control": "no-cache", "X-Content-Type-Options": "nosniff"} {
		w.Header().Set(name, value)
	}
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(content)
}
