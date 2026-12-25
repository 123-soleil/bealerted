// Command bealerted is the service that evaluates the rules and notifies people.
package main

import (
	"github.com/bealerted/bealerted/internal/cli"
	"github.com/bealerted/bealerted/internal/command"
)

// version is set at build time by the Makefile (-ldflags).
var version string

func main() { command.Main(cli.Run, version) }
