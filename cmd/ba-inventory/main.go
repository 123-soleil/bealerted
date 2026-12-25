// Command ba-inventory shows the version of each service that you run, and the latest one.
package main

import (
	"github.com/bealerted/bealerted/internal/command"
	"github.com/bealerted/bealerted/internal/inventory"
)

// version is set at build time by the Makefile (-ldflags).
var version string

func main() { command.Main(inventory.Run, version) }
