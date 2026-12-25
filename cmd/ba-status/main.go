// Command ba-status is a status page of products, driven by the alerts of one or several bealerted.
package main

import (
	"github.com/bealerted/bealerted/internal/command"
	"github.com/bealerted/bealerted/internal/status"
)

// version is set at build time by the Makefile (-ldflags).
var version string

func main() { command.Main(status.Run, version) }
