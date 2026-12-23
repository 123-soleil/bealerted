package evaluation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/bealerted/bealerted/internal/config"
	"github.com/bealerted/bealerted/internal/datasource"
	"github.com/bealerted/bealerted/internal/notify"
	"github.com/bealerted/bealerted/internal/remotewrite"
	"github.com/bealerted/bealerted/internal/rules"
)

// victoriaDelay is the default delay of the VictoriaMetrics products, as in
// vmalert: recent data may not be visible yet.
const victoriaDelay = 30 * time.Second

// Engine evaluates the rule groups.
type Engine struct {
	groups   []*Group
	notifier *notify.Manager
	writer   *remotewrite.Writer
}

// New returns an engine for rules loaded with the resolver of the configuration.
func New(c *config.Config, files []rules.File, log *slog.Logger) (*Engine, error) {
	if err := Check(c, files); err != nil {
		return nil, err
	}
	notifier, err := notify.New(c.Alertmanagers, c.External.Labels, c.External.URL, log)
	if err != nil {
		return nil, err
	}
	writer, err := remotewrite.New(c.RemoteWrite, c.External.Labels, log)
	if err != nil {
		return nil, err
	}
	options := Options{Interval: c.EvaluationInterval, External: c.External, ResendDelay: c.ResendDelay}
	if len(c.Alertmanagers) > 0 {
		options.Notifier = notifier
	} else {
		log.Warn("no Alertmanager in the configuration, alerts are only logged")
	}
	type source struct {
		client           *datasource.Client
		logs, prometheus bool
	}
	sources := map[string]source{}
	for _, d := range c.Datasources {
		client, err := datasource.New(d)
		if err != nil {
			return nil, err
		}
		sources[d.Name] = source{client: client, logs: d.Type.Logs(), prometheus: d.Type == datasource.Prometheus}
	}
	if len(c.RemoteWrite) > 0 {
		options.Writer = writer
		if restorer, ok := sources[c.RestoreFrom]; ok {
			options.Restorer = restorer.client
		} else {
			log.Warn("no data source holds metrics, the state of the alerts cannot be restored after a restart")
		}
	} else {
		log.Warn("no remote_write in the configuration, the state of the alerts is lost after a restart")
	}

	e := &Engine{notifier: notifier, writer: writer}
	for _, file := range files {
		for _, config := range file.Groups {
			s, ok := sources[config.Datasource]
			if !ok {
				return nil, fmt.Errorf("%s: group %q: unknown data source %q", file.Path, config.Name, config.Datasource)
			}
			if s.logs {
				// It may be chosen by the name of the data source only.
				config.Type = rules.TypeLogs
			}
			groupOptions := options
			if !s.prometheus {
				groupOptions.Delay, groupOptions.Align = victoriaDelay, true
			}
			group, err := NewGroup(file.Path, config, groupOptions, s.client, log)
			if err != nil {
				return nil, err
			}
			if len(config.Rules) > 0 {
				e.groups = append(e.groups, group)
			}
		}
	}
	if len(e.groups) == 0 {
		return nil, errors.New("no rule to evaluate")
	}
	return e, nil
}

// Check returns an error for each file that needs a setting missing from the
// configuration.
func Check(c *config.Config, files []rules.File) error {
	if len(c.RemoteWrite) > 0 {
		return nil
	}
	var errs []error
	for _, file := range files {
		if slices.ContainsFunc(file.Groups, func(g rules.Group) bool {
			return slices.ContainsFunc(g.Rules, func(r rules.Rule) bool { return r.Record != "" })
		}) {
			errs = append(errs, fmt.Errorf("%s: recording rules require remote_write in the configuration", file.Path))
		}
	}
	return errors.Join(errs...)
}

// Groups returns the groups that have rules.
func (e *Engine) Groups() []*Group { return e.groups }

// Run evaluates the groups until the context is done.
func (e *Engine) Run(ctx context.Context) {
	// They stop last, to send the changes of the last evaluations.
	outputCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	var outputs sync.WaitGroup
	outputs.Go(func() { e.notifier.Run(outputCtx) })
	outputs.Go(func() { e.writer.Run(outputCtx) })
	defer outputs.Wait()
	defer stop()

	var wg sync.WaitGroup
	for _, group := range e.groups {
		wg.Go(func() { group.Run(ctx) })
	}
	wg.Wait()
}
