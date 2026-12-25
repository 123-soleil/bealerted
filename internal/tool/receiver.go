package tool

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/bealerted/bealerted/internal/alertmanager"
	"github.com/bealerted/bealerted/internal/channels"
	"github.com/bealerted/bealerted/internal/config"
	"github.com/bealerted/bealerted/internal/httpclient"
)

// testReceiver returns false if the command line is wrong.
func testReceiver(ctx context.Context, args []string, version string, stdout, stderr io.Writer) (int, bool) {
	flags := flag.NewFlagSet("test-receiver", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	configFile := flags.String("config", "", "")
	file := flags.String("alertmanager-config", "", "")
	external := flags.String("external-url", "", "")
	trial := channels.Trial{}
	flags.StringVar(&trial.Channel, "channel", "", "")
	flags.Func("label", "", pairs(&trial.Labels))
	flags.Func("annotation", "", pairs(&trial.Annotations))
	if err := flags.Parse(args); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2, true
	}
	if *file == "" && *configFile == "" || flags.NArg() != 1 {
		return 0, false
	}
	// The default is the address that "run" has by default.
	address, err := config.ExternalAddress(*external, config.DefaultListen)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2, true
	}
	results, err := try(ctx, *configFile, *file, flags.Arg(0), trial, channels.Options{ExternalURL: address, Version: version, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1, true
	}
	code := 0
	for _, r := range results {
		text := "sent"
		switch {
		case r.Err != nil:
			text, code = "failed: "+r.Err.Error(), 1
		case r.Resolved:
			text = "sent, with the end of the alert"
		}
		if _, err := fmt.Fprintf(stdout, "%s: %s\n", r.Channel, text); err != nil {
			return 1, true
		}
	}
	return code, true
}

func try(ctx context.Context, configFile, file, name string, trial channels.Trial, options channels.Options) ([]channels.TrialResult, error) {
	var sections *alertmanager.Sections
	if configFile != "" {
		configuration, err := config.Load(configFile)
		if err != nil {
			return nil, err
		}
		if sections = configuration.Sections; sections == nil && file == "" {
			return nil, fmt.Errorf("%s has no receivers", configFile)
		}
		if address := configuration.External.URL; address != "" {
			if options.ExternalURL, err = httpclient.BaseAddress(address); err != nil {
				return nil, err
			}
		}
	}
	c, err := alertmanager.Merge(sections, file)
	if err != nil {
		return nil, err
	}
	if trial.Receiver, err = channels.FindReceiver(c, name); err != nil {
		return nil, err
	}
	// A problem of another receiver does not matter here.
	c.Receivers = []alertmanager.Receiver{trial.Receiver}
	set, err := channels.New(c, options, nil)
	if err != nil {
		return nil, err
	}
	return set.Try(ctx, trial)
}

// pairs reads an option such as name=value, that can be given several times.
func pairs(target *map[string]string) func(text string) error {
	*target = map[string]string{}
	return func(text string) error {
		name, value, ok := strings.Cut(text, "=")
		if !ok || name == "" {
			return errors.New("want name=value")
		}
		(*target)[name] = value
		return nil
	}
}
