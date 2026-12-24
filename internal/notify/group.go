package notify

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/bealerted/bealerted/internal/delivery"
	"github.com/bealerted/bealerted/internal/discovery"
	"github.com/bealerted/bealerted/internal/httpclient"
)

// group has the Alertmanagers of a configuration: a single one, or those that a discovery
// finds. Each one receives all the alerts.
type group struct {
	config Config
	// merges tells whether relabeling can make alerts identical.
	merges bool
	log    *slog.Logger
	// finder is nil for a single Alertmanager.
	finder *discovery.Discovery

	mu      sync.Mutex
	senders []*sender
	// latest is the last state of each alert, for the Alertmanagers that appear later. It
	// is only used with a finder.
	latest  map[string]labeled
	cleaned time.Time
	// start runs the loop of a sender. It is nil before run.
	start func(s *sender)
}

func newGroup(config Config, merges bool, log *slog.Logger) (*group, error) {
	g := &group{config: config, merges: merges || len(config.Relabel) > 0, log: log, latest: map[string]labeled{}}
	if config.Discovery == nil {
		s, err := g.newSender(config.Name, config.URL)
		if err != nil {
			return nil, err
		}
		g.senders = []*sender{s}
		return g, nil
	}
	// The certificates must be valid before the first Alertmanager is found.
	if _, err := httpclient.New(config.Config); err != nil {
		return nil, err
	}
	var err error
	g.finder, err = discovery.New(*config.Discovery, log.With("alertmanager", config.Name))
	return g, err
}

func (g *group) newSender(name string, address *url.URL) (*sender, error) {
	config := g.config.Config
	config.URL = address
	client, err := httpclient.New(config)
	if err != nil {
		return nil, err
	}
	s := &sender{name: name, client: client, relabel: g.config.Relabel, merges: g.merges, log: g.log.With("alertmanager", name), pending: map[string]*item{}}
	s.loop = delivery.New("alerts", s.log, s.sendBatch)
	return s, nil
}

func (g *group) send(alerts []labeled) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.finder != nil {
		now := time.Now()
		for _, alert := range alerts {
			g.latest[alert.tenant+alert.original] = alert
		}
		if now.Sub(g.cleaned).Abs() > time.Minute {
			g.clean(now)
		}
	}
	for _, s := range g.senders {
		s.send(alerts)
	}
}

func (g *group) clean(now time.Time) {
	maps.DeleteFunc(g.latest, func(_ string, alert labeled) bool { return alert.ExpiresAt.Before(now) })
	g.cleaned = now
}

// run sends the alerts until the context is done.
func (g *group) run(ctx context.Context) {
	var wg sync.WaitGroup
	defer wg.Wait()
	g.mu.Lock()
	g.start = func(s *sender) {
		ctx, cancel := context.WithCancel(ctx)
		s.stop = cancel
		wg.Go(func() {
			defer cancel()
			s.loop.Run(ctx)
		})
	}
	for _, s := range g.senders {
		g.start(s)
	}
	g.mu.Unlock()
	if g.finder != nil {
		g.finder.Run(ctx, func(targets []*url.URL) { g.update(targets, nil) })
	}
}

// update replaces the Alertmanagers. A new one receives the current alerts, unless a
// previous sender has what it needs.
func (g *group) update(targets []*url.URL, previous []*sender) {
	g.mu.Lock()
	defer g.mu.Unlock()
	old := map[string]*sender{}
	used := map[string]bool{}
	for _, s := range g.senders {
		old[s.address] = s
		used[s.name] = true
	}
	g.clean(time.Now())
	g.senders = nil
	for _, target := range targets {
		address := target.String()
		if s := old[address]; s != nil {
			g.senders = append(g.senders, s)
			delete(old, address)
			continue
		}
		// The path may be a secret: a number tells apart those with the same host.
		name := g.config.Name + "/" + target.Host
		for i := 2; used[name]; i++ {
			name = fmt.Sprintf("%s/%s#%d", g.config.Name, target.Host, i)
		}
		used[name] = true
		s, err := g.newSender(name, target)
		if err != nil {
			g.log.Error("an Alertmanager cannot be used", "alertmanager", name, "error", err)
			continue
		}
		s.address = address
		if i := slices.IndexFunc(previous, func(p *sender) bool { return p.address == address }); i >= 0 {
			s.adopt(previous[i])
		} else {
			g.log.Info("Alertmanager found", "alertmanager", name)
			var alerts []labeled
			for _, key := range slices.Sorted(maps.Keys(g.latest)) {
				alerts = append(alerts, g.latest[key])
			}
			s.send(alerts)
		}
		g.senders = append(g.senders, s)
		if g.start != nil {
			g.start(s)
		}
	}
	for _, s := range old {
		g.log.Info("Alertmanager removed, the discovery does not find it anymore", "alertmanager", s.name)
		if s.stop != nil {
			s.stop()
		}
	}
}

// adopt takes the state of a previous group, which must be stopped.
func (g *group) adopt(old *group, previous []*sender) {
	if g.finder == nil {
		for _, p := range previous {
			if p.name == g.config.Name {
				g.senders[0].adopt(p)
			}
		}
		return
	}
	old.mu.Lock()
	maps.Copy(g.latest, old.latest)
	old.mu.Unlock()
	if old.finder == nil {
		return
	}
	g.finder.Adopt(old.finder)
	if targets, ok := g.finder.Targets(); ok {
		g.update(targets, previous)
	}
}
