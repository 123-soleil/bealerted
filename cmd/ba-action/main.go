// Command ba-action runs the actions that you define when alerts and metrics meet your conditions.
package main

import (
	"github.com/bealerted/bealerted/internal/action"
	"github.com/bealerted/bealerted/internal/command"
)

// version is set at build time by the Makefile (-ldflags).
var version string

func main() { command.Main(action.Run, version) }
