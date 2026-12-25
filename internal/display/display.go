// Package display is ba-display: the alerts of one or several bealerted, where nobody can click
// or scroll, such as a screen on a wall. It only reads their API.
package display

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

const usage = `Usage: ba-display <command>

Commands:
  run --config <file>
           Show the alerts of the servers of the configuration on screens,
           http://localhost:8882 by default. SIGHUP reloads the file.
  check --config <file>
           Check the configuration, without connecting to the servers
  version, --version
           Show the version`

// Path is the address of the first screen. The name of a screen comes after it.
const Path = "/ba-display/"

//go:embed static
var embedded embed.FS

// Run is a command.Runner.
var Run = program.Program[*Config]{Name: "ba-display", Usage: usage, Load: Load, New: newDisplay}.Run

type display struct {
	program.Host
	watcher *watch.Watcher

	mu      sync.Mutex
	current *Config
	// screens have the content of each screen, by name.
	screens map[string]content
}

// content is an answer in JSON, and its hash.
type content struct {
	data []byte
	etag string
}

func newDisplay(host program.Host) program.Service[*Config] {
	d := &display{Host: host}
	d.watcher = watch.New(host.Log, d.render)
	return d
}

// Update implements program.Service.
func (d *display) Update(ctx context.Context, c *Config) error {
	return d.watcher.Update(ctx, c.Config, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.current = c
	})
}

// Wait implements program.Service.
func (d *display) Wait() { d.watcher.Wait() }

// Metrics implements program.Service.
func (d *display) Metrics(prefix string) prometheus.Collector { return d.watcher.Metrics(prefix) }

// render writes each screen once for everyone.
func (d *display) render(state watch.State) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.screens = map[string]content{}
	for i := range d.current.Screens {
		s := &d.current.Screens[i]
		view := s.view(state)
		view.Version = d.Version
		data, err := json.Marshal(view)
		if err != nil {
			d.Log.Error("a screen cannot be written", "screen", s.Name, "error", err)
			continue
		}
		sum := sha256.Sum256(data)
		d.screens[s.Name] = content{data, `"` + hex.EncodeToString(sum[:8]) + `"`}
	}
}

// screen returns the content of a screen. The one without a name is the first.
func (d *display) screen(name string) (content, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if name == "" {
		name = d.current.Screens[0].Name
	}
	c, exists := d.screens[name]
	return c, exists
}

// Handle implements program.Service.
func (d *display) Handle(mux *http.ServeMux) {
	files := web.Interface(Path, embedded)
	mux.Handle("GET /{$}", web.Redirect(Path))
	mux.Handle("GET "+strings.TrimSuffix(Path, "/"), web.Redirect(Path))
	mux.Handle("GET "+Path, files)
	mux.HandleFunc("GET "+Path+"{name}", func(w http.ResponseWriter, r *http.Request) {
		if _, exists := d.screen(r.PathValue("name")); exists {
			// The same page for all of them: it reads its name in its address.
			r = r.Clone(r.Context())
			r.URL.Path = Path
		}
		files.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /api/ba-display/v1/screens/{name}", d.serve)
	mux.HandleFunc("GET /api/ba-display/v1/screens/{$}", d.serve)
}

func (d *display) serve(w http.ResponseWriter, r *http.Request) {
	c, exists := d.screen(r.PathValue("name"))
	if !exists {
		http.Error(w, "this screen is not in the configuration", http.StatusNotFound)
		return
	}
	for name, value := range map[string]string{"Content-Type": "application/json", "ETag": c.etag, "Cache-Control": "no-cache", "X-Content-Type-Options": "nosniff"} {
		w.Header().Set(name, value)
	}
	if r.Header.Get("If-None-Match") == c.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(c.data)
}
