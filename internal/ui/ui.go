// Package ui serves ba-ui, the web interface. It only has static files, which use the
// HTTP API: a browser can do nothing more than another client.
package ui

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// Path is the address of the interface.
const Path = "/ba-ui/"

// policy only allows the files and the API of this server.
const policy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; " +
	"base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

//go:embed static
var embedded embed.FS

var types = map[string]string{
	".html": "text/html; charset=utf-8", ".css": "text/css; charset=utf-8", ".js": "text/javascript; charset=utf-8", ".svg": "image/svg+xml",
}

type file struct {
	content     []byte
	etag, class string
}

// Handler returns the interface, to serve at Path.
func Handler() http.Handler {
	files := map[string]file{}
	entries, err := embedded.ReadDir("static")
	if err != nil {
		panic(err) // They are in the program.
	}
	for _, entry := range entries {
		content, err := fs.ReadFile(embedded, "static/"+entry.Name())
		if err != nil {
			panic(err)
		}
		sum := sha256.Sum256(content)
		files[entry.Name()] = file{content, `"` + hex.EncodeToString(sum[:8]) + `"`, types[path.Ext(entry.Name())]}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, Path)
		if name == "" {
			name = "index.html"
		}
		f, exists := files[name]
		if !exists {
			http.NotFound(w, r)
			return
		}
		for header, value := range map[string]string{
			"Content-Type": f.class, "ETag": f.etag, "Content-Security-Policy": policy, "X-Content-Type-Options": "nosniff",
			"Referrer-Policy": "no-referrer",
			// An upgrade must not mix the files of two versions.
			"Cache-Control": "no-cache",
		} {
			w.Header().Set(header, value)
		}
		if r.Header.Get("If-None-Match") == f.etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write(f.content)
	})
}

// Redirect sends the browser to the interface. The address is relative, so that it works
// behind a proxy that adds a prefix. Browsers keep the part after #, which the links of the
// notifications have.
func Redirect(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Location", strings.TrimPrefix(Path, "/"))
	w.WriteHeader(http.StatusFound)
}
