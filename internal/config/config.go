// Package config loads the configuration of bealerted.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/bealerted/bealerted/internal/datasource"
	"github.com/bealerted/bealerted/internal/document"
	"github.com/bealerted/bealerted/internal/query"
	"github.com/bealerted/bealerted/internal/rules"
	"github.com/bealerted/bealerted/internal/template"
)

// Config is the configuration of bealerted.
type Config struct {
	// EvaluationInterval is the interval of the groups that do not set one.
	EvaluationInterval time.Duration
	// External describes this instance to the templates.
	External template.External
	// Datasources has at least one element. Names are unique.
	Datasources []datasource.Config
}

// Load reads a configuration file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(path, data)
}

// Parse reads a configuration. The name is only used in errors. It replaces
// %{NAME} with the value of the environment variable NAME, if it exists.
//
// It reports every problem at once, as *document.Error values joined in a
// single error. Errors never show secrets.
func Parse(name string, data []byte) (*Config, error) {
	p := &parser{Parser: document.NewParser(name)}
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
		p.Errorf(nil, "%w", errNoDatasource)
	}
	if err := p.Err(); err != nil {
		return nil, err
	}
	return &p.result, nil
}

var errNoDatasource = errors.New("datasources must have at least one data source")

// Resolve chooses the data source of a rule group. It is a rules.Resolver.
//
// A group that names its data source gets that one. Otherwise its type selects
// logs or metrics, metrics being the default as in vmalert, and exactly one data
// source must match. A single data source is used by the groups without a type,
// whatever it is.
func (c *Config) Resolve(name, groupType string) (string, query.Language, error) {
	if groupType != "" && groupType != rules.TypeMetrics && groupType != rules.TypeLogs {
		return name, "", rules.UnknownType(groupType)
	}
	if name != "" {
		for _, d := range c.Datasources {
			if d.Name != name {
				continue
			}
			if groupType != "" && (groupType == rules.TypeLogs) != d.Type.Logs() {
				return name, "", fmt.Errorf("a group of type %s cannot use the data source %q, of type %s", groupType, name, d.Type)
			}
			return name, d.Type.Language(), nil
		}
		return name, "", fmt.Errorf("unknown data source %q", name)
	}

	var candidates []datasource.Config
	for _, d := range c.Datasources {
		if d.Type.Logs() == (groupType == rules.TypeLogs) {
			candidates = append(candidates, d)
		}
	}
	if groupType == "" && len(c.Datasources) == 1 {
		candidates = c.Datasources
	}
	switch len(candidates) {
	case 1:
		return candidates[0].Name, candidates[0].Type.Language(), nil
	case 0:
		return "", "", errors.New("no data source of the configuration matches this group")
	}
	names := make([]string, len(candidates))
	for i, d := range candidates {
		names[i] = d.Name
	}
	return "", "", fmt.Errorf("several data sources match this group, set datasource to one of: %s", strings.Join(names, ", "))
}

type parser struct {
	*document.Parser
	result Config
}

func (p *parser) config(root *yaml.Node) {
	var (
		sources, externalLabels *yaml.Node
		externalURL             string
	)
	interval := document.Duration(defaultInterval)
	before := p.Count()
	found := p.Fields(root, "configuration", map[string]any{
		"evaluation_interval": &interval,
		"external_url":        &externalURL,
		"external_labels":     &externalLabels,
		"datasources":         &sources,
	})
	if interval <= 0 {
		p.Errorf(found["evaluation_interval"], "evaluation_interval must be positive")
	}
	p.result.EvaluationInterval = time.Duration(interval)
	p.result.External = template.External{Labels: p.Names(externalLabels, "label", nil)}
	if externalURL != "" {
		u, err := url.Parse(strings.TrimRight(externalURL, "/"))
		if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			p.Errorf(found["external_url"], "invalid external_url, want an address such as https://alerts.example.com/path")
		} else {
			p.result.External.URL, p.result.External.Path = u.String(), u.Path
		}
	}
	items := p.Items(sources, "datasources")
	if len(items) == 0 && p.Count() == before {
		p.Errorf(root, "%w", errNoDatasource)
	}
	names := map[string]bool{}
	for _, n := range items {
		d := p.datasource(n)
		if d.Name != "" && names[d.Name] {
			p.Errorf(n, "data source %q is defined twice", d.Name)
		}
		names[d.Name] = true
		p.result.Datasources = append(p.result.Datasources, d)
	}
}

const (
	defaultInterval = time.Minute
	defaultTimeout  = 30 * time.Second
)

func (p *parser) datasource(n *yaml.Node) datasource.Config {
	var (
		d                       datasource.Config
		kind, address           string
		timeout                 = document.Duration(defaultTimeout)
		headers, basicAuth, tls *yaml.Node
	)
	defer func() { p.Context = "" }()
	if name := p.Peek(n, "name"); name != "" {
		p.Context = fmt.Sprintf("data source %q", name)
	}
	found := p.Fields(n, "data source", map[string]any{
		"name":              &d.Name,
		"type":              &kind,
		"url":               &address,
		"timeout":           &timeout,
		"headers":           &headers,
		"basic_auth":        &basicAuth,
		"bearer_token":      &d.BearerToken,
		"bearer_token_file": &d.BearerTokenFile,
		"tls":               &tls,
	})
	if m := document.Resolve(n); m == nil || m.Kind != yaml.MappingNode {
		return d
	}
	p.required(n, found, "name", d.Name)
	if p.required(n, found, "type", kind) {
		d.Type = datasource.Type(kind)
		if d.Type.Language() == "" {
			p.Errorf(found["type"], "unknown type %q, want %s, %s or %s", kind,
				datasource.VictoriaMetrics, datasource.VictoriaLogs, datasource.Prometheus)
		}
	}
	if p.required(n, found, "url", address) {
		u, err := url.Parse(address)
		switch {
		// Do not show the URL nor the error: they may hold a password.
		case err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "":
			p.Errorf(found["url"], "invalid url, want http://host:port or https://host:port")
		case u.User != nil:
			p.Errorf(found["url"], "the url must not hold credentials, use basic_auth")
		case u.Fragment != "":
			p.Errorf(found["url"], "the url must not have a fragment (#)")
		default:
			d.URL = u
		}
	}
	if timeout <= 0 {
		p.Errorf(found["timeout"], "timeout must be positive")
	}
	d.Timeout = time.Duration(timeout)
	d.Headers = p.Headers(headers, "headers")

	if !document.IsNull(basicAuth) {
		auth := p.Fields(basicAuth, "basic_auth", map[string]any{
			"username":      &d.Username,
			"password":      &d.Password,
			"password_file": &d.PasswordFile,
		})
		p.required(basicAuth, auth, "username", d.Username)
		p.exclusive(auth, "password", "password_file")
		p.exclusive(found, "basic_auth", "bearer_token")
		p.exclusive(found, "basic_auth", "bearer_token_file")
	}
	p.exclusive(found, "bearer_token", "bearer_token_file")
	if !document.IsNull(tls) {
		if d.URL != nil && d.URL.Scheme != "https" {
			p.Errorf(tls, "tls requires an https url")
		}
		fields := p.Fields(tls, "tls", map[string]any{
			"ca_file":              &d.TLS.CAFile,
			"cert_file":            &d.TLS.CertFile,
			"key_file":             &d.TLS.KeyFile,
			"server_name":          &d.TLS.ServerName,
			"insecure_skip_verify": &d.TLS.InsecureSkipVerify,
		})
		if (fields["cert_file"] == nil) != (fields["key_file"] == nil) {
			p.Errorf(tls, "cert_file and key_file must be set together")
		}
	}
	return d
}

// required reports a field that is missing or empty. It returns false if the
// value cannot be used, an invalid one being already reported.
func (p *parser) required(parent *yaml.Node, found map[string]*yaml.Node, name, value string) bool {
	n := document.Resolve(found[name])
	switch {
	case document.IsNull(n):
		p.Errorf(document.Resolve(parent), "%s is required", name)
	case n.Kind == yaml.ScalarNode && n.Value == "":
		p.Errorf(n, "%s must not be empty", name)
	}
	return value != ""
}

func (p *parser) exclusive(found map[string]*yaml.Node, a, b string) {
	if !document.IsNull(found[a]) && !document.IsNull(found[b]) {
		p.Errorf(found[b], "%s cannot be used with %s", b, a)
	}
}
