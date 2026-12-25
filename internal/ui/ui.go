// Package ui serves ba-ui, the web interface. It only has static files, which use the
// HTTP API: a browser can do nothing more than another client.
package ui

import (
	"embed"
	"net/http"

	"github.com/bealerted/bealerted/internal/web"
)

// Path is the address of the interface.
const Path = "/ba-ui/"

//go:embed static
var embedded embed.FS

// Handler returns the interface, to serve at Path.
func Handler() http.Handler { return web.Interface(Path, embedded) }
