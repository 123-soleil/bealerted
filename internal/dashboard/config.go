package dashboard

import (
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/bealerted/bealerted/internal/document"
	"github.com/bealerted/bealerted/internal/httpclient"
	"github.com/bealerted/bealerted/internal/webconfig"
)

const (
	defaultListen  = "localhost:8881"
	defaultRefresh = 15 * time.Second
	defaultTimeout = 10 * time.Second
)

// Config is the configuration of ba-dashboard.
type Config struct {
	// Servers has at least one element. Names are unique.
	Servers []Server
	// Refresh is how often the alerts of each server are read.
	Refresh time.Duration
	// GroupBy has the labels that make a card, unless someone chooses others on the page.
	GroupBy []string
	// ReadOnly refuses to change the silences.
	ReadOnly bool
	Web      webconfig.Section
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

// Load reads a configuration file. It reports every problem at once. Errors never show secrets.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	p := &parser{Parser: document.NewParser(path), directory: filepath.Dir(path)}
	c := &Config{}
	documents := 0
	p.Read(data, func(root *yaml.Node) {
		if documents++; documents > 1 {
			p.Errorf(root, "the configuration must be a single YAML document")
			return
		}
		p.config(root, c)
	})
	if documents == 0 && p.Count() == 0 {
		p.Errorf(nil, "servers must have at least one server")
	}
	return c, p.Err()
}

type parser struct {
	*document.Parser
	directory string
}

func (p *parser) config(root *yaml.Node, c *Config) {
	var servers, groupBy, web *yaml.Node
	refresh := document.Duration(defaultRefresh)
	before := p.Count()
	found := p.Fields(root, "configuration", map[string]any{"servers": &servers, "refresh_interval": &refresh, "group_by": &groupBy, "read_only": &c.ReadOnly, "web": &web})
	c.Web = webconfig.ParseSection(p.Parser, p.directory, web)
	if c.Web.Listen == nil {
		listen := defaultListen
		c.Web.Listen = &listen
	} else if *c.Web.Listen == "" && c.Web.Socket == "" {
		p.Errorf(found["web"], "web needs listen or socket: without them, nobody can open the page")
	}
	if c.Refresh = time.Duration(refresh); c.Refresh < time.Second {
		p.Errorf(found["refresh_interval"], "refresh_interval must be at least 1s")
	}
	c.GroupBy = []string{"alertname"}
	if !document.IsNull(document.Resolve(groupBy)) {
		c.GroupBy = []string{}
	}
	for _, item := range p.Items(groupBy, "group_by") {
		var name string
		if err := item.Decode(&name); err != nil {
			p.FieldError(item, "group_by", err)
			continue
		}
		if name == "" || slices.Contains(c.GroupBy, name) {
			p.Errorf(item, "group_by must have different names of labels, not empty")
			continue
		}
		c.GroupBy = append(c.GroupBy, name)
	}
	items := p.Items(servers, "servers")
	if len(items) == 0 && p.Count() == before {
		p.Errorf(root, "servers must have at least one server")
	}
	names := map[string]bool{}
	for _, item := range items {
		s := p.server(item)
		if s.Name != "" && names[s.Name] {
			p.Errorf(item, "server %q is defined twice", s.Name)
		}
		names[s.Name] = true
		c.Servers = append(c.Servers, s)
	}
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
