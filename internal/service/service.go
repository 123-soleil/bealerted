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
	"time"

	"github.com/bealerted/bealerted/internal/config"
	"github.com/bealerted/bealerted/internal/evaluation"
	"github.com/bealerted/bealerted/internal/rules"
)

// Service is a running bealerted.
type Service struct {
	configFile string
	patterns   []string
	version    string
	log        *slog.Logger
	engine     *evaluation.Engine

	// reloading is held during a reload.
	reloading sync.Mutex

	mu sync.Mutex
	// reloadFailed tells whether the last reload failed, reloadedAt when the
	// current configuration was loaded.
	reloadFailed bool
	reloadedAt   time.Time
}

// New loads the configuration and the rules.
func New(configFile string, patterns []string, version string, log *slog.Logger) (*Service, error) {
	c, files, err := load(configFile, patterns)
	if err != nil {
		return nil, err
	}
	engine, err := evaluation.New(c, files, log)
	if err != nil {
		return nil, err
	}
	return &Service{configFile: configFile, patterns: patterns, version: version, log: log, engine: engine, reloadedAt: time.Now()}, nil
}

func load(configFile string, patterns []string) (*config.Config, []rules.File, error) {
	c, err := config.Load(configFile)
	if err != nil {
		return nil, nil, err
	}
	files, err := rules.Load(c.Resolve, patterns...)
	return c, files, err
}

// Reload reads the configuration and the rules again. If they are invalid, the
// previous ones remain.
func (s *Service) Reload(ctx context.Context) error {
	s.reloading.Lock()
	defer s.reloading.Unlock()
	c, files, err := load(s.configFile, s.patterns)
	if err == nil {
		err = s.engine.Update(ctx, c, files)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadFailed = err != nil
	if err != nil {
		s.log.Error("reload failed, the previous configuration remains", "error", err)
		return err
	}
	s.reloadedAt = time.Now()
	s.log.Info("configuration reloaded", "groups", len(s.engine.Groups()))
	return nil
}

// Run evaluates the rules until the context is done. It reloads the configuration at
// each signal received. The listener may be nil.
func (s *Service) Run(ctx context.Context, listener net.Listener, reload <-chan os.Signal) {
	var wg sync.WaitGroup
	defer wg.Wait()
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
	s.log.Info("started", "groups", len(s.engine.Groups()))
	s.engine.Run(ctx)
	s.log.Info("stopped")
}
