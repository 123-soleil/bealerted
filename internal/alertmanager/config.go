// Package alertmanager reads the configuration files of Prometheus Alertmanager.
package alertmanager

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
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

// Config is the content of a file. The receivers have the global settings that they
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

// Load reads a configuration file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(path, data)
}

// Parse reads a configuration and the template files. Relative paths of the
// templates and of the HTTP settings start from the directory of the file, others
// from the current directory, like in Alertmanager.
//
// It reports every problem at once, as *document.Error values joined in a
// single error. Errors never show secrets.
func Parse(name string, data []byte) (*Config, error) {
	p := &parser{Parser: document.NewParser(name), directory: filepath.Dir(name)}
	documents := 0
	p.Read(data, func(root *yaml.Node) {
		documents++
		if documents > 1 {
			p.Errorf(root, "the configuration must be a single YAML document")
			return
		}
		p.config(root)
	})
	if documents == 0 && p.Count() == 0 {
		p.Errorf(nil, "route is required")
	}
	if err := p.Err(); err != nil {
		return nil, err
	}
	return &p.result, nil
}

type parser struct {
	*document.Parser
	directory string
	result    Config
	global    global
	templates templates
	receivers map[string]bool
}

func (p *parser) config(root *yaml.Node) {
	var global, route, inhibitRules, receivers, muteTimeIntervals, timeIntervals, tracing, recorder *yaml.Node
	found := p.Fields(root, "configuration", map[string]any{
		"global":              &global,
		"route":               &route,
		"inhibit_rules":       &inhibitRules,
		"receivers":           &receivers,
		"templates":           &p.result.Templates,
		"mute_time_intervals": &muteTimeIntervals,
		"time_intervals":      &timeIntervals,
		"tracing":             &tracing,
		"event_recorder":      &recorder,
	})
	if m := document.Resolve(root); m.Kind != yaml.MappingNode {
		return
	}
	for name, n := range map[string]*yaml.Node{"tracing": tracing, "event_recorder": recorder} {
		if !document.IsNull(document.Resolve(n)) {
			p.Errorf(n, "%s is not supported", name)
		}
	}
	for i, pattern := range p.result.Templates {
		p.result.Templates[i] = commoncfg.JoinDir(p.directory, pattern)
	}
	p.templates.load(p, found["templates"])
	p.readGlobal(global)
	p.readReceivers(receivers)
	p.readTimeIntervals(muteTimeIntervals, "mute_time_intervals")
	p.readTimeIntervals(timeIntervals, "time_intervals")
	for i, n := range p.Items(inhibitRules, "inhibit_rules") {
		p.Context = fmt.Sprintf("inhibit_rules[%d]", i)
		if name := p.Peek(n, "name"); name != "" {
			p.Context = fmt.Sprintf("inhibition rule %q", name)
		}
		p.result.InhibitRules = append(p.result.InhibitRules, p.inhibitRule(n))
	}
	p.Context = ""

	if document.IsNull(document.Resolve(route)) {
		p.Errorf(root, "route is required")
		return
	}
	// Same values as Alertmanager.
	p.result.Route = p.route(route, "route", &Route{
		GroupWait: 30 * time.Second, GroupInterval: 5 * time.Minute, RepeatInterval: 4 * time.Hour,
	}, true)
	p.Context = ""
}

func (p *parser) readTimeIntervals(n *yaml.Node, what string) {
	defer func() { p.Context = "" }()
	for i, item := range p.Items(n, what) {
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
		if _, exists := p.result.TimeIntervals[name]; exists {
			p.Errorf(found["name"], "the name is used twice")
			continue
		}
		list := []timeinterval.TimeInterval{}
		for _, n := range p.Items(intervals, "time_intervals") {
			var (
				interval timeinterval.TimeInterval
				times    *yaml.Node
			)
			p.Fields(n, "time_intervals", map[string]any{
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
		if p.result.TimeIntervals == nil {
			p.result.TimeIntervals = map[string][]timeinterval.TimeInterval{}
		}
		p.result.TimeIntervals[name] = list
	}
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
