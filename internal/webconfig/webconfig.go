// Package webconfig protects the HTTP server with TLS and passwords. Its file has the
// format of Prometheus, Alertmanager and their exporters, where the option is
// --web.config.file.
package webconfig

import (
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"hash"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.yaml.in/yaml/v3"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/time/rate"

	"github.com/bealerted/bealerted/internal/document"
)

// checkInterval is how often the files are read again, if there are requests.
const checkInterval = time.Second

// Web protects an HTTP server. It follows the changes of its files: certificates can be
// renewed, and passwords changed, without a restart.
type Web struct {
	path string
	// section is the part of the file to read, or empty if the whole file is about this.
	section string
	log     *slog.Logger
	current atomic.Pointer[settings]
	// hashing limits the passwords checked at the same time, as this is slow on purpose.
	hashing chan struct{}

	// mu protects what follows.
	mu      sync.Mutex
	checked time.Time
	// seen is the content of the files at the last check, valid or not.
	seen [sha256.Size]byte
}

// protection is what cannot be turned on or off without a restart. So a file that is read
// while it is written never opens the access.
type protection struct{ tls, clients, passwords bool }

// settings is the content of the files. It does not change, except the known passwords.
type settings struct {
	protection
	tls     *tls.Config
	headers map[string]string
	limiter *rate.Limiter
	// users has the hash of the password of each user.
	users map[string]string
	// known has the last valid password of each user, not to compute its hash each time.
	known sync.Map
}

// Load reads the file, and the certificates that it names.
func Load(path string, log *slog.Logger) (*Web, error) { return LoadSection(path, "", log) }

// LoadFor reads the settings of a configuration: those of a file, or the ones that its section
// web has itself. It returns nil if nothing protects the API.
func LoadFor(configFile, webFile string, inline bool, log *slog.Logger) (*Web, error) {
	switch {
	case webFile != "":
		return Load(webFile, log)
	case inline:
		return LoadSection(configFile, "web", log)
	}
	return nil, nil //nolint:nilnil // A nil Web protects nothing.
}

// LoadSection is like Load for a file where the settings are in a section, next to others.
func LoadSection(path, section string, log *slog.Logger) (*Web, error) {
	w := &Web{path: path, section: section, log: log, hashing: make(chan struct{}, 1), checked: time.Now()}
	s, seen, err := load(path, section)
	if err != nil {
		return nil, err
	}
	w.seen = seen
	w.current.Store(s)
	return w, nil
}

// TLS tells whether the server uses HTTPS.
func (w *Web) TLS() bool { return w != nil && w.current.Load().protection.tls }

// Users returns the number of users that have a password. Without any, none is asked.
func (w *Web) Users() int {
	if w == nil {
		return 0
	}
	return len(w.current.Load().users)
}

// ClientCertificates tells whether the clients need a certificate.
func (w *Web) ClientCertificates() bool { return w != nil && w.current.Load().clients }

// Reload reads the files now. If they are invalid, the previous settings remain.
func (w *Web) Reload() error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err := w.read()
	return err
}

// settings returns the current settings, after a look at the files if the last one is old.
func (w *Web) settings() *settings {
	if w.mu.TryLock() { // Otherwise another request does it.
		if time.Since(w.checked) >= checkInterval {
			if changed, err := w.read(); changed && err != nil {
				w.log.Error("invalid web configuration, the previous one remains", "error", err)
			}
		}
		w.mu.Unlock()
	}
	return w.current.Load()
}

// read tells whether the files changed since the last time.
func (w *Web) read() (changed bool, err error) {
	next, seen, err := load(w.path, w.section)
	w.checked = time.Now()
	changed = seen != w.seen
	w.seen = seen
	previous := w.current.Load()
	if err == nil && next.protection != previous.protection {
		err = fmt.Errorf("%s: a restart is needed to start or stop using TLS, client certificates or passwords", w.path)
	}
	if err != nil || !changed {
		return changed, err
	}
	if a, b := previous.limiter, next.limiter; a != nil && b != nil && a.Limit() == b.Limit() && a.Burst() == b.Burst() {
		next.limiter = a
	}
	w.current.Store(next)
	w.log.Info("web configuration changed", "file", w.path)
	return true, nil
}

// TLSConfig returns the TLS settings of the server, or nil without TLS.
func (w *Web) TLSConfig() *tls.Config {
	if !w.TLS() {
		return nil
	}
	return &tls.Config{
		MinVersion:         tls.VersionTLS12, // The settings below replace it.
		GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) { return w.settings().tls, nil },
	}
}

// Handler adds the headers of the configuration to the answers, limits the requests and
// asks for a password. Open tells which requests need no password, nor are limited.
func (w *Web) Handler(next http.Handler, open func(*http.Request) bool) http.Handler {
	if w == nil {
		return next
	}
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		s := w.settings()
		for name, value := range s.headers {
			rw.Header().Set(name, value)
		}
		switch {
		case open(r):
		case s.limiter != nil && !s.limiter.Allow():
			http.Error(rw, "too many requests", http.StatusTooManyRequests)
			return
		case len(s.users) > 0 && !w.allowed(s, r):
			rw.Header().Set("WWW-Authenticate", `Basic realm="bealerted", charset="UTF-8"`)
			http.Error(rw, "a valid user name and password are required", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(rw, r)
	})
}

func (w *Web) allowed(s *settings, r *http.Request) bool {
	user, password, ok := r.BasicAuth()
	if !ok {
		return false
	}
	hashed, exists := s.users[user]
	if !exists {
		// It takes the same time as for a user that exists, not to tell which ones do.
		hashed = s.users[slices.Min(slices.Collect(maps.Keys(s.users)))]
	} else if known, ok := s.known.Load(user); ok && subtle.ConstantTimeCompare([]byte(known.(string)), []byte(password)) == 1 {
		return true
	}
	select {
	case w.hashing <- struct{}{}:
		defer func() { <-w.hashing }()
	case <-r.Context().Done():
		return false
	}
	if bcrypt.CompareHashAndPassword([]byte(hashed), []byte(password)) != nil || !exists {
		return false
	}
	s.known.Store(user, password)
	return true
}

func requiredByHTTP2(cipher uint16) bool {
	return cipher == tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256 || cipher == tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256
}

// tlsFields is tls_server_config.
type tlsFields struct {
	Cert         string   `yaml:"cert"`
	CertFile     string   `yaml:"cert_file"`
	Key          string   `yaml:"key"`
	KeyFile      string   `yaml:"key_file"`
	ClientCA     string   `yaml:"client_ca"`
	ClientCAFile string   `yaml:"client_ca_file"`
	ClientAuth   string   `yaml:"client_auth_type"`
	ClientSANs   []string `yaml:"client_allowed_sans"`
	MinVersion   string   `yaml:"min_version"`
	MaxVersion   string   `yaml:"max_version"`
	Ciphers      []string `yaml:"cipher_suites"`
	Curves       []string `yaml:"curve_preferences"`
	// Ignored, as by Prometheus: Go chooses the cipher.
	PreferServer bool `yaml:"prefer_server_cipher_suites"`
}

type parser struct {
	*document.Parser
	directory string
	// read is the content of all the files.
	read hash.Hash
}

// load also returns a hash of what it read, even if it is invalid.
func load(path, section string) (*settings, [sha256.Size]byte, error) {
	p := &parser{Parser: document.NewParser(path), directory: filepath.Dir(path), read: sha256.New()}
	s := &settings{}
	read := p.file
	if section != "" {
		read = os.ReadFile // Only the section matters, see below.
	}
	data, err := read(path)
	if err == nil {
		documents := 0
		p.Read(data, func(root *yaml.Node) {
			if documents++; documents > 1 {
				p.Errorf(root, "the web configuration must be a single YAML document")
				return
			}
			if section != "" {
				if root = document.Resolve(document.Children(root)[section]); document.IsNull(root) {
					return
				}
				content, err := yaml.Marshal(root)
				_, _ = fmt.Fprintf(p.read, "%v\n%s", err, content)
			}
			p.settings(root, s, section != "")
		})
		err = p.Err()
	}
	if section != "" && err != nil {
		_, _ = fmt.Fprintf(p.read, "%v", err)
	}
	return s, [sha256.Size]byte(p.read.Sum(nil)), err
}

func (p *parser) file(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	_, _ = fmt.Fprintf(p.read, "%q %d %v\n%s", path, len(data), err, data)
	return data, err
}

// settings reads the settings. In a section, there may be others, which are already checked.
func (p *parser) settings(root *yaml.Node, s *settings, section bool) {
	var tlsNode, httpNode, limitNode, other *yaml.Node
	targets := map[string]any{
		"tls_server_config": &tlsNode, "http_server_config": &httpNode, "rate_limit": &limitNode, "basic_auth_users": &s.users,
	}
	if section {
		for _, name := range []string{"allowed_hosts", "listen", "socket", "socket_mode", "config_file"} {
			targets[name] = &other
		}
	}
	found := p.Fields(root, "the web configuration", targets)
	http2 := true
	if !document.IsNull(httpNode) {
		nodes := p.Fields(httpNode, "http_server_config", map[string]any{"http2": &http2, "headers": &s.headers})
		p.headers(nodes["headers"], s.headers)
	}
	if !document.IsNull(tlsNode) {
		p.tls(tlsNode, s)
	}
	if s.tls != nil {
		if s.tls.NextProtos = []string{"http/1.1"}; http2 {
			s.tls.NextProtos = []string{"h2", "http/1.1"}
			if c := s.tls; c.CipherSuites != nil && c.MinVersion < tls.VersionTLS13 && !slices.ContainsFunc(c.CipherSuites, requiredByHTTP2) {
				p.Errorf(tlsNode, "cipher_suites needs TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256 or TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256 for HTTP/2, or set http2 to false")
			}
		}
	}
	if !document.IsNull(limitNode) {
		var interval document.Duration
		burst := 0
		p.Fields(limitNode, "rate_limit", map[string]any{"interval": &interval, "burst": &burst})
		switch {
		case interval < 0:
			p.Errorf(limitNode, "interval must not be negative")
		case interval > 0 && burst < 1:
			p.Errorf(limitNode, "burst must be at least 1, or every request would be refused")
		case interval > 0:
			s.limiter = rate.NewLimiter(rate.Every(time.Duration(interval)), burst)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(s.users)) {
		if name == "" || strings.Contains(name, ":") {
			p.Errorf(found["basic_auth_users"], "invalid user name %q: it must not be empty nor contain a colon", name)
		}
		if _, err := bcrypt.Cost([]byte(s.users[name])); err != nil {
			p.Errorf(found["basic_auth_users"], "the password of the user %q must be a bcrypt hash", name)
		}
	}
	s.passwords = len(s.users) > 0
}

// allowedHeaders are the headers of the format, with their possible values if limited.
var allowedHeaders = map[string][]string{
	"Strict-Transport-Security": nil,
	"X-Content-Type-Options":    {"nosniff"},
	"X-Frame-Options":           {"deny", "sameorigin"},
	"X-XSS-Protection":          nil,
	"Content-Security-Policy":   nil,
}

func (p *parser) headers(n *yaml.Node, headers map[string]string) {
	for _, name := range slices.Sorted(maps.Keys(headers)) {
		values, ok := allowedHeaders[name]
		switch {
		case !ok:
			p.Errorf(n, "the header %q cannot be set, only: %s", name, strings.Join(slices.Sorted(maps.Keys(allowedHeaders)), ", "))
		case values != nil && !slices.Contains(values, headers[name]):
			p.Errorf(n, "invalid value for the header %s, want %s", name, strings.Join(values, " or "))
		}
	}
}

var (
	versions = map[string]uint16{"TLS10": tls.VersionTLS10, "TLS11": tls.VersionTLS11, "TLS12": tls.VersionTLS12, "TLS13": tls.VersionTLS13}
	curves   = map[string]tls.CurveID{"CurveP256": tls.CurveP256, "CurveP384": tls.CurveP384, "CurveP521": tls.CurveP521, "X25519": tls.X25519}
	policies = map[string]tls.ClientAuthType{
		"":                           tls.NoClientCert,
		"NoClientCert":               tls.NoClientCert,
		"RequestClientCert":          tls.RequestClientCert,
		"RequireClientCert":          tls.RequireAnyClientCert, // The old name.
		"RequireAnyClientCert":       tls.RequireAnyClientCert,
		"VerifyClientCertIfGiven":    tls.VerifyClientCertIfGiven,
		"RequireAndVerifyClientCert": tls.RequireAndVerifyClientCert,
	}
)

func (p *parser) tls(n *yaml.Node, s *settings) {
	f := tlsFields{MinVersion: "TLS12", MaxVersion: "TLS13"}
	before := p.Count()
	nodes := p.Struct(n, "tls_server_config", &f, nil)
	at := func(name string) *yaml.Node {
		if nodes[name] != nil {
			return nodes[name]
		}
		return n
	}
	c := &tls.Config{MinVersion: versions[f.MinVersion], MaxVersion: versions[f.MaxVersion]}
	for name, version := range map[string]uint16{"min_version": c.MinVersion, "max_version": c.MaxVersion} {
		if version == 0 {
			p.Errorf(at(name), "unknown %s, want TLS10, TLS11, TLS12 or TLS13", name)
		}
	}
	if c.MaxVersion != 0 && c.MinVersion > c.MaxVersion {
		p.Errorf(at("min_version"), "min_version is higher than max_version")
	}
	for _, name := range f.Ciphers {
		i := slices.IndexFunc(tls.CipherSuites(), func(c *tls.CipherSuite) bool { return c.Name == name })
		if i < 0 {
			p.Errorf(at("cipher_suites"), "unknown or insecure cipher %q", name)
			continue
		}
		c.CipherSuites = append(c.CipherSuites, tls.CipherSuites()[i].ID)
	}
	for _, name := range f.Curves {
		if curves[name] == 0 {
			p.Errorf(at("curve_preferences"), "unknown curve %q, want %s", name, strings.Join(slices.Sorted(maps.Keys(curves)), ", "))
		}
		c.CurvePreferences = append(c.CurvePreferences, curves[name])
	}

	cert := p.content(at("cert_file"), "cert_file", f.CertFile, f.Cert)
	key := p.content(at("key_file"), "key_file", f.KeyFile, f.Key)
	ca := p.content(at("client_ca_file"), "client_ca_file", f.ClientCAFile, f.ClientCA)
	if p.Count() == before {
		switch {
		case cert == nil:
			p.Errorf(n, "tls_server_config needs cert_file")
		case key == nil:
			p.Errorf(n, "tls_server_config needs key_file")
		default:
			pair, err := tls.X509KeyPair(cert, key)
			if err != nil {
				p.Errorf(at("cert_file"), "invalid certificate or key: %w", err)
			}
			c.Certificates = []tls.Certificate{pair}
		}
	}

	policy, ok := policies[f.ClientAuth]
	c.ClientAuth = policy
	switch {
	case !ok:
		p.Errorf(at("client_auth_type"), "unknown client_auth_type %q", f.ClientAuth)
	case ca != nil:
		if policy == tls.NoClientCert {
			p.Errorf(at("client_ca_file"), "client_ca_file needs client_auth_type, such as RequireAndVerifyClientCert")
		}
		c.ClientCAs = x509.NewCertPool()
		if !c.ClientCAs.AppendCertsFromPEM(ca) {
			p.Errorf(at("client_ca_file"), "no certificate found in client_ca_file")
		}
	case policy == tls.RequireAndVerifyClientCert && len(f.ClientSANs) == 0 && p.Count() == before:
		p.Errorf(at("client_auth_type"), "%s needs client_ca_file, or any certificate of a public authority would be accepted", f.ClientAuth)
	}
	if nodes["client_allowed_sans"] != nil {
		if policy == tls.NoClientCert {
			p.Errorf(at("client_allowed_sans"), "client_allowed_sans needs client_auth_type, such as RequireAndVerifyClientCert")
		}
		c.VerifyConnection = func(state tls.ConnectionState) error { return allowedClient(state, f.ClientSANs) }
	}
	// A client that is no longer allowed must not resume an old session.
	c.SessionTicketsDisabled = policy != tls.NoClientCert
	s.tls, s.protection.tls = c, true
	s.clients = policy == tls.RequireAnyClientCert || policy == tls.RequireAndVerifyClientCert
}

// content returns nil if there is neither a file nor a text.
func (p *parser) content(n *yaml.Node, name, file, text string) []byte {
	switch {
	case file != "":
		if !filepath.IsAbs(file) {
			file = filepath.Join(p.directory, file)
		}
		data, err := p.file(file)
		if err != nil {
			p.Errorf(n, "invalid %s: %w", name, err)
		}
		return data
	case text != "":
		return []byte(text)
	}
	return nil
}

func allowedClient(state tls.ConnectionState, allowed []string) error {
	if len(state.PeerCertificates) == 0 {
		return nil // The policy accepted it.
	}
	cert := state.PeerCertificates[0]
	names := slices.Concat(cert.DNSNames, cert.EmailAddresses)
	for _, ip := range cert.IPAddresses {
		names = append(names, ip.String())
	}
	for _, uri := range cert.URIs {
		names = append(names, uri.String())
	}
	if slices.ContainsFunc(names, func(name string) bool { return slices.Contains(allowed, name) }) {
		return nil
	}
	return errors.New("the names of the client certificate are not in client_allowed_sans")
}
