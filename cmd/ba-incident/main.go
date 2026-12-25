// Command ba-incident is the log of the response to incidents.
package main

import (
	"github.com/bealerted/bealerted/internal/command"
	"github.com/bealerted/bealerted/internal/incident"
)

// version is set at build time by the Makefile (-ldflags).
var version string

func main() { command.Main(incident.Run, version) }
