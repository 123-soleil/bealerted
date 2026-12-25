// Command ba-display shows the alerts of one or several bealerted on screens.
package main

import (
	"github.com/bealerted/bealerted/internal/command"
	"github.com/bealerted/bealerted/internal/display"
)

// version is set at build time by the Makefile (-ldflags).
var version string

func main() { command.Main(display.Run, version) }
