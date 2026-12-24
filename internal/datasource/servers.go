package datasource

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bealerted/bealerted/internal/discovery"
	"github.com/bealerted/bealerted/internal/httpclient"
)

// servers has the servers of a data source: a single one, or those that a discovery finds.
// These have the same data, so a query goes to one of them. It is always the same while it
// works: two replicas are never exactly the same, and going from one to the other could
// change the alerts.
type servers struct {
	config Config
	log    *slog.Logger
	// finder is nil for a single server.
	finder *discovery.Discovery
	// ready is closed once the discovery gave its first answer.
	ready chan struct{}

	mu   sync.Mutex
	list []*server
	// current is the address of the one that receives the queries.
	current string
}

type server struct {
	// address identifies the server. Never show it: its path may be a secret.
	address string
	url     *url.URL
	client  *httpclient.Client
}

func newServers(config Config, log *slog.Logger) (*servers, error) {
	s := &servers{config: config, log: log.With("datasource", config.Name), ready: make(chan struct{})}
	if config.Discovery == nil {
		one, err := s.newServer(config.URL)
		if err != nil {
			return nil, err
		}
		s.list, s.current = []*server{one}, one.address
		close(s.ready)
		return s, nil
	}
	// The certificates must be valid before the first server is found.
	if _, err := httpclient.New(config.Config); err != nil {
		return nil, err
	}
	var err error
	s.finder, err = discovery.New(*config.Discovery, s.log)
	return s, err
}

func (s *servers) newServer(address *url.URL) (*server, error) {
	config := s.config.Config
	config.URL = address
	client, err := httpclient.New(config)
	if err != nil {
		return nil, err
	}
	return &server{address: address.String(), url: address, client: client}, nil
}

// update replaces the servers.
func (s *servers) update(targets []*url.URL) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var list []*server
	for _, target := range targets {
		address := target.String()
		if i := slices.IndexFunc(s.list, func(one *server) bool { return one.address == address }); i >= 0 {
			list = append(list, s.list[i])
			continue
		}
		one, err := s.newServer(target)
		if err != nil {
			s.log.Error("a server of the data source cannot be used", "server", target.Host, "error", err)
			continue
		}
		list = append(list, one)
	}
	s.list = list
	s.log.Info("servers of the data source found", "count", len(list))
	if len(list) > 0 && !slices.ContainsFunc(list, func(one *server) bool { return one.address == s.current }) {
		s.use(list[0])
	}
	select {
	case <-s.ready:
	default:
		close(s.ready)
	}
}

// use chooses the server of the next queries. The mutex must be held.
func (s *servers) use(one *server) {
	s.current = one.address
	if s.finder != nil {
		s.log.Info("server used for the queries", "server", one.url.Host)
	}
}

// ordered returns the servers to try, the current one first.
func (s *servers) ordered(ctx context.Context) ([]*server, error) {
	timer := time.NewTimer(s.config.Timeout)
	defer timer.Stop()
	select {
	case <-s.ready:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
	}
	s.mu.Lock()
	list := slices.Clone(s.list)
	current := s.current
	s.mu.Unlock()
	if len(list) == 0 {
		text := "the discovery finds no server"
		if failure := s.finder.Status().LastError; failure != "" {
			text += ": " + failure
		}
		return nil, errors.New(text)
	}
	slices.SortStableFunc(list, func(a, b *server) int {
		switch current {
		case a.address:
			return -1
		case b.address:
			return 1
		}
		return 0
	})
	return list, nil
}

// post sends a query to the current server, or to the first other one that is available.
func (s *servers) post(ctx context.Context, request httpclient.Request) (*httpclient.Response, error) {
	list, err := s.ordered(ctx)
	if err != nil {
		return nil, err
	}
	var problems []string
	for i, one := range list {
		answer, err := one.client.Post(ctx, request)
		if len(list) == 1 || ctx.Err() != nil {
			return answer, err
		}
		if err == nil {
			if !unavailable(answer.StatusCode) {
				if i > 0 {
					s.mu.Lock()
					s.use(one)
					s.mu.Unlock()
				}
				return answer, nil
			}
			err = answer.Error()
		}
		problems = append(problems, fmt.Sprintf("%s: %s", one.url.Host, err))
	}
	return nil, fmt.Errorf("no server is available: %s", strings.Join(problems, "; "))
}

// unavailable tells whether another server may answer. The other errors come from the query.
func unavailable(status int) bool {
	return status == http.StatusBadGateway || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout
}

// Run finds the servers of the data source until the context is done. It returns at once
// if its address is in the configuration.
func (c *Client) Run(ctx context.Context) {
	if s := c.servers; s.finder != nil {
		s.finder.Run(ctx, s.update)
	}
}

// Adopt takes the servers that a previous client with the same configuration found. It must
// be called before Run.
func (c *Client) Adopt(old *Client) {
	s := c.servers
	if s.finder == nil || old.servers.finder == nil {
		return
	}
	s.finder.Adopt(old.servers.finder)
	if targets, ok := s.finder.Targets(); ok {
		old.servers.mu.Lock()
		s.current = old.servers.current
		old.servers.mu.Unlock()
		s.update(targets)
	}
}

// Address returns the scheme and the host of the server that receives the queries. It is
// empty if there is none.
func (c *Client) Address() string {
	s := c.servers
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, one := range s.list {
		if one.address == s.current {
			return one.url.Scheme + "://" + one.url.Host
		}
	}
	return ""
}

// Discovery returns the state of the discovery, or nil if there is none.
func (c *Client) Discovery() *discovery.Status {
	if c.servers.finder == nil {
		return nil
	}
	status := c.servers.finder.Status()
	return &status
}
