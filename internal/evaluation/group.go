package evaluation

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"net/url"
	"sync"
	"time"

	"github.com/bealerted/bealerted/internal/datasource"
	"github.com/bealerted/bealerted/internal/notify"
	"github.com/bealerted/bealerted/internal/rules"
	"github.com/bealerted/bealerted/internal/template"
)

// maxStartDelay limits how long a group with a long interval waits before its
// first evaluation.
const maxStartDelay = 5 * time.Minute

// Notifier sends alerts without waiting. *notify.Manager implements it.
type Notifier interface {
	Send(alerts ...notify.Alert)
}

// Options are the settings of the program for a group. The interval, the delay
// and the alignment are only options.
type Options struct {
	Interval time.Duration
	// Delay is how far in the past the expressions are evaluated.
	Delay time.Duration
	// Align rounds the query time down to a multiple of the interval.
	Align bool
	// External describes this instance to the templates.
	External template.External
	// Notifier receives the alerts. Nil if they are not sent.
	Notifier Notifier
	// ResendDelay is how often an alert that does not change is sent again. It is
	// required with a notifier.
	ResendDelay time.Duration
}

// Group evaluates the alerting rules of a group.
type Group struct {
	file     string
	config   rules.Group
	interval time.Duration
	delay    time.Duration
	align    bool
	querier  Querier
	notifier Notifier
	resend   time.Duration
	log      *slog.Logger
	rules    []*AlertingRule
	sending  sync.Mutex
}

// NewGroup returns a group that is not started. Its recording rules are ignored.
// It fails if a template is invalid.
func NewGroup(file string, config rules.Group, options Options, querier Querier, log *slog.Logger) (*Group, error) {
	g := &Group{
		file:     file,
		config:   config,
		interval: config.Interval,
		delay:    options.Delay,
		align:    options.Align,
		querier:  querier,
		notifier: options.Notifier,
		resend:   options.ResendDelay,
		log:      log.With("group", config.Name),
	}
	if g.interval == 0 {
		g.interval = options.Interval
	}
	if config.EvalDelay != nil {
		g.delay = *config.EvalDelay
	}
	if config.EvalAlignment != nil {
		g.align = *config.EvalAlignment
	}
	if config.EvalOffset != nil {
		// The evaluation time is chosen by the user: do not change it.
		g.delay, g.align = 0, false
	}
	for _, rule := range config.Rules {
		if rule.Alert != "" {
			alerting, err := NewAlertingRule(&config, rule, options.External)
			if err != nil {
				return nil, fmt.Errorf("%s: group %q: %w", file, config.Name, err)
			}
			g.rules = append(g.rules, alerting)
		}
	}
	return g, nil
}

// Rules returns the alerting rules of the group.
func (g *Group) Rules() []*AlertingRule { return g.rules }

// Run evaluates the group at each interval until the context is done.
func (g *Group) Run(ctx context.Context) {
	var wg sync.WaitGroup
	defer wg.Wait()
	if g.notifier != nil {
		wg.Go(func() { g.resendAlerts(ctx) })
	}
	at := g.next(time.Now())
	g.log.Debug("group started", "interval", g.interval, "first_evaluation", at)
	for {
		timer := time.NewTimer(time.Until(at))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		g.Eval(ctx, at)

		now := time.Now()
		next := at.Add(g.interval)
		if missed := now.Sub(next) / g.interval; missed > 0 {
			// Only the most recent evaluation is useful.
			g.log.Warn("evaluations missed, the group takes longer than its interval", "missed", int64(missed), "interval", g.interval)
			next = next.Add(missed * g.interval)
		} else if next.Sub(now) > g.interval {
			// The clock of the system went back.
			next = g.next(now)
		}
		at = next
	}
}

// next returns the first evaluation time that is not before t. Without
// eval_offset, groups are spread over the interval to avoid querying the data
// source for all of them at the same time.
func (g *Group) next(t time.Time) time.Time {
	t = t.Round(0) // Use the wall clock only.
	period := g.interval
	var offset time.Duration
	if g.config.EvalOffset != nil {
		offset = *g.config.EvalOffset % period
		if offset < 0 {
			offset += period
		}
	} else {
		period = min(period, maxStartDelay)
		h := fnv.New64a()
		_, _ = h.Write([]byte(g.file + "\x00" + g.config.Name))
		offset = time.Duration(h.Sum64() % uint64(period)) //nolint:gosec // Both are positive.
	}
	at := t.Truncate(period).Add(offset)
	if at.Before(t) {
		at = at.Add(period)
	}
	return at
}

// Eval evaluates the rules once.
func (g *Group) Eval(ctx context.Context, at time.Time) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, max(g.config.Concurrency, 1))
	for _, rule := range g.rules {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			g.evalRule(ctx, rule, at)
		})
	}
	wg.Wait()
}

// resendAlerts sends again the alerts that do not change. It does not depend on
// the evaluations: if they fail or are slow, Alertmanager must not consider that
// the alerts are resolved.
func (g *Group) resendAlerts(ctx context.Context) {
	ticker := time.NewTicker(g.resend / 4)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			for _, rule := range g.rules {
				g.send(rule)
			}
		}
	}
}

func (g *Group) send(rule *AlertingRule) {
	if g.notifier == nil {
		return
	}
	// Otherwise an older state could be sent after a newer one.
	g.sending.Lock()
	defer g.sending.Unlock()
	// Same validity as Prometheus. It also covers a restart of the program.
	alerts := rule.Due(time.Now().Round(0), g.resend, 4*max(g.interval, g.resend))
	for i := range alerts {
		alerts[i].Headers = g.config.NotifierHeaders
	}
	g.notifier.Send(alerts...)
}

func (g *Group) evalRule(ctx context.Context, rule *AlertingRule, at time.Time) {
	log := g.log.With("rule", rule.Name())
	queryTime := at.Add(-g.delay)
	if g.align {
		queryTime = queryTime.Truncate(g.interval)
	}
	query := func(ctx context.Context, expr string) (datasource.Result, error) {
		return g.querier.Query(ctx, datasource.Query{
			Expr:     expr,
			Time:     queryTime,
			Interval: g.interval,
			Headers:  g.config.Headers,
			Params:   url.Values(g.config.Params),
		})
	}
	failed := func(err error) {
		if ctx.Err() == nil || !errors.Is(err, context.Canceled) {
			log.Error("evaluation failed, alerts are unchanged", "error", err)
		}
	}
	start := time.Now()
	result, err := query(ctx, rule.rule.Expr)
	if err != nil {
		failed(err)
		return
	}
	for _, warning := range result.Warnings {
		log.Warn("warning from the data source", "warning", warning)
	}
	if result.Partial {
		log.Warn("partial result, alerts that are missing from it are unchanged")
	}
	// Many alerts with slow queries must not block the group forever.
	templateCtx, cancel := context.WithTimeout(ctx, g.interval)
	defer cancel()
	outcome, err := rule.Eval(templateCtx, at, result, templateQuery(query))
	if err != nil {
		failed(err)
		return
	}
	if count := len(outcome.TemplateErrors); count > 0 {
		// The same error is likely to happen for every alert.
		log.Error("template failed, its error replaces the text", "count", count, "first_error", outcome.TemplateErrors[0])
	}
	g.send(rule)
	debug := g.config.Debug
	if rule.rule.Debug != nil {
		debug = *rule.rule.Debug
	}
	if debug {
		log.Info("rule evaluated", "series", len(result.Samples), "query_time", queryTime, "duration", time.Since(start))
	}
	for _, change := range outcome.Changes {
		message := "alert " + string(change.To)
		if change.To == "" {
			message = "pending alert ended before firing"
		}
		log.Info(message, "labels", change.Alert.Labels, "annotations", change.Alert.Annotations, "value", change.Alert.Value, "active_at", change.Alert.ActiveAt)
	}
}

// templateQuery returns the query function of the templates of a rule for one
// evaluation. Alerts often need the same query: it is only sent once.
func templateQuery(query func(ctx context.Context, expr string) (datasource.Result, error)) template.QueryFunc {
	type answer struct {
		samples []datasource.Sample
		err     error
	}
	answers := map[string]answer{}
	return func(ctx context.Context, expr string) ([]datasource.Sample, error) {
		a, ok := answers[expr]
		if !ok {
			result, err := query(ctx, expr)
			if err == nil && result.Partial {
				err = errors.New("the result is partial")
			}
			a = answer{result.Samples, err}
			answers[expr] = a
		}
		return a.samples, a.err
	}
}
