package display

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/prometheus/alertmanager/pkg/labels"
	"go.yaml.in/yaml/v3"

	"github.com/bealerted/bealerted/internal/alertmanager"
	"github.com/bealerted/bealerted/internal/document"
	"github.com/bealerted/bealerted/internal/program"
	"github.com/bealerted/bealerted/internal/watch"
	"github.com/bealerted/bealerted/internal/webconfig"
)

const defaultListen = "localhost:8882"

// Config is the configuration of ba-display.
type Config struct {
	watch.Config
	// Screens has at least one element. Names are unique.
	Screens []Screen
	Web     webconfig.Section
}

// Screen is a page that shows alerts without any action of a person.
type Screen struct {
	// Name is a part of its address.
	Name  string
	Title string
	// Matchers choose the alerts: all of them must match.
	Matchers labels.Matchers
	// MinLevel hides the less serious alerts, and those without a level. It may be empty.
	MinLevel string
	// GroupBy has the labels that make a card.
	GroupBy []string
	// TurnPages is how long each page stays if there are too many cards. If it is zero, only the
	// most serious ones are there.
	TurnPages time.Duration
	// Theme is dark or light.
	Theme string
}

// Section implements program.Config.
func (c *Config) Section() webconfig.Section { return c.Web }

// Summary implements program.Config.
func (c *Config) Summary() string {
	return fmt.Sprintf("servers: %d, screens: %d", len(c.Servers), len(c.Screens))
}

// Load reads a configuration file.
func Load(path string) (*Config, error) {
	c := &Config{}
	return c, program.ReadFile(path, func(p *document.Parser, directory string, root *yaml.Node) {
		var screens, section *yaml.Node
		watched := watch.NewSettings()
		fields := map[string]any{"screens": &screens, "web": &section}
		maps.Copy(fields, watched.Fields())
		before := p.Count()
		found := p.Fields(root, "configuration", fields)
		c.Web = program.WebSection(p, directory, section, defaultListen)
		c.Screens = parseScreens(p, screens)
		c.Config = watched.Read(p, directory, root, found, before)
	})
}

// screenName has no dot, unlike the files of the page.
var screenName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// parseScreens returns a screen with all the alerts if none is declared.
func parseScreens(p *document.Parser, list *yaml.Node) []Screen {
	if document.IsNull(document.Resolve(list)) {
		return []Screen{{Name: "main", Title: "Alerts", GroupBy: []string{"alertname"}, Theme: "dark"}}
	}
	var screens []Screen
	names := map[string]bool{}
	items := p.Items(list, "screens")
	if n := document.Resolve(list); n.Kind == yaml.SequenceNode && len(items) == 0 {
		p.Errorf(list, "screens must have at least one screen, or be left out")
	}
	for _, item := range items {
		s := parseScreen(p, item)
		if s.Name != "" && names[s.Name] {
			p.Errorf(item, "screen %q is defined twice", s.Name)
		}
		names[s.Name] = true
		screens = append(screens, s)
	}
	return screens
}

func parseScreen(p *document.Parser, n *yaml.Node) Screen {
	if name := p.Peek(n, "name"); name != "" {
		p.Context = fmt.Sprintf("screen %q", name)
	}
	defer func() { p.Context = "" }()
	s := Screen{Theme: "dark"}
	var matchers, groupBy *yaml.Node
	var turn document.Duration
	found := p.Fields(n, "screen", map[string]any{
		"name": &s.Name, "title": &s.Title, "matchers": &matchers, "min_level": &s.MinLevel, "group_by": &groupBy, "turn_pages": &turn, "theme": &s.Theme,
	})
	if m := document.Resolve(n); m == nil || m.Kind != yaml.MappingNode {
		return s
	}
	if p.Required(n, found, "name", s.Name) && !screenName.MatchString(s.Name) {
		p.Errorf(found["name"], "invalid name, want lowercase letters, digits, - and _: it is in the address of the screen")
	}
	if s.Title == "" {
		s.Title = "Alerts"
	}
	for _, item := range p.Items(matchers, "matchers") {
		var text string
		if err := item.Decode(&text); err != nil {
			p.FieldError(item, "matchers", err)
			continue
		}
		list, err := alertmanager.ParseMatchers(text)
		if err != nil {
			p.Errorf(item, "invalid matchers: %w", err)
			continue
		}
		s.Matchers = append(s.Matchers, list...)
	}
	if s.MinLevel != "" && !slices.Contains(watch.Levels, s.MinLevel) {
		p.Errorf(found["min_level"], "invalid min_level, want %s", strings.Join(watch.Levels, ", "))
	}
	s.GroupBy = watch.GroupBy(p, groupBy)
	if s.TurnPages = time.Duration(turn); found["turn_pages"] != nil && s.TurnPages != 0 && s.TurnPages < 5*time.Second {
		p.Errorf(found["turn_pages"], "turn_pages must be at least 5s, or 0 to not turn")
	}
	if s.Theme != "dark" && s.Theme != "light" {
		p.Errorf(found["theme"], "invalid theme, want dark or light")
	}
	return s
}
