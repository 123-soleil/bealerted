package status

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/prometheus/alertmanager/pkg/labels"
	"go.yaml.in/yaml/v3"

	"github.com/bealerted/bealerted/internal/accounts"
	"github.com/bealerted/bealerted/internal/document"
	"github.com/bealerted/bealerted/internal/program"
	"github.com/bealerted/bealerted/internal/watch"
	"github.com/bealerted/bealerted/internal/webconfig"
)

const (
	defaultListen = "localhost:8884"
	// defaultDelay is how long an alert lasts before the customers see it.
	defaultDelay = 5 * time.Minute
	// defaultStorage is next to the configuration.
	defaultStorage = "ba-status-data"
)

// Config is the configuration of ba-status.
type Config struct {
	watch.Config
	// Products has at least one element. Names are unique.
	Products []Product
	Page     Page
	// Users can log in to correct the page. It is nil without accounts.
	Users *accounts.Config
	// StoragePath is a directory for the corrections.
	StoragePath string
	// Incidents is nil without a ba-incident.
	Incidents *Incidents
	Web       webconfig.Section
}

// Product is something that the customers use.
type Product struct {
	// Name is for the API and the logs.
	Name string
	// Title and Description are for the customers. The latter may be empty.
	Title, Description string
	// Unavailable and Degraded choose the alerts that change its state: one that all the matchers
	// of one element match is enough.
	Unavailable, Degraded []labels.Matchers
	// Delay is how long an alert must last to change the state, or a server must be down for the
	// state to be unknown.
	Delay time.Duration
	// Servers are the names of those that know the product. If there is none, all of them do.
	Servers []string
}

// Page is what all the products have in common for the customers.
type Page struct {
	Title string
	// Language is that of the texts, such as fr or pt-BR. Dates follow it too.
	Language string
	Texts    Texts
	// Public removes the password.
	Public bool
	// untranslated counts the texts that stay in English in another language.
	untranslated int
}

// Texts are those of the page. Since and Outdated have {time}, where the time goes.
type Texts struct {
	Operational     string
	Degraded        string
	Unavailable     string
	Unknown         string
	AllOperational  string
	SomeDegraded    string
	SomeUnavailable string
	SomeUnknown     string
	Since           string
	Outdated        string

	// The others are only used with ba-incident.
	Incidents, Maintenances, History                string
	Investigating, Identified, Monitoring, Resolved string
	InProgress, IncidentsUnknown                    string
}

// incidentTexts are the names of those that are only used with ba-incident.
var incidentTexts = []string{"incidents", "maintenances", "history", "investigating", "identified", "monitoring", "resolved", "in_progress", "incidents_unknown"}

func defaultTexts() Texts {
	return Texts{
		Operational: "Operational", Degraded: "Degraded", Unavailable: "Unavailable", Unknown: "Unknown",
		AllOperational:  "All products are operational",
		SomeDegraded:    "Some products are degraded",
		SomeUnavailable: "Some products are unavailable",
		SomeUnknown:     "The state of some products is unknown",
		Since:           "since {time}",
		Outdated:        "This page is not up to date since {time}.",

		Incidents: "Incidents", Maintenances: "Planned maintenances", History: "Resolved incidents",
		Investigating: "Investigating", Identified: "Identified", Monitoring: "Monitoring", Resolved: "Resolved",
		InProgress: "In progress", IncidentsUnknown: "The incidents and the maintenances cannot be shown now.",
	}
}

// timeMark is where a time goes in a text.
const timeMark = "{time}"

func (t *Texts) fields() map[string]*string {
	return map[string]*string{
		"operational": &t.Operational, "degraded": &t.Degraded, "unavailable": &t.Unavailable, "unknown": &t.Unknown,
		"all_operational": &t.AllOperational, "some_degraded": &t.SomeDegraded, "some_unavailable": &t.SomeUnavailable, "some_unknown": &t.SomeUnknown,
		"since": &t.Since, "outdated": &t.Outdated,
		"incidents": &t.Incidents, "maintenances": &t.Maintenances, "history": &t.History,
		"investigating": &t.Investigating, "identified": &t.Identified, "monitoring": &t.Monitoring, "resolved": &t.Resolved,
		"in_progress": &t.InProgress, "incidents_unknown": &t.IncidentsUnknown,
	}
}

// Section implements program.Config.
func (c *Config) Section() webconfig.Section { return c.Web }

// Accounts implements program.Config. They are for the team: the customers do not log in.
func (c *Config) Accounts() *accounts.Config { return c.Users }

// Check implements program.Config.
func (c *Config) Check() error {
	_, err := c.Incidents.client()
	return errors.Join(c.Config.Check(), err)
}

// Summary implements program.Config.
func (c *Config) Summary() string {
	text := fmt.Sprintf("servers: %d, products: %d", len(c.Servers), len(c.Products))
	if c.Page.untranslated > 0 {
		text += fmt.Sprintf(", texts still in English: %d", c.Page.untranslated)
	}
	return text
}

// Load reads a configuration file.
func Load(path string) (*Config, error) {
	c := &Config{}
	return c, program.ReadFile(path, func(p *document.Parser, directory string, root *yaml.Node) {
		var products, page, users, incidents, section *yaml.Node
		watched := watch.NewSettings()
		fields := map[string]any{"products": &products, "page": &page, "accounts": &users, "incidents": &incidents, "storage_path": &c.StoragePath, "web": &section}
		maps.Copy(fields, watched.Fields())
		before := p.Count()
		found := p.Fields(root, "configuration", fields)
		c.Web = program.WebSection(p, directory, section, defaultListen)
		c.Incidents = parseIncidents(p, directory, incidents)
		c.Page = parsePage(p, page, c.Incidents != nil)
		c.Users = accounts.Parse(p, users)
		if c.StoragePath == "" {
			c.StoragePath = defaultStorage
		}
		if !filepath.IsAbs(c.StoragePath) {
			c.StoragePath = filepath.Join(directory, c.StoragePath)
		}
		c.Config = watched.Read(p, directory, root, found, before)
		var servers []string
		for _, s := range c.Servers {
			servers = append(servers, s.Name)
		}
		items := p.Items(products, "products")
		if len(items) == 0 && p.Count() == before {
			p.Errorf(root, "products must have at least one product")
		}
		names := map[string]bool{}
		for _, item := range items {
			if name := p.Peek(item, "name"); name != "" {
				p.Context = fmt.Sprintf("product %q", name)
			}
			one := parseProduct(p, item, servers)
			p.Context = ""
			if one.Name != "" && names[one.Name] {
				p.Errorf(item, "product %q is defined twice", one.Name)
			}
			names[one.Name] = true
			c.Products = append(c.Products, one)
		}
	})
}

var (
	validName     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	validLanguage = regexp.MustCompile(`^[a-zA-Z]{2,3}(-[a-zA-Z0-9]{2,8})*$`)
)

func parseProduct(p *document.Parser, n *yaml.Node, known []string) Product {
	var (
		one                            Product
		unavailable, degraded, servers *yaml.Node
	)
	delay := document.Duration(defaultDelay)
	found := p.Fields(n, "product", map[string]any{
		"name": &one.Name, "title": &one.Title, "description": &one.Description, "delay": &delay,
		"unavailable": &unavailable, "degraded": &degraded, "servers": &servers,
	})
	if m := document.Resolve(n); m == nil || m.Kind != yaml.MappingNode {
		return one
	}
	if p.Required(n, found, "name", one.Name) && !validName.MatchString(one.Name) {
		p.Errorf(found["name"], "invalid name, want lowercase letters, digits, - and _: title is the name for the customers")
	}
	if one.Title == "" {
		one.Title = one.Name
	}
	one.Delay = time.Duration(delay)
	p.NotNegative(found["delay"], "delay", delay < 0)
	before := p.Count()
	one.Unavailable = parseConditions(p, unavailable, "unavailable")
	one.Degraded = parseConditions(p, degraded, "degraded")
	if len(one.Unavailable)+len(one.Degraded) == 0 && p.Count() == before {
		p.Errorf(n, "unavailable or degraded is required: without them, no alert changes the state of the product")
	}
	for _, item := range p.Items(servers, "servers") {
		var name string
		if err := item.Decode(&name); err != nil {
			p.FieldError(item, "servers", err)
			continue
		}
		if !slices.Contains(known, name) {
			p.Errorf(item, "unknown server %q", name)
			continue
		}
		one.Servers = append(one.Servers, name)
	}
	if list := document.Resolve(servers); !document.IsNull(list) && list.Kind == yaml.SequenceNode && len(list.Content) == 0 {
		p.Errorf(list, "servers must have at least one name, or be left out for all of them")
	}
	return one
}

func parseConditions(p *document.Parser, n *yaml.Node, what string) []labels.Matchers {
	var all []labels.Matchers
	for _, item := range p.Items(n, what) {
		var matchers *yaml.Node
		before := p.Count()
		p.Fields(item, what, map[string]any{"matchers": &matchers})
		list := watch.Matchers(p, matchers)
		if len(list) == 0 && p.Count() == before {
			p.Errorf(item, "matchers must have at least one matcher: without any, all the alerts would match")
		}
		all = append(all, list)
	}
	return all
}

func parsePage(p *document.Parser, n *yaml.Node, incidents bool) Page {
	page := Page{Title: "Status", Language: "en", Texts: defaultTexts(), Public: true}
	if document.IsNull(document.Resolve(n)) {
		return page
	}
	var texts *yaml.Node
	found := p.Fields(n, "page", map[string]any{"title": &page.Title, "language": &page.Language, "texts": &texts, "public": &page.Public})
	if !validLanguage.MatchString(page.Language) {
		p.Errorf(found["language"], "invalid language, want a code such as fr or pt-BR")
	}
	targets := map[string]any{}
	all := page.Texts.fields()
	for name, text := range all {
		targets[name] = text
	}
	given := map[string]*yaml.Node{}
	if !document.IsNull(document.Resolve(texts)) {
		given = p.Fields(texts, "texts", targets)
	}
	for _, name := range slices.Sorted(maps.Keys(given)) {
		if all[name] == nil {
			continue // It is already an error.
		}
		times := 0
		if name == "since" || name == "outdated" {
			times = 1
		}
		switch text := *all[name]; {
		case strings.TrimSpace(text) == "":
			p.Errorf(given[name], "%s must not be empty", name)
		case strings.Count(text, timeMark) != times && times == 1:
			p.Errorf(given[name], "%s must have %s once, where the time goes", name, timeMark)
		case strings.Count(text, timeMark) != times:
			p.Errorf(given[name], "%s has no time: %s must not be in it", name, timeMark)
		}
	}
	if base, _, _ := strings.Cut(strings.ToLower(page.Language), "-"); base != "en" {
		for name := range all {
			if given[name] == nil && (incidents || !slices.Contains(incidentTexts, name)) {
				page.untranslated++
			}
		}
	}
	return page
}
