package watch

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"time"

	"github.com/prometheus/alertmanager/pkg/labels"
	"go.yaml.in/yaml/v3"

	"github.com/bealerted/bealerted/internal/alertmanager"
	"github.com/bealerted/bealerted/internal/document"
	"github.com/bealerted/bealerted/internal/httpclient"
)

const (
	defaultRefresh = 15 * time.Second
	defaultTimeout = 10 * time.Second
)

// Config tells what to read. Every program that shows alerts has it in its configuration.
type Config struct {
	// Servers has at least one element. Names are unique.
	Servers []Server
	// Refresh is how often the alerts of each server are read.
	Refresh time.Duration
}

// Server is a bealerted, or an Alertmanager.
type Server struct {
	Name string
	// Addresses are those of the instances of a cluster: they have the same alerts.
	Addresses []*url.URL
	// External is the address of its interface for the people. It may be empty.
	External string
	// Connection has the settings common to the addresses.
	Connection httpclient.Config
}

// Settings are the fields of a configuration file that become a Config.
type Settings struct {
	servers *yaml.Node
	refresh document.Duration
}

// NewSettings returns the default settings.
func NewSettings() *Settings { return &Settings{refresh: document.Duration(defaultRefresh)} }

// Fields are the names of the settings, for document.Parser.Fields.
func (s *Settings) Fields() map[string]any {
	return map[string]any{"servers": &s.servers, "refresh_interval": &s.refresh}
}

// Read checks the settings, once the fields of root are read. Before is how many problems there
// were until then. Relative paths start from the directory.
func (s *Settings) Read(d *document.Parser, directory string, root *yaml.Node, found map[string]*yaml.Node, before int) Config {
	p := &parser{d, directory}
	c := Config{Refresh: time.Duration(s.refresh)}
	if c.Refresh < time.Second {
		p.Errorf(found["refresh_interval"], "refresh_interval must be at least 1s")
	}
	items := p.Items(s.servers, "servers")
	if len(items) == 0 && p.Count() == before {
		p.Errorf(root, "servers must have at least one server")
	}
	names := map[string]bool{}
	for _, item := range items {
		one := p.server(item)
		if one.Name != "" && names[one.Name] {
			p.Errorf(item, "server %q is defined twice", one.Name)
		}
		names[one.Name] = true
		c.Servers = append(c.Servers, one)
	}
	return c
}

// GroupBy reads the labels that make a card: the name of the alert by default.
func GroupBy(p *document.Parser, n *yaml.Node) []string {
	if document.IsNull(document.Resolve(n)) {
		return []string{"alertname"}
	}
	names := []string{}
	for _, item := range p.Items(n, "group_by") {
		var name string
		if err := item.Decode(&name); err != nil {
			p.FieldError(item, "group_by", err)
			continue
		}
		if name == "" || slices.Contains(names, name) {
			p.Errorf(item, "group_by must have different names of labels, not empty")
			continue
		}
		names = append(names, name)
	}
	return names
}

// Matchers reads a list of matchers, in the format of Alertmanager. All of them must match.
func Matchers(p *document.Parser, n *yaml.Node) labels.Matchers {
	var all labels.Matchers
	for _, item := range p.Items(n, "matchers") {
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
		all = append(all, list...)
	}
	return all
}

// Check creates the clients of the servers, to find what cannot work, such as a missing
// certificate.
func (c *Config) Check() error {
	var errs []error
	for _, server := range c.Servers {
		_, err := newSource(server)
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

type parser struct {
	*document.Parser
	directory string
}

func (p *parser) server(n *yaml.Node) Server {
	if name := p.Peek(n, "name"); name != "" {
		p.Context = fmt.Sprintf("server %q", name)
	}
	defer func() { p.Context = "" }()
	var (
		s                 Server
		address, external string
		addresses         *yaml.Node
	)
	settings := httpclient.NewSettings(&s.Connection, defaultTimeout)
	targets := map[string]any{"name": &s.Name, "url": &address, "urls": &addresses, "external_url": &external}
	maps.Copy(targets, settings.Fields())
	found := p.Fields(n, "server", targets)
	if m := document.Resolve(n); m == nil || m.Kind != yaml.MappingNode {
		return s
	}
	p.Required(n, found, "name", s.Name)
	p.Exclusive(found, "url", "urls")
	if document.IsNull(document.Resolve(addresses)) {
		s.Addresses = p.address(n, found, "url", address)
	}
	for _, item := range p.Items(addresses, "urls") {
		var text string
		if err := item.Decode(&text); err != nil {
			p.FieldError(item, "urls", err)
			continue
		}
		s.Addresses = append(s.Addresses, p.address(item, map[string]*yaml.Node{"urls": item}, "urls", text)...)
	}
	if list := document.Resolve(addresses); !document.IsNull(list) && list.Kind == yaml.SequenceNode && len(list.Content) == 0 {
		p.Errorf(list, "urls must have at least one address")
	}
	if external != "" {
		if u := httpclient.ParseAddress(p.Parser, n, found, "external_url", external); u != nil {
			s.External = u.String()
		}
	}
	// All of them use HTTPS, or the settings are for those that do.
	secure := slices.ContainsFunc(s.Addresses, func(u *url.URL) bool { return u.Scheme == "https" })
	if len(s.Addresses) > 0 {
		s.Connection.URL = s.Addresses[0]
	}
	settings.Check(p.Parser, found, secure)
	s.Connection.URL = nil
	for _, file := range []*string{
		&s.Connection.PasswordFile, &s.Connection.BearerTokenFile, &s.Connection.TLS.CAFile, &s.Connection.TLS.CertFile, &s.Connection.TLS.KeyFile,
	} {
		if *file != "" && !filepath.IsAbs(*file) {
			*file = filepath.Join(p.directory, *file)
		}
	}
	return s
}

// address reads the address of a server, which can also be a Unix socket.
func (p *parser) address(n *yaml.Node, found map[string]*yaml.Node, field, text string) []*url.URL {
	if u, err := url.Parse(text); err == nil && u.Scheme == "unix" {
		if u.Host != "" || u.Path == "" || u.RawQuery != "" || u.Fragment != "" {
			p.Errorf(found[field], "invalid %s, want the path of a Unix socket such as unix:///run/bealerted/bealerted.sock", field)
			return nil
		}
		return []*url.URL{u}
	}
	if u := httpclient.ParseAddress(p.Parser, n, found, field, text); u != nil {
		return []*url.URL{u}
	}
	return nil
}
