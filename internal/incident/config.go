package incident

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/bealerted/bealerted/internal/accounts"
	"github.com/bealerted/bealerted/internal/document"
	"github.com/bealerted/bealerted/internal/httpclient"
	"github.com/bealerted/bealerted/internal/program"
	"github.com/bealerted/bealerted/internal/watch"
	"github.com/bealerted/bealerted/internal/webconfig"
)

const (
	defaultListen = "localhost:8883"
	defaultPath   = "ba-incident.db"
	// maxDestination is the size of a column of the database.
	maxDestination = 100
)

// Config is the configuration of ba-incident.
type Config struct {
	watch.Config
	Database Database
	// Destinations are where the public messages can be sent. Their names are unique.
	Destinations []Destination
	// Statuses are the names of the statuses for the public. An empty one is not shown.
	Statuses map[string]string
	// Users can log in. It is nil without accounts.
	Users *accounts.Config
	Web   webconfig.Section
}

// Destination is a receiver of a bealerted.
type Destination struct {
	Name, Server, Receiver string
}

// Database is where the incidents are kept.
type Database struct {
	// Type is sqlite, mysql or postgresql.
	Type string
	// Path is the file of SQLite. The other fields are for the servers.
	Path string
	// Address is host:port.
	Address, Name, Username string
	Password, PasswordFile  string
	// Secure tells to use TLS.
	Secure bool
	TLS    httpclient.TLS
}

// Section implements program.Config.
func (c *Config) Section() webconfig.Section { return c.Web }

// Accounts implements program.Config.
func (c *Config) Accounts() *accounts.Config { return c.Users }

// Check implements program.Config.
func (c *Config) Check() error {
	_, _, err := c.Database.secrets()
	if err != nil {
		err = fmt.Errorf("database: %w", err)
	}
	return errors.Join(c.Config.Check(), err)
}

// Summary implements program.Config.
func (c *Config) Summary() string {
	return fmt.Sprintf("servers: %d, database: %s", len(c.Servers), c.Database.Type)
}

// Load reads a configuration file.
func Load(path string) (*Config, error) {
	c := &Config{}
	return c, program.ReadFile(path, func(p *document.Parser, directory string, root *yaml.Node) {
		var database, destinations, statuses, users, section *yaml.Node
		watched := watch.NewSettings()
		fields := map[string]any{"database": &database, "public_receivers": &destinations, "public_statuses": &statuses, "accounts": &users, "web": &section}
		maps.Copy(fields, watched.Fields())
		before := p.Count()
		found := p.Fields(root, "configuration", fields)
		c.Web = program.WebSection(p, directory, section, defaultListen)
		c.Users = accounts.Parse(p, users)
		c.Database = parseDatabase(p, directory, database)
		c.Config = watched.Read(p, directory, root, found, before)
		c.Destinations = parseDestinations(p, destinations, c.Servers)
		c.Statuses = parseStatuses(p, statuses)
	})
}

func parseDestinations(p *document.Parser, n *yaml.Node, servers []watch.Server) []Destination {
	var list []Destination
	for _, item := range p.Items(n, "public_receivers") {
		var d Destination
		found := p.Fields(item, "public_receivers", map[string]any{"name": &d.Name, "server": &d.Server, "receiver": &d.Receiver})
		if !p.Required(item, found, "receiver", d.Receiver) {
			continue
		}
		d.Name = watch.OneLine(cmp.Or(d.Name, d.Receiver))
		if utf8.RuneCountInString(d.Name) > maxDestination {
			p.Errorf(item, "the name of a public receiver must have %d characters at most", maxDestination)
		}
		if slices.ContainsFunc(list, func(one Destination) bool { return one.Name == d.Name }) {
			p.Errorf(item, "the public receiver %q is defined twice: give it another name", d.Name)
		}
		switch {
		case d.Server == "" && len(servers) == 1:
			d.Server = servers[0].Name
		case d.Server == "" && len(servers) > 1:
			p.Errorf(item, "server is required, as there are several servers")
		case d.Server != "" && !slices.ContainsFunc(servers, func(s watch.Server) bool { return s.Name == d.Server }):
			p.Errorf(found["server"], "unknown server %q", d.Server)
		}
		list = append(list, d)
	}
	return list
}

func parseStatuses(p *document.Parser, n *yaml.Node) map[string]string {
	names, fields := map[string]string{}, map[string]any{}
	values := make([]string, len(statuses))
	for i, status := range statuses {
		values[i] = strings.ToUpper(status[:1]) + status[1:]
		fields[status] = &values[i]
	}
	if !document.IsNull(document.Resolve(n)) {
		p.Fields(n, "public_statuses", fields)
	}
	for i, status := range statuses {
		names[status] = strings.TrimSpace(watch.OneLine(values[i]))
	}
	return names
}

var defaultPorts = map[string]string{"mysql": "3306", "postgresql": "5432"}

func parseDatabase(p *document.Parser, directory string, n *yaml.Node) Database {
	d := Database{Type: "sqlite"}
	path := func(file *string) {
		if *file != "" && !filepath.IsAbs(*file) {
			*file = filepath.Join(directory, *file)
		}
	}
	if document.IsNull(document.Resolve(n)) {
		d.Path = defaultPath
		path(&d.Path)
		return d
	}
	var tls *yaml.Node
	found := p.Fields(n, "database", map[string]any{
		"type": &d.Type, "path": &d.Path, "address": &d.Address, "name": &d.Name, "username": &d.Username,
		"password": &d.Password, "password_file": &d.PasswordFile, "tls": &tls,
	})
	switch d.Type {
	case "sqlite":
		for _, name := range []string{"address", "name", "username", "password", "password_file", "tls"} {
			if found[name] != nil {
				p.Errorf(found[name], "%s is not for sqlite, which only has a path", name)
			}
		}
		if d.Path == "" {
			d.Path = defaultPath
		}
	case "mysql", "postgresql":
		if found["path"] != nil {
			p.Errorf(found["path"], "path is only for sqlite")
		}
		if p.Required(n, found, "address", d.Address) {
			if _, _, err := net.SplitHostPort(d.Address); err != nil {
				d.Address = net.JoinHostPort(d.Address, defaultPorts[d.Type])
			}
			host, port, err := net.SplitHostPort(d.Address)
			if n, bad := strconv.ParseUint(port, 10, 16); err != nil || host == "" || bad != nil || n == 0 {
				p.Errorf(found["address"], "invalid address, want host or host:port")
			}
		}
		p.Required(n, found, "name", d.Name)
		p.Required(n, found, "username", d.Username)
		p.Exclusive(found, "password", "password_file")
		if d.Secure = !document.IsNull(document.Resolve(tls)); d.Secure {
			fields := p.Fields(tls, "tls", map[string]any{
				"ca_file": &d.TLS.CAFile, "cert_file": &d.TLS.CertFile, "key_file": &d.TLS.KeyFile,
				"server_name": &d.TLS.ServerName, "insecure_skip_verify": &d.TLS.InsecureSkipVerify,
			})
			if (fields["cert_file"] == nil) != (fields["key_file"] == nil) {
				p.Errorf(tls, "cert_file and key_file must be set together")
			}
		}
	default:
		p.Errorf(found["type"], "invalid type, want sqlite, mysql or postgresql")
	}
	for _, file := range []*string{&d.Path, &d.PasswordFile, &d.TLS.CAFile, &d.TLS.CertFile, &d.TLS.KeyFile} {
		path(file)
	}
	return d
}
