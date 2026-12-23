package evaluation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/bealerted/bealerted/internal/config"
	"github.com/bealerted/bealerted/internal/datasource"
	"github.com/bealerted/bealerted/internal/notify"
	"github.com/bealerted/bealerted/internal/rules"
)

// victoriaDelay is the default delay of the VictoriaMetrics products, as in
// vmalert: recent data may not be visible yet.
const victoriaDelay = 30 * time.Second

// Engine evaluates the rule groups.
type Engine struct {
	groups   []*Group
	notifier *notify.Manager
}

// New returns an engine for rules loaded with the resolver of the configuration.
func New(c *config.Config, files []rules.File, log *slog.Logger) (*Engine, error) {
	type source struct {
		client  *datasource.Client
		logs    bool
		options Options
	}
	notifier, err := notify.New(c.Alertmanagers, c.External.Labels, c.External.URL, log)
	if err != nil {
		return nil, err
	}
	options := Options{Interval: c.EvaluationInterval, External: c.External, ResendDelay: c.ResendDelay}
	if len(c.Alertmanagers) > 0 {
		options.Notifier = notifier
	} else {
		log.Warn("no Alertmanager in the configuration, alerts are only logged")
	}
	sources := map[string]source{}
	for _, d := range c.Datasources {
		client, err := datasource.New(d)
		if err != nil {
			return nil, err
		}
		s := source{client: client, logs: d.Type.Logs(), options: options}
		if d.Type != datasource.Prometheus {
			s.options.Delay, s.options.Align = victoriaDelay, true
		}
		sources[d.Name] = s
	}

	e := &Engine{notifier: notifier}
	recording := 0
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
			group, err := NewGroup(file.Path, config, s.options, s.client, log)
			if err != nil {
				return nil, err
			}
			recording += len(config.Rules) - len(group.rules)
			if len(group.rules) > 0 {
				e.groups = append(e.groups, group)
			}
		}
	}
	if recording > 0 {
		log.Warn("recording rules are not supported yet, they are ignored", "count", recording)
	}
	if len(e.groups) == 0 {
		return nil, errors.New("no alerting rule to evaluate")
	}
	return e, nil
}

// Groups returns the groups that have alerting rules.
func (e *Engine) Groups() []*Group { return e.groups }

// Run evaluates the groups until the context is done.
func (e *Engine) Run(ctx context.Context) {
	// The notifier stops last, to send the changes of the last evaluations.
	notifyCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	var notifier sync.WaitGroup
	notifier.Go(func() { e.notifier.Run(notifyCtx) })
	defer notifier.Wait()
	defer stop()

	var wg sync.WaitGroup
	for _, group := range e.groups {
		wg.Go(func() { group.Run(ctx) })
	}
	wg.Wait()
}
