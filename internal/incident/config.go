package incident

import (
	"errors"
	"fmt"
	"maps"
	"net"
	"path/filepath"
	"strconv"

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
)

// Config is the configuration of ba-incident.
type Config struct {
	watch.Config
	Database Database
	// Users can log in. It is nil without accounts.
	Users *accounts.Config
	Web   webconfig.Section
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
		var database, users, section *yaml.Node
		watched := watch.NewSettings()
		fields := map[string]any{"database": &database, "accounts": &users, "web": &section}
		maps.Copy(fields, watched.Fields())
		before := p.Count()
		found := p.Fields(root, "configuration", fields)
		c.Web = program.WebSection(p, directory, section, defaultListen)
		c.Users = accounts.Parse(p, users)
		c.Database = parseDatabase(p, directory, database)
		c.Config = watched.Read(p, directory, root, found, before)
	})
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
