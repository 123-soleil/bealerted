package tool

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"

	"github.com/bealerted/bealerted/internal/datasource"
	"github.com/bealerted/bealerted/internal/migrate"
)

// migrateCommand returns false if the command line is wrong.
func migrateCommand(args []string, stdout, stderr io.Writer) (int, bool) {
	flags := flag.NewFlagSet("migrate", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	output := flags.String("output", "", "")
	kind := flags.String("datasource-type", "", "")
	file := flags.String("command-file", "", "")
	if err := flags.Parse(args); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 0, false
	}
	if *output == "" || (*file == "") == (flags.NArg() == 0) {
		return 0, false
	}
	c := &checker{stdout: stdout, stderr: stderr}
	if t := datasource.Type(*kind); t != "" && t != datasource.VictoriaMetrics && t != datasource.Prometheus {
		_, _ = fmt.Fprintf(stderr, "--datasource-type must be %s or %s: the rules tell which ones are for VictoriaLogs\n", datasource.VictoriaMetrics, datasource.Prometheus)
		return 2, true
	}
	if err := c.migrate(*output, *kind, *file, flags.Args()); err != nil {
		c.problem(err)
		return 1, true
	}
	if c.failed {
		_, _ = fmt.Fprintf(stderr, "%s is written, but it has these problems: correct them, then use ba-tool check\n", *output)
		return 1, true
	}
	return 0, true
}

func (c *checker) migrate(output, kind, file string, args []string) error {
	// Before the work, as the answer would not change.
	if _, err := os.Lstat(output); !errors.Is(err, fs.ErrNotExist) {
		if err != nil {
			return err
		}
		return fmt.Errorf("%s already exists, and is not changed", output)
	}
	var commands []migrate.Command
	var err error
	if file == "" {
		commands, err = migrate.ParseCommands(args)
	} else {
		var data []byte
		if data, err = os.ReadFile(file); err == nil {
			commands, err = migrate.ReadCommands(string(data))
		}
	}
	if err != nil {
		return err
	}
	result, err := migrate.Migrate(commands, migrate.Options{Output: output, DatasourceType: kind})
	if err != nil {
		return err
	}
	if err := create(output, result.Content); err != nil {
		return err
	}
	c.valid("%s: written, only you can read it", output)
	if result.Secrets {
		c.valid("  It may have secrets: do not share it.")
	}
	for _, note := range result.Notes {
		c.valid("  %s", note)
	}
	if len(result.Missing) > 0 {
		c.valid("\nWithout equivalent, look at each one:")
		for _, item := range result.Missing {
			c.valid("  %s: %s", item.Name, item.Advice)
		}
	}
	if len(result.Unneeded) > 0 {
		c.valid("\nNot needed by bealerted: %s", strings.Join(result.Unneeded, ", "))
	}
	c.valid("\nCheck of the result:")
	c.all(output, "", "", nil, nil)
	return nil
}

// create writes a file that does not exist. The others cannot read it: it may have secrets.
func create(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return errors.Join(err, f.Close())
	}
	return f.Close()
}
