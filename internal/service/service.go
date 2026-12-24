// Package service runs bealerted: it evaluates the rules, reloads the configuration
// and answers HTTP requests.
package service

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bealerted/bealerted/internal/alertmanager"
	"github.com/bealerted/bealerted/internal/alertstore"
	"github.com/bealerted/bealerted/internal/config"
	"github.com/bealerted/bealerted/internal/dispatch"
	"github.com/bealerted/bealerted/internal/evaluation"
	"github.com/bealerted/bealerted/internal/notify"
	"github.com/bealerted/bealerted/internal/rules"
)

// Options tells what the service does.
type Options struct {
	// Config is the configuration file, and Rules the patterns of the rule files. Both
	// are empty to only receive alerts.
	Config string
	Rules  []string
	// Alertmanager is the file of an Alertmanager to replace. It may be empty.
	Alertmanager string
	Version      string
}

// Service is a running bealerted.
type Service struct {
	options   Options
	log       *slog.Logger
	startedAt time.Time
	// engine is nil without rules.
	engine *evaluation.Engine
	// store has the alerts to notify. Its content survives a reload.
	store *alertstore.Store
	// dispatcher groups the alerts. It is nil without an Alertmanager configuration.
	dispatcher *dispatch.Dispatcher
	received   struct{ firing, resolved, invalid atomic.Uint64 }

	// reloading is held during a reload.
	reloading sync.Mutex

	mu sync.Mutex
	// routing is the configuration of the Alertmanager to replace, or nil.
	routing *alertmanager.Config
	// reloadFailed tells whether the last reload failed, reloadedAt when the
	// current configuration was loaded.
	reloadFailed bool
	reloadedAt   time.Time
}

// New loads the configuration and the rules.
func New(options Options, log *slog.Logger) (*Service, error) {
	files, err := load(options)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	s := &Service{options: options, log: log, startedAt: now, reloadedAt: now, routing: files.routing}
	if files.routing != nil {
		s.dispatcher = dispatch.New(files.routing, s.notify, log)
		s.store = alertstore.New(s.dispatcher.Add)
	}
	if files.config != nil {
		var local []notify.Local
		if files.routing != nil {
			local = append(local, s.receiveRules)
		}
		if s.engine, err = evaluation.New(files.config, files.rules, log, local...); err != nil {
			return nil, err
		}
	}
	return s, nil
}

type loaded struct {
	config  *config.Config
	rules   []rules.File
	routing *alertmanager.Config
}

// load reads all the files, and reports the problems of each one.
func load(options Options) (loaded, error) {
	var (
		l                          loaded
		configErr, alertmanagerErr error
	)
	if options.Config != "" {
		if l.config, configErr = config.Load(options.Config); configErr == nil {
			l.rules, configErr = rules.Load(l.config.Resolve, options.Rules...)
		}
	}
	if options.Alertmanager != "" {
		l.routing, alertmanagerErr = alertmanager.Load(options.Alertmanager)
	}
	return l, errors.Join(configErr, alertmanagerErr)
}

// alertmanager returns the current configuration of the Alertmanager to replace.
func (s *Service) alertmanager() *alertmanager.Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.routing
}

// status returns the state of the rules.
func (s *Service) status() evaluation.Status {
	if s.engine == nil {
		return evaluation.Status{}
	}
	return s.engine.Status()
}

// Reload reads the configuration and the rules again. If they are invalid, the
// previous ones remain.
func (s *Service) Reload(ctx context.Context) error {
	s.reloading.Lock()
	defer s.reloading.Unlock()
	files, err := load(s.options)
	if err == nil && s.engine != nil {
		err = s.engine.Update(ctx, files.config, files.rules)
	}
	if err == nil && s.dispatcher != nil {
		s.dispatcher.Update(files.routing)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadFailed = err != nil
	if err != nil {
		s.log.Error("reload failed, the previous configuration remains", "error", err)
		return err
	}
	s.routing, s.reloadedAt = files.routing, time.Now()
	s.log.Info("configuration reloaded", "groups", len(s.status().Groups))
	return nil
}

// notify logs a notification, as the channels are not supported yet.
func (s *Service) notify(_ context.Context, n dispatch.Notification) error {
	firing := 0
	for _, a := range n.Alerts {
		if a.EndsAt.IsZero() {
			firing++
		}
	}
	s.log.Info("notification due, not sent", "receiver", n.Receiver, "channel", n.Channel.String(), "group", n.GroupKey,
		"reason", string(n.Reason), "firing", firing, "resolved", len(n.Alerts)-firing)
	return nil
}

// Run evaluates the rules until the context is done. It reloads the configuration at
// each signal received, and receives alerts if asked. The listener may be nil.
func (s *Service) Run(ctx context.Context, listener net.Listener, reload <-chan os.Signal) {
	var wg sync.WaitGroup
	defer func() {
		wg.Wait()
		if s.dispatcher != nil {
			s.dispatcher.Close()
		}
	}()
	wg.Go(func() {
		for {
			select {
			case <-reload:
				_ = s.Reload(ctx) // It is logged.
			case <-ctx.Done():
				return
			}
		}
	})
	if listener != nil {
		server := &http.Server{
			Handler:           s.Handler(),
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       30 * time.Second,
			IdleTimeout:       2 * time.Minute,
			ErrorLog:          slog.NewLogLogger(s.log.Handler(), slog.LevelWarn),
		}
		wg.Go(func() {
			if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
				s.log.Error("the HTTP server stopped", "error", err)
			}
		})
		wg.Go(func() {
			<-ctx.Done()
			stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = server.Shutdown(stopCtx)
		})
		s.log.Info("listening", "address", listener.Addr().String())
	}
	if s.options.Alertmanager != "" {
		s.log.Warn("the notifications of the Alertmanager configuration are not sent yet: they are only logged")
		wg.Go(func() { s.store.Run(ctx) })
	}
	s.log.Info("started", "groups", len(s.status().Groups))
	if s.engine != nil {
		s.engine.Run(ctx)
	} else {
		<-ctx.Done()
	}
	s.log.Info("stopped")
}
