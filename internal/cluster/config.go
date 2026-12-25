package cluster

import (
	"errors"
	"net/url"
	"os"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/bealerted/bealerted/internal/document"
	"github.com/bealerted/bealerted/internal/httpclient"
)

// Config has the settings about the other instances.
type Config struct {
	Peers     []*url.URL
	TokenFile string
	// PeerTimeout is zero to use the default value.
	PeerTimeout time.Duration
	TLS         httpclient.TLS
}

// Parse reads the section cluster. The function path gives the place of a file, and example is the
// address of an instance, for the errors.
func Parse(p *document.Parser, n *yaml.Node, path func(string) string, example string) Config {
	var c Config
	if document.IsNull(document.Resolve(n)) {
		return c
	}
	var (
		peers, tls *yaml.Node
		timeout    document.Duration
	)
	found := p.Fields(n, "cluster", map[string]any{"peers": &peers, "token_file": &c.TokenFile, "peer_timeout": &timeout, "tls": &tls})
	for _, item := range p.Items(peers, "peers") {
		var text string
		if err := item.Decode(&text); err != nil {
			p.FieldError(item, "peers", err)
			continue
		}
		u, err := httpclient.BaseAddress(text)
		if err != nil {
			// The address is not shown: it may hold a password.
			p.Errorf(item, "invalid address in peers, want an address such as %s", example)
			continue
		}
		c.Peers = append(c.Peers, u)
	}
	c.TokenFile, c.PeerTimeout = path(c.TokenFile), time.Duration(timeout)
	if found["peer_timeout"] != nil && c.PeerTimeout < time.Second {
		p.Errorf(found["peer_timeout"], "peer_timeout must be at least 1s")
	}
	if !document.IsNull(document.Resolve(tls)) {
		p.Fields(tls, "tls", map[string]any{"ca_file": &c.TLS.CAFile, "cert_file": &c.TLS.CertFile, "key_file": &c.TLS.KeyFile})
		if (c.TLS.CertFile == "") != (c.TLS.KeyFile == "") {
			p.Errorf(tls, "cert_file and key_file must be set together")
		}
		c.TLS.CAFile, c.TLS.CertFile, c.TLS.KeyFile = path(c.TLS.CAFile), path(c.TLS.CertFile), path(c.TLS.KeyFile)
	}
	if len(document.Resolve(n).Content) > 0 && document.IsNull(document.Resolve(peers)) {
		p.Errorf(n, "peers is required in cluster")
	}
	return c
}

// PeerToken reads the secret of the cluster. It is empty if there is no file.
func (c Config) PeerToken() (string, error) {
	if c.TokenFile == "" {
		return "", nil
	}
	data, err := os.ReadFile(c.TokenFile)
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", errors.New(c.TokenFile + " is empty, it must have the token of the cluster")
	}
	return token, nil
}
