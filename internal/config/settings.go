package config

import (
	"errors"
	"io/fs"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/bealerted/bealerted/internal/document"
	"github.com/bealerted/bealerted/internal/httpclient"
)

// Settings are what the options of the command line also set. An option wins over the
// configuration. A nil pointer means that the default value is used.
type Settings struct {
	// Listen is the address of the API. It is empty to disable it.
	Listen *string
	// Socket is the path of a Unix socket for the API, in addition to Listen.
	Socket string
	// SocketMode has the permissions of the socket. It is zero to use the default value.
	SocketMode fs.FileMode
	// AllowedHosts are the names, in lower case, that a request may use to reach the API. Without
	// any, all of them are accepted.
	AllowedHosts []string
	// WebFile is the file that protects the API. WebInline tells that the configuration itself
	// has these settings.
	WebFile   string
	WebInline bool
	// StoragePath is the directory of the state. It is empty to keep it in memory.
	StoragePath       *string
	HistoryRetention  *time.Duration
	NotifierRetention *time.Duration
	Cluster           Cluster
	LogNotifications  bool
}

// Cluster has the settings about the other instances.
type Cluster struct {
	Peers     []*url.URL
	TokenFile string
	// PeerTimeout is zero to use the default value.
	PeerTimeout time.Duration
	TLS         httpclient.TLS
}

// WebFields are the settings of the section web that protect the API, in the format of the
// --web.config.file of Prometheus.
var WebFields = []string{"tls_server_config", "http_server_config", "rate_limit", "basic_auth_users"}

// RulePatterns returns the patterns of the rule files. Those of the command line, if any, are
// used instead of the configuration, which may be nil.
func (c *Config) RulePatterns(commandLine []string) []string {
	if len(commandLine) > 0 || c == nil {
		return commandLine
	}
	return c.RuleFiles
}

// TemplatePatterns is like RulePatterns for the template files of the rules.
func (c *Config) TemplatePatterns(commandLine []string) []string {
	if len(commandLine) > 0 || c == nil {
		return commandLine
	}
	return c.RuleTemplates
}

// Changed returns the names of the settings that differ. They need a restart. A nil
// configuration has none.
func (c *Config) Changed(next *Config) []string {
	values := func(c *Config) map[string]any {
		if c == nil {
			c = &Config{}
		}
		s := c.Settings
		return map[string]any{
			"web.listen": s.Listen, "web.socket": s.Socket, "web.socket_mode": s.SocketMode, "web.config_file": s.WebFile, "web": s.WebInline,
			"storage.path": s.StoragePath, "storage.history_retention": s.HistoryRetention, "storage.notifier_retention": s.NotifierRetention,
			"cluster": s.Cluster, "log_notifications": s.LogNotifications,
		}
	}
	var changed []string
	before, after := values(c), values(next)
	for _, name := range slices.Sorted(maps.Keys(before)) {
		if !reflect.DeepEqual(before[name], after[name]) {
			changed = append(changed, name)
		}
	}
	return changed
}

// path returns a path that starts from the directory of the configuration, like in Prometheus.
func (p *parser) path(text string) string {
	if text == "" || filepath.IsAbs(text) {
		return text
	}
	return filepath.Join(p.directory, text)
}

func (p *parser) paths(n *yaml.Node, what string) []string {
	var list []string
	for _, item := range p.Items(n, what) {
		var text string
		if err := item.Decode(&text); err != nil {
			p.FieldError(item, what, err)
			continue
		}
		if text == "" {
			p.Errorf(item, "%s must not have an empty path", what)
			continue
		}
		list = append(list, p.path(text))
	}
	return list
}

var hostName = regexp.MustCompile(`^[0-9A-Za-z_-]+(\.[0-9A-Za-z_-]+)*\.?$`)

func (p *parser) web(n *yaml.Node) {
	if document.IsNull(document.Resolve(n)) {
		return
	}
	s := &p.result.Settings
	var mode string
	var hosts *yaml.Node
	targets := map[string]any{"allowed_hosts": &hosts, "listen": &s.Listen, "socket": &s.Socket, "socket_mode": &mode, "config_file": &s.WebFile}
	for _, name := range WebFields {
		targets[name] = new(*yaml.Node) // The package webconfig reads them.
	}
	found := p.Fields(n, "web", targets)
	for _, name := range WebFields {
		if document.IsNull(document.Resolve(found[name])) {
			continue
		}
		s.WebInline = true
		p.exclusive(found, "config_file", name)
	}
	for _, item := range p.Items(hosts, "allowed_hosts") {
		var host string
		if err := item.Decode(&host); err != nil {
			p.FieldError(item, "allowed_hosts", err)
			continue
		}
		if !hostName.MatchString(host) {
			p.Errorf(item, "invalid host %q in allowed_hosts, want a name such as alerts.example.com, without scheme or port", host)
			continue
		}
		s.AllowedHosts = append(s.AllowedHosts, strings.ToLower(strings.TrimSuffix(host, ".")))
	}
	s.WebFile, s.Socket = p.path(s.WebFile), p.path(s.Socket)
	if found["socket_mode"] != nil {
		value, err := strconv.ParseUint(mode, 8, 32)
		if err != nil || value == 0 || value > 0o777 {
			p.Errorf(found["socket_mode"], "invalid socket_mode, want permissions such as \"0660\"")
		}
		if s.SocketMode = fs.FileMode(value); s.Socket == "" {
			p.Errorf(found["socket_mode"], "socket_mode needs socket")
		}
	}
	if s.Listen != nil && *s.Listen == "" && s.Socket == "" && (s.WebInline || s.WebFile != "") {
		p.Errorf(found["listen"], "an empty listen disables the API: there is nothing to protect")
	}
}

func (p *parser) storage(n *yaml.Node) {
	if document.IsNull(document.Resolve(n)) {
		return
	}
	var history, notifier *document.Duration
	s := &p.result.Settings
	found := p.Fields(n, "storage", map[string]any{"path": &s.StoragePath, "history_retention": &history, "notifier_retention": &notifier})
	for name, field := range map[string]struct {
		value  *document.Duration
		target **time.Duration
	}{"history_retention": {history, &s.HistoryRetention}, "notifier_retention": {notifier, &s.NotifierRetention}} {
		if field.value != nil {
			p.NotNegative(found[name], name, *field.value < 0)
			value := time.Duration(*field.value)
			*field.target = &value
		}
	}
}

func (p *parser) cluster(n *yaml.Node) {
	if document.IsNull(document.Resolve(n)) {
		return
	}
	var (
		peers, tls *yaml.Node
		timeout    document.Duration
	)
	c := &p.result.Settings.Cluster
	found := p.Fields(n, "cluster", map[string]any{"peers": &peers, "token_file": &c.TokenFile, "peer_timeout": &timeout, "tls": &tls})
	for _, item := range p.Items(peers, "peers") {
		var text string
		if err := item.Decode(&text); err != nil {
			p.FieldError(item, "peers", err)
			continue
		}
		u, err := BaseAddress(text)
		if err != nil {
			// The address is not shown: it may hold a password.
			p.Errorf(item, "invalid address in peers, want an address such as http://bealerted-2:8880")
			continue
		}
		c.Peers = append(c.Peers, u)
	}
	c.TokenFile, c.PeerTimeout = p.path(c.TokenFile), time.Duration(timeout)
	if found["peer_timeout"] != nil && c.PeerTimeout < time.Second {
		p.Errorf(found["peer_timeout"], "peer_timeout must be at least 1s")
	}
	if !document.IsNull(document.Resolve(tls)) {
		p.Fields(tls, "tls", map[string]any{"ca_file": &c.TLS.CAFile, "cert_file": &c.TLS.CertFile, "key_file": &c.TLS.KeyFile})
		if (c.TLS.CertFile == "") != (c.TLS.KeyFile == "") {
			p.Errorf(tls, "cert_file and key_file must be set together")
		}
		c.TLS.CAFile, c.TLS.CertFile, c.TLS.KeyFile = p.path(c.TLS.CAFile), p.path(c.TLS.CertFile), p.path(c.TLS.KeyFile)
	}
	if len(document.Resolve(n).Content) > 0 && document.IsNull(document.Resolve(peers)) {
		p.Errorf(n, "peers is required in cluster")
	}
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

// PeerToken reads the secret of the cluster. It is empty if there is no file.
func (c Cluster) PeerToken() (string, error) {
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

// The defaults that several programs need.
const (
	DefaultListen           = "localhost:8880"
	DefaultHistoryRetention = 90 * 24 * time.Hour
)

// ErrLoggingCluster is the error of a cluster that only logs its notifications.
var ErrLoggingCluster = errors.New("a cluster cannot be used with --log-notifications: the other instances would believe that the notifications are sent")

// ExternalAddress returns the address of bealerted for the people. By default, it is the
// name of the machine with the port of the API, like in Alertmanager.
func ExternalAddress(text, listen string) (*url.URL, error) {
	if text != "" {
		u, err := BaseAddress(text)
		if err != nil {
			return nil, errors.New("invalid --external-url, want an address such as https://alerts.example.com/path")
		}
		return u, nil
	}
	host, err := os.Hostname()
	if err != nil {
		host = "localhost"
	}
	if _, port, err := net.SplitHostPort(listen); err == nil && port != "" {
		host = net.JoinHostPort(host, port)
	}
	return &url.URL{Scheme: "http", Host: host}, nil
}
