// Package alertmanager reads what notifies the alerts: routes, receivers, inhibition rules and
// time intervals. They are in the configuration of bealerted, in the file of a Prometheus
// Alertmanager, or in both.
package alertmanager

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/prometheus/alertmanager/pkg/labels"
	amtemplate "github.com/prometheus/alertmanager/template"
	"github.com/prometheus/alertmanager/timeinterval"
	commoncfg "github.com/prometheus/common/config"
	"go.yaml.in/yaml/v3"

	"github.com/bealerted/bealerted/internal/document"
)

// Config is the content of one or two files. The receivers have the global settings that they
// use, and the routes those that they inherit.
type Config struct {
	// ResolveTimeout is when an alert without an end is resolved, if it is not
	// received again.
	ResolveTimeout time.Duration
	Route          *Route
	InhibitRules   []InhibitRule
	Receivers      []Receiver
	// TimeIntervals has the intervals of each name.
	TimeIntervals map[string][]timeinterval.TimeInterval
	// Templates are the patterns of the template files.
	Templates []string
	// Template has the default templates and those of the files.
	Template *amtemplate.Template
	// Replaced names what the configuration of bealerted replaces in the file of an
	// Alertmanager.
	Replaced []string
}

// Receiver returns the receiver of a route.
func (c *Config) Receiver(name string) Receiver {
	for _, r := range c.Receivers {
		if r.Name == name {
			return r
		}
	}
	return Receiver{Name: name}
}

// Fallbacks returns a receiver, then those to use one after the other when the previous one fails.
func (c *Config) Fallbacks(name string) []Receiver {
	list := []Receiver{c.Receiver(name)}
	for next := list[0].Fallback; next != ""; next = list[len(list)-1].Fallback {
		list = append(list, c.Receiver(next))
	}
	return list
}

// Route is a node of the routing tree.
type Route struct {
	Receiver string
	// GroupBy are the labels that identify a group of alerts. All means that each
	// alert has its own group.
	GroupBy        []string
	GroupByAll     bool
	GroupWait      time.Duration
	GroupInterval  time.Duration
	RepeatInterval time.Duration
	// Labels are given to the templates. They are templates too.
	Labels map[string]string

	// The next fields are not inherited.

	Matchers            labels.Matchers
	Continue            bool
	MuteTimeIntervals   []string
	ActiveTimeIntervals []string
	Routes              []*Route
}

// Count returns the number of routes, this one included.
func (r *Route) Count() int {
	count := 1
	for _, child := range r.Routes {
		count += child.Count()
	}
	return count
}

// InhibitRule mutes the alerts that match the target while an alert matches the
// source, if both have the same values for the labels of Equal.
type InhibitRule struct {
	Name   string
	Source labels.Matchers
	Target labels.Matchers
	Equal  []string
}

// URL is an HTTP or HTTPS address. It may hold a secret.
type URL struct{ *url.URL }

// UnmarshalYAML implements yaml.Unmarshaler. Errors do not show the address.
func (u *URL) UnmarshalYAML(n *yaml.Node) error {
	var text string
	if err := n.Decode(&text); err != nil {
		return err
	}
	parsed, err := url.Parse(text)
	if err != nil || parsed.Scheme != "http" && parsed.Scheme != "https" || parsed.Host == "" {
		return errors.New("want an address such as https://host/path")
	}
	u.URL = parsed
	return nil
}

// Sections has the parts of a file that notify the alerts, before they are checked.
type Sections struct {
	file  string
	root  *yaml.Node
	nodes map[string]*yaml.Node
}

// SectionNames are the names of the parts, which are the same in both files.
var SectionNames = []string{"global", "route", "receivers", "inhibit_rules", "time_intervals", "mute_time_intervals", "templates"}

// NewSections returns the parts of the configuration of bealerted, or nil if it has none.
func NewSections(file string, root *yaml.Node, nodes map[string]*yaml.Node) *Sections {
	s := &Sections{file: file, root: root, nodes: map[string]*yaml.Node{}}
	for _, name := range SectionNames {
		if n := nodes[name]; !document.IsNull(document.Resolve(n)) {
			s.nodes[name] = n
		}
	}
	if len(s.nodes) == 0 {
		return nil
	}
	return s
}

// Load reads the file of an Alertmanager.
func Load(path string) (*Config, error) { return Merge(nil, path) }

// Parse reads the file of an Alertmanager. The name is used in errors, and its directory for
// the relative paths.
func Parse(name string, data []byte) (*Config, error) { return read(nil, name, data) }

// Merge reads the parts of the configuration of bealerted, which may be nil, and the file of an
// Alertmanager, whose path may be empty. The first ones have priority:
//
//   - its route and its inhibition rules replace those of the file;
//   - its receivers, time intervals and templates replace those with the same name, and the
//     others are added.
//
// The global settings of each one are only for its own receivers, so that a secret of one is
// never sent to a server of the other.
//
// Relative paths of the templates and of the HTTP settings start from the directory of the
// file, others from the current directory, like in Alertmanager. Every problem is reported at
// once, as *document.Error values joined in a single error. Errors never show secrets.
func Merge(own *Sections, path string) (*Config, error) {
	if path == "" {
		return read(own, "", nil)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return read(own, path, data)
}

func read(own *Sections, name string, data []byte) (*Config, error) {
	result := &Config{}
	receivers, texts := map[string]bool{}, &templates{}
	var parsers []*parser // The first one has priority.
	add := func(s *Sections, p *document.Parser) *parser {
		one := &parser{Parser: p, sections: s, directory: filepath.Dir(s.file), result: result, templates: texts, receivers: receivers, fallbacks: map[string]*yaml.Node{}}
		parsers = append(parsers, one)
		return one
	}
	if own != nil {
		add(own, document.NewParser(own.file))
	}
	if name != "" {
		file := &Sections{file: name}
		p := add(file, document.NewParser(name))
		documents := 0
		p.Read(data, func(root *yaml.Node) {
			documents++
			if documents > 1 {
				p.Errorf(root, "the configuration must be a single YAML document")
				return
			}
			p.file(root)
		})
	}
	if len(parsers) == 0 {
		return nil, errors.New("route is required")
	}
	// Problems of the YAML itself would cause others that make no sense.
	last := parsers[len(parsers)-1]
	if last.sections.nodes != nil || last.Count() == 0 {
		merge(parsers, result)
	}
	var errs []error
	for _, p := range parsers {
		errs = append(errs, p.Err())
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return result, nil
}

type parser struct {
	*document.Parser
	sections  *Sections
	directory string
	global    global

	// The next fields are common to both files.

	result    *Config
	templates *templates
	receivers map[string]bool

	// fallbacks has where the receivers of this file name another one.
	fallbacks map[string]*yaml.Node
}

// file finds the parts in the file of an Alertmanager.
func (p *parser) file(root *yaml.Node) {
	targets := map[string]any{}
	names := append([]string{"tracing", "event_recorder"}, SectionNames...)
	for _, name := range names {
		targets[name] = new(*yaml.Node)
	}
	found := p.Fields(root, "configuration", targets)
	if document.Resolve(root).Kind != yaml.MappingNode {
		return
	}
	for _, name := range []string{"tracing", "event_recorder"} {
		if n := found[name]; !document.IsNull(document.Resolve(n)) {
			p.Errorf(n, "%s is not supported", name)
		}
		delete(found, name)
	}
	p.sections.root, p.sections.nodes = root, found
}

// has tells whether the file has a part, even empty.
func (p *parser) has(name string) bool {
	return !document.IsNull(document.Resolve(p.sections.nodes[name]))
}

// merge reads the parts of the files. The first one has priority.
func merge(parsers []*parser, result *Config) {
	loadTemplates(parsers)
	for _, p := range parsers {
		p.readGlobal(p.sections.nodes["global"])
		p.readReceivers(p.sections.nodes["receivers"])
	}
	for _, p := range parsers {
		p.checkFallbacks()
	}
	for _, p := range slices.Backward(parsers) {
		if result.ResolveTimeout == 0 || document.Children(p.sections.nodes["global"])["resolve_timeout"] != nil {
			result.ResolveTimeout = time.Duration(p.global.ResolveTimeout)
		}
	}
	taken := map[string]bool{}
	for _, p := range parsers {
		own := map[string]bool{}
		p.readTimeIntervals("mute_time_intervals", taken, own)
		p.readTimeIntervals("time_intervals", taken, own)
		for name := range own {
			taken[name] = true
		}
	}
	if p := parsers[chooses(parsers, "inhibit_rules")]; p.has("inhibit_rules") {
		p.readInhibitRules(p.sections.nodes["inhibit_rules"])
	}
	p := parsers[chooses(parsers, "route")]
	if !p.has("route") {
		p.Errorf(p.sections.root, "route is required")
		return
	}
	// Same values as Alertmanager.
	result.Route = p.route(p.sections.nodes["route"], "route", &Route{
		GroupWait: 30 * time.Second, GroupInterval: 5 * time.Minute, RepeatInterval: 4 * time.Hour,
	}, true)
	p.Context = ""
}

// checkFallbacks reports the fallback receivers that could never notify anybody.
func (p *parser) checkFallbacks() {
	defer func() { p.Context = "" }()
	for _, r := range p.result.Receivers {
		n := p.fallbacks[r.Name]
		if n == nil {
			continue
		}
		p.Context = fmt.Sprintf("receiver %q", r.Name)
		switch {
		case !p.receivers[r.Fallback]:
			p.Errorf(n, "unknown fallback receiver %q", r.Fallback)
			continue
		case len(r.Channels()) == 0:
			p.Errorf(n, "a receiver without channel cannot fail: it has no use for a fallback")
		case len(p.result.Receiver(r.Fallback).Channels()) == 0:
			p.Errorf(n, "the fallback receiver %q has no channel", r.Fallback)
		}
		path := []string{r.Name}
		for next := r.Fallback; next != ""; next = p.result.Receiver(next).Fallback {
			if slices.Contains(path, next) {
				if next == r.Name { // Otherwise the loop is reported for its own receivers.
					p.Errorf(n, "the fallback receivers make a loop: %s", strings.Join(append(path, next), ", then "))
				}
				break
			}
			path = append(path, next)
		}
	}
}

// chooses returns the index of the file whose part is used: the first one that has it.
func chooses(parsers []*parser, name string) int {
	for i, p := range parsers {
		if !p.has(name) {
			continue
		}
		if i == 0 && len(parsers) > 1 && parsers[1].has(name) {
			p.result.Replaced = append(p.result.Replaced, name)
		}
		return i
	}
	return len(parsers) - 1
}

func (p *parser) readInhibitRules(n *yaml.Node) {
	defer func() { p.Context = "" }()
	for i, n := range p.Items(n, "inhibit_rules") {
		p.Context = fmt.Sprintf("inhibit_rules[%d]", i)
		if name := p.Peek(n, "name"); name != "" {
			p.Context = fmt.Sprintf("inhibition rule %q", name)
		}
		p.result.InhibitRules = append(p.result.InhibitRules, p.inhibitRule(n))
	}
}

// readTimeIntervals leaves out the names that are taken by the file with priority, and adds the
// others to own.
func (p *parser) readTimeIntervals(what string, taken, own map[string]bool) {
	defer func() { p.Context = "" }()
	for i, item := range p.Items(p.sections.nodes[what], what) {
		var (
			name      string
			intervals *yaml.Node
		)
		p.Context = fmt.Sprintf("%s[%d]", what, i)
		if name := p.Peek(item, "name"); name != "" {
			p.Context = fmt.Sprintf("time interval %q", name)
		}
		found := p.Fields(item, "time interval", map[string]any{"name": &name, "time_intervals": &intervals})
		if name == "" {
			p.Errorf(item, "name is required")
			continue
		}
		if own[name] {
			p.Errorf(found["name"], "the name is used twice")
			continue
		}
		own[name] = true
		if taken[name] {
			p.result.Replaced = append(p.result.Replaced, fmt.Sprintf("time interval %q", name))
			continue
		}
		list := TimeIntervals(p.Parser, intervals, "time_intervals")
		if p.result.TimeIntervals == nil {
			p.result.TimeIntervals = map[string][]timeinterval.TimeInterval{}
		}
		p.result.TimeIntervals[name] = list
	}
}

// TimeIntervals reads a list of time intervals, in the format of Alertmanager. Without a location,
// they are in UTC.
func TimeIntervals(p *document.Parser, n *yaml.Node, what string) []timeinterval.TimeInterval {
	list := []timeinterval.TimeInterval{}
	for _, n := range p.Items(n, what) {
		var (
			interval timeinterval.TimeInterval
			times    *yaml.Node
		)
		p.Fields(n, what, map[string]any{
			"times":         &times,
			"weekdays":      &interval.Weekdays,
			"days_of_month": &interval.DaysOfMonth,
			"months":        &interval.Months,
			"years":         &interval.Years,
			"location":      &interval.Location,
		})
		for _, n := range p.Items(times, "times") {
			var (
				r          timeinterval.TimeRange
				start, end string
			)
			before := p.Count()
			p.Fields(n, "times", map[string]any{"start_time": &start, "end_time": &end})
			if p.Count() > before {
				continue
			}
			if err := n.Decode(&r); err != nil {
				p.FieldError(n, "times", err)
			}
			interval.Times = append(interval.Times, r)
		}
		list = append(list, interval)
	}
	return list
}

func (p *parser) inhibitRule(n *yaml.Node) InhibitRule {
	var (
		rule                           InhibitRule
		sourceMatch, sourceRE, sources *yaml.Node
		targetMatch, targetRE, targets *yaml.Node
	)
	found := p.Fields(n, "inhibit_rules", map[string]any{
		"name":            &rule.Name,
		"source_match":    &sourceMatch,
		"source_match_re": &sourceRE,
		"source_matchers": &sources,
		"target_match":    &targetMatch,
		"target_match_re": &targetRE,
		"target_matchers": &targets,
		"equal":           &rule.Equal,
	})
	rule.Source = p.allMatchers(sourceMatch, sourceRE, sources, "source_")
	rule.Target = p.allMatchers(targetMatch, targetRE, targets, "target_")
	for _, name := range rule.Equal {
		if !validLabel(name) {
			p.Errorf(found["equal"], "invalid label name %q in equal", name)
		}
	}
	return rule
}

func validLabel(name string) bool { return name != "" && utf8.ValidString(name) }

// http reads HTTP settings. It returns nil if there are none.
func (p *parser) http(n *yaml.Node) *commoncfg.HTTPClientConfig {
	if document.IsNull(document.Resolve(n)) {
		return nil
	}
	c := &commoncfg.HTTPClientConfig{}
	if p.decode(n, "http_config", c) {
		c.SetDirectory(p.directory)
	}
	return c
}

// LoadHTTP reads a file with HTTP settings, such as basic_auth and tls_config, in the format
// of http_config.
func LoadHTTP(path string) (*commoncfg.HTTPClientConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	p := &parser{Parser: document.NewParser(path), directory: filepath.Dir(path)}
	result := &commoncfg.DefaultHTTPClientConfig
	documents := 0
	p.Read(data, func(root *yaml.Node) {
		if documents++; documents > 1 {
			p.Errorf(root, "want a single YAML document")
			return
		}
		if c := p.http(root); c != nil {
			result = c
		}
	})
	return result, p.Err()
}

func (p *parser) tls(n *yaml.Node, what string) *commoncfg.TLSConfig {
	if document.IsNull(document.Resolve(n)) {
		return nil
	}
	c := &commoncfg.TLSConfig{}
	p.decode(n, what, c)
	return c
}

// decode reads a mapping into a type of the Prometheus library.
func (p *parser) decode(n *yaml.Node, what string, target any) bool {
	before := p.Count()
	if document.Resolve(n).Kind != yaml.MappingNode {
		p.Errorf(n, "%s must be a mapping", what)
		return false
	}
	p.Known(n, what, reflect.TypeOf(target))
	p.checkHTTP(n)
	if p.Count() > before {
		return false
	}
	if err := n.Decode(target); err != nil {
		p.FieldError(n, what, err)
		return false
	}
	return true
}

// checkHTTP reports, in HTTP settings, what the library would accept but not use,
// and the invalid addresses, which the library shows with their password.
func (p *parser) checkHTTP(n *yaml.Node) {
	n = document.Resolve(n)
	if n.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i < len(n.Content); i += 2 {
		key, value := n.Content[i].Value, document.Resolve(n.Content[i+1])
		switch {
		case key == "http_headers" || key == "claims" || key == "endpoint_params" || key == "proxy_connect_header":
			// The names are free.
		case strings.HasSuffix(key, "_ref"):
			p.Errorf(value, "%s requires a secret manager, which is not supported", key)
		case key == "proxy_url":
			if _, err := url.Parse(value.Value); err != nil {
				p.Errorf(value, "invalid proxy_url")
			}
		default:
			p.checkHTTP(value)
		}
	}
}
