// Package status is ba-status: a page for the customers, with the state of the products that the
// alerts of one or several bealerted give. It never shows the alerts.
package status

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"html/template"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/bealerted/bealerted/internal/program"
	"github.com/bealerted/bealerted/internal/watch"
	"github.com/bealerted/bealerted/internal/web"
)

const usage = `Usage: ba-status <command>

Commands:
  run --config <file>
           Serve the status page of the products of the configuration, on
           http://localhost:8884 by default. SIGHUP reloads the file.
  check --config <file>
           Check the configuration, without connecting to the servers
  version, --version
           Show the version`

// Path is the address of the page.
const Path = "/ba-status/"

const apiPath = "/api/ba-status/v1/"

var (
	//go:embed static
	embedded embed.FS
	//go:embed page.html
	pageText string
	// The page is complete without JavaScript, which only keeps it up to date.
	pageTemplate = template.Must(template.New("page").Funcs(template.FuncMap{"around": around}).Parse(pageText))
)

// Run is a command.Runner.
var Run = program.Program[*Config]{Name: "ba-status", Usage: usage, Load: Load, New: newStatus}.Run

type status struct {
	program.Host
	watcher *watch.Watcher
	files   web.Files

	mu      sync.Mutex
	current *Config
	// states are the last ones, by the name of the product.
	states map[string]string
	// page and view are the answers, for people and for programs.
	page, view web.File
}

func newStatus(host program.Host) program.Service[*Config] {
	s := &status{Host: host, files: web.NewFiles(embedded), states: map[string]string{}}
	s.watcher = watch.New(host.Log, s.render)
	return s
}

// Update implements program.Service.
func (s *status) Update(ctx context.Context, c *Config) error {
	return s.watcher.Update(ctx, c.Config, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.current = c
	})
}

// Wait implements program.Service.
func (s *status) Wait() { s.watcher.Wait() }

// Metrics implements program.Service.
func (s *status) Metrics(prefix string) prometheus.Collector { return s.watcher.Metrics(prefix) }

// View is what the customers can know.
type View struct {
	Title string `json:"title"`
	// State is the worst one of the products.
	State    string        `json:"state"`
	Products []ProductView `json:"products"`
}

// ProductView is a product for the customers.
type ProductView struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	// State is operational, degraded, unavailable or unknown.
	State string `json:"state"`
	// Since is when the problem started. An operational product has none.
	Since time.Time `json:"since,omitzero"`
}

// render writes the answers once for everyone. The watcher calls it at each read of a server, even
// one that fails, so the delays need no other clock.
func (s *status) render(state watch.State) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.current
	now := time.Now()
	view := View{Title: c.Page.Title, State: Operational, Products: []ProductView{}}
	states := map[string]string{}
	for i := range c.Products {
		p := &c.Products[i]
		r := p.evaluate(state, now)
		if before := s.states[p.Name]; before != "" && before != r.state {
			s.Log.Info("the state of a product changes", "product", p.Name, "before", before, "after", r.state, "cause", r.cause)
		}
		states[p.Name] = r.state
		view.Products = append(view.Products, ProductView{p.Name, p.Title, p.Description, r.state, r.since.UTC().Truncate(time.Second)})
		if slices.Index(worst, r.state) < slices.Index(worst, view.State) {
			view.State = r.state
		}
	}
	s.states = states
	data, err := json.Marshal(view)
	var page bytes.Buffer
	if err == nil {
		err = pageTemplate.Execute(&page, struct {
			View
			Page
			Summary string
			Names   map[string]string
		}{view, c.Page, c.Page.Texts.summary(view.State), c.Page.Texts.names()})
	}
	if err != nil {
		s.Log.Error("the page cannot be written", "error", err)
		return
	}
	s.view, s.page = web.NewFile(".json", data), web.NewFile(".html", page.Bytes())
}

func (t *Texts) names() map[string]string {
	return map[string]string{Operational: t.Operational, Degraded: t.Degraded, Unavailable: t.Unavailable, Unknown: t.Unknown}
}

func (t *Texts) summary(state string) string {
	return map[string]string{Operational: t.AllOperational, Degraded: t.SomeDegraded, Unavailable: t.SomeUnavailable, Unknown: t.SomeUnknown}[state]
}

// around splits a text where the time goes.
func around(text string) []string {
	before, after, _ := strings.Cut(text, timeMark)
	return []string{before, after}
}

// Public implements program.Service: a password may still protect the metrics.
func (s *status) Public(r *http.Request) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := r.URL.Path
	return s.current.Page.Public && (path == "/" || strings.HasPrefix(path+"/", Path) || strings.HasPrefix(path, apiPath))
}

// Handle implements program.Service.
func (s *status) Handle(mux *http.ServeMux) {
	mux.Handle("GET /{$}", web.Redirect(Path))
	mux.Handle("GET "+strings.TrimSuffix(Path, "/"), web.Redirect(Path))
	mux.HandleFunc("GET "+Path+"{$}", s.serve(func() web.File { return s.page }))
	mux.HandleFunc("GET "+apiPath+"status", s.serve(func() web.File { return s.view }))
	mux.HandleFunc("GET "+Path+"{name}", func(w http.ResponseWriter, r *http.Request) {
		s.files.Serve(w, r, r.PathValue("name"), "'none'")
	})
}

func (s *status) serve(current func() web.File) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		f := current()
		s.mu.Unlock()
		f.Serve(w, r, "'none'")
	}
}
