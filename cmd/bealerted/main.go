// Command bealerted is the entry point of the program.
package main

import (
	"os"

	"github.com/123-soleil/bealerted/internal/cli"
)

// version is set at build time by the Makefile (-ldflags).
var version = "dev"

func main() {
	os.Exit(cli.Run(os.Args[1:], version, os.Stdout, os.Stderr))
}
