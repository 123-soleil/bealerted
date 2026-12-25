// Command ba-tool checks and tests the files of bealerted.
package main

import (
	"github.com/bealerted/bealerted/internal/command"
	"github.com/bealerted/bealerted/internal/tool"
)

// version is set at build time by the Makefile (-ldflags).
var version string

func main() { command.Main(tool.Run, version) }
