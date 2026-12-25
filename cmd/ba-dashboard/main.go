// Command ba-dashboard is a web page with the alerts of one or several bealerted.
package main

import (
	"github.com/bealerted/bealerted/internal/command"
	"github.com/bealerted/bealerted/internal/dashboard"
)

// version is set at build time by the Makefile (-ldflags).
var version string

func main() { command.Main(dashboard.Run, version) }
