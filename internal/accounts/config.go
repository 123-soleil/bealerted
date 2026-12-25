// Package accounts lets people log in to the services around bealerted, with a page and a
// session, and tells what each one may do.
package accounts

import (
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/bealerted/bealerted/internal/document"
	"github.com/bealerted/bealerted/internal/webconfig"
)

// Config is the section accounts of the configuration of a program.
type Config struct {
	Users []User
	// SessionDuration is how long a person stays logged in.
	SessionDuration time.Duration
}

// User is a person, or a program, with a password.
type User struct {
	Name string
	// PasswordHash is a bcrypt hash.
	PasswordHash string
	// Editor tells that the user may change something, and not only read.
	Editor bool
}

const (
	defaultDuration = 7 * 24 * time.Hour
	minDuration     = time.Minute
)

// Parse reads the section. It returns nil if there is none.
func Parse(p *document.Parser, n *yaml.Node) *Config {
	if document.IsNull(document.Resolve(n)) {
		return nil
	}
	c := &Config{}
	var users *yaml.Node
	duration := document.Duration(defaultDuration)
	found := p.Fields(n, "accounts", map[string]any{"users": &users, "session_duration": &duration})
	if c.SessionDuration = time.Duration(duration); c.SessionDuration < minDuration {
		p.Errorf(found["session_duration"], "session_duration must be at least 1m")
	}
	names := map[string]bool{}
	items := p.Items(users, "users")
	for _, item := range items {
		var user User
		role := "viewer"
		fields := p.Fields(item, "user", map[string]any{"name": &user.Name, "password_hash": &user.PasswordHash, "role": &role})
		if len(fields) == 0 {
			continue // Reported, or empty.
		}
		name := p.Required(item, fields, "name", user.Name)
		if p.Required(item, fields, "password_hash", user.PasswordHash) && name {
			if err := webconfig.CheckUser(user.Name, user.PasswordHash); err != nil {
				p.Errorf(item, "%w", err)
			}
		}
		if name && names[user.Name] {
			p.Errorf(item, "user %q is defined twice", user.Name)
		}
		names[user.Name] = true
		switch strings.ToLower(role) {
		case "viewer":
		case "editor":
			user.Editor = true
		default:
			p.Errorf(fields["role"], "invalid role, want viewer or editor")
		}
		c.Users = append(c.Users, user)
	}
	if len(items) == 0 {
		p.Errorf(n, "accounts must have at least one user")
	}
	return c
}
