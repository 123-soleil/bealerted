package httpclient

import (
	"errors"
	"maps"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/bealerted/bealerted/internal/document"
)

// ParseAddress reads a required URL. It returns nil if it is invalid.
func ParseAddress(p *document.Parser, n *yaml.Node, found map[string]*yaml.Node, field, address string) *url.URL {
	if !p.Required(n, found, field, address) {
		return nil
	}
	u, err := url.Parse(address)
	switch {
	// Do not show the URL nor the error: they may hold a password.
	case err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "":
		p.Errorf(found[field], "invalid %s, want http://host:port or https://host:port", field)
	case u.User != nil:
		p.Errorf(found[field], "the %s must not hold credentials, use basic_auth", field)
	case u.Fragment != "":
		p.Errorf(found[field], "the %s must not have a fragment (#)", field)
	default:
		return u
	}
	return nil
}

// BaseAddress reads the address of a server, with an optional path. Its errors do not show
// the address, which may hold a password.
func BaseAddress(text string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(text, "/"))
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("invalid address")
	}
	return u, nil
}

// Settings reads how to connect to a server, whatever its address.
type Settings struct {
	config                  *Config
	timeout                 document.Duration
	headers, basicAuth, tls *yaml.Node
}

// NewSettings returns the settings to read in a configuration.
func NewSettings(c *Config, timeout time.Duration) *Settings {
	return &Settings{config: c, timeout: document.Duration(timeout)}
}

// Fields returns the fields to read, as for document.Parser.Fields.
func (s *Settings) Fields() map[string]any {
	return map[string]any{
		"timeout":           &s.timeout,
		"headers":           &s.headers,
		"basic_auth":        &s.basicAuth,
		"bearer_token":      &s.config.BearerToken,
		"bearer_token_file": &s.config.BearerTokenFile,
		"tls":               &s.tls,
	}
}

// Check checks the settings once they are read. The addresses that a discovery finds
// may use https.
func (s *Settings) Check(p *document.Parser, found map[string]*yaml.Node, discovered bool) {
	c := s.config
	if s.timeout <= 0 {
		p.Errorf(found["timeout"], "timeout must be positive")
	}
	c.Timeout = time.Duration(s.timeout)
	c.Headers = p.Headers(s.headers, "headers")

	if !document.IsNull(s.basicAuth) {
		auth := p.Fields(s.basicAuth, "basic_auth", map[string]any{
			"username":      &c.Username,
			"password":      &c.Password,
			"password_file": &c.PasswordFile,
		})
		p.Required(s.basicAuth, auth, "username", c.Username)
		p.Exclusive(auth, "password", "password_file")
		p.Exclusive(found, "basic_auth", "bearer_token")
		p.Exclusive(found, "basic_auth", "bearer_token_file")
	}
	p.Exclusive(found, "bearer_token", "bearer_token_file")
	if !document.IsNull(s.tls) {
		if c.URL != nil && c.URL.Scheme != "https" && !discovered {
			p.Errorf(s.tls, "tls requires an https url")
		}
		c.TLS = ParseTLS(p, s.tls)
	}
}

// From makes the paths of the files start from a directory, unless they are absolute.
func (c *Config) From(directory string) {
	for _, file := range []*string{&c.PasswordFile, &c.BearerTokenFile, &c.TLS.CAFile, &c.TLS.CertFile, &c.TLS.KeyFile} {
		if *file != "" && !filepath.IsAbs(*file) {
			*file = filepath.Join(directory, *file)
		}
	}
}

// ParseTLS reads the certificates to use with a server.
func ParseTLS(p *document.Parser, n *yaml.Node) TLS {
	var t TLS
	if document.IsNull(document.Resolve(n)) {
		return t
	}
	fields := p.Fields(n, "tls", map[string]any{
		"ca_file":              &t.CAFile,
		"cert_file":            &t.CertFile,
		"key_file":             &t.KeyFile,
		"server_name":          &t.ServerName,
		"insecure_skip_verify": &t.InsecureSkipVerify,
	})
	if (fields["cert_file"] == nil) != (fields["key_file"] == nil) {
		p.Errorf(n, "cert_file and key_file must be set together")
	}
	return t
}

// Read reads the address of a server in the field url, how to connect to it, and other fields.
// Address is the default one, which may be empty: the caller then checks that url exists. Relative
// paths start from the directory.
func Read(p *document.Parser, directory string, n *yaml.Node, what string, c *Config, timeout time.Duration, address string, others map[string]any) map[string]*yaml.Node {
	settings := NewSettings(c, timeout)
	fields := map[string]any{"url": &address}
	maps.Copy(fields, settings.Fields())
	maps.Copy(fields, others)
	found := p.Fields(n, what, fields)
	if at := found["url"]; address != "" || at != nil {
		if at == nil { // A default value is not in the file.
			at = &yaml.Node{Kind: yaml.ScalarNode, Value: address}
		}
		c.URL = ParseAddress(p, n, map[string]*yaml.Node{"url": at}, "url", address)
	}
	settings.Check(p, found, false)
	c.From(directory)
	return found
}
