// Package notify sends alerts to Alertmanager servers.
package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/bealerted/bealerted/internal/document"
	"github.com/bealerted/bealerted/internal/httpclient"
)

const (
	// maxBatch is the number of alerts in a request, as in Prometheus.
	maxBatch    = 256
	maxResponse = 1 << 20
	// After a failure, the wait doubles from the first to the last value.
	firstRetry = time.Second
	lastRetry  = 30 * time.Second
	// stopTimeout limits how long the last alerts delay the end of the program.
	stopTimeout = 5 * time.Second
)

// Config describes an Alertmanager.
type Config struct {
	// Name identifies the Alertmanager in the logs.
	Name string
	httpclient.Config
}

// Alert is the state of an alert to send.
type Alert struct {
	Labels      map[string]string
	Annotations map[string]string
	StartsAt    time.Time
	// EndsAt is when a resolved alert ended. For a firing alert, it is in the
	// future: Alertmanager resolves it at this time if it gets no news.
	EndsAt time.Time
	// ExpiresAt is when it becomes useless to send this state.
	ExpiresAt time.Time
	// Headers are added to the request.
	Headers []document.Header
}

// Manager sends each alert to every Alertmanager.
type Manager struct {
	labels  map[string]string
	source  string
	senders []*sender
}

// New returns a manager that is not started. The external labels are added to the
// alerts that do not have them. The source is the link of the alerts, it may be
// empty.
func New(configs []Config, externalLabels map[string]string, source string, log *slog.Logger) (*Manager, error) {
	m := &Manager{labels: externalLabels, source: source}
	for _, config := range configs {
		client, err := httpclient.New(config.Config)
		if err != nil {
			return nil, fmt.Errorf("Alertmanager %q: %w", config.Name, err) //nolint:staticcheck // It is a name.
		}
		m.senders = append(m.senders, &sender{
			client:  client,
			log:     log.With("alertmanager", config.Name),
			wake:    make(chan struct{}, 1),
			pending: map[string]*item{},
		})
	}
	return m, nil
}

// Send plans the sending of alerts and returns at once.
func (m *Manager) Send(alerts ...Alert) {
	if len(alerts) == 0 || len(m.senders) == 0 {
		return
	}
	items := make(map[string]*item, len(alerts))
	for _, alert := range alerts {
		labels := maps.Clone(m.labels)
		if labels == nil {
			labels = map[string]string{}
		}
		maps.Copy(labels, alert.Labels)
		i := &item{
			payload: payload{
				Labels: labels, Annotations: alert.Annotations, StartsAt: alert.StartsAt, EndsAt: alert.EndsAt, GeneratorURL: m.source,
			},
			expiresAt: alert.ExpiresAt,
			headers:   alert.Headers,
			tenant:    fmt.Sprintf("%q", alert.Headers),
		}
		// A map is encoded with sorted keys, so the same labels give the same key.
		key, _ := json.Marshal(labels)
		items[i.tenant+string(key)] = i
	}
	for _, s := range m.senders {
		s.add(items)
	}
}

// Run sends the alerts until the context is done, then tries once to send those
// that remain.
func (m *Manager) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, s := range m.senders {
		wg.Go(func() { s.run(ctx) })
	}
	wg.Wait()
}

type payload struct {
	Labels       map[string]string `json:"labels"`
	Annotations  map[string]string `json:"annotations"`
	StartsAt     time.Time         `json:"startsAt"`
	EndsAt       time.Time         `json:"endsAt"`
	GeneratorURL string            `json:"generatorURL,omitempty"`
}

type item struct {
	payload
	expiresAt time.Time
	headers   []document.Header
	// tenant identifies the headers: alerts of a request share them.
	tenant string
}

// sender sends alerts to an Alertmanager. It keeps the last state of each alert
// until it is sent: a server that is down does not lose alerts, and receives each
// one only once when it is back.
type sender struct {
	client *httpclient.Client
	log    *slog.Logger
	wake   chan struct{}

	mu      sync.Mutex
	pending map[string]*item
}

func (s *sender) add(items map[string]*item) {
	s.mu.Lock()
	maps.Copy(s.pending, items)
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *sender) run(ctx context.Context) {
	wait := firstRetry
	failing := false
	for {
		sent, err := s.sendBatch(ctx)
		switch {
		case sent:
			if failing {
				s.log.Info("alerts are sent again")
			}
			failing, wait = false, firstRetry
		case ctx.Err() != nil:
			s.flush()
			return
		case err != nil:
			s.log.Error("alerts not sent, they will be sent again", "error", err, "retry_in", wait)
			failing = true
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
			}
			wait = min(2*wait, lastRetry)
		default:
			select {
			case <-s.wake:
			case <-ctx.Done():
			}
		}
	}
}

// flush sends the remaining alerts before the program stops.
func (s *sender) flush() {
	ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	for {
		sent, err := s.sendBatch(ctx)
		if err != nil {
			s.log.Error("the last alerts are not sent", "error", err)
			return
		}
		if !sent {
			return
		}
	}
}

// sendBatch sends a part of the pending alerts. It returns false if there is
// none, and an error if they must be sent again.
func (s *sender) sendBatch(ctx context.Context) (bool, error) {
	batch := s.next(time.Now())
	if len(batch) == 0 {
		return false, nil
	}
	alerts := make([]payload, 0, len(batch))
	var headers []document.Header
	for _, key := range slices.Sorted(maps.Keys(batch)) {
		alerts = append(alerts, batch[key].payload)
		headers = batch[key].headers
	}
	body, err := json.Marshal(alerts)
	if err != nil {
		return false, err
	}
	response, err := s.client.Post(ctx, httpclient.Request{
		Path: "/api/v2/alerts", ContentType: "application/json", Body: body, Headers: headers, MaxResponse: maxResponse,
	})
	if err != nil {
		return false, err
	}
	if code := response.StatusCode; code/100 != 2 {
		if code >= 500 || code == http.StatusTooManyRequests || code == http.StatusRequestTimeout {
			return false, response.Error()
		}
		// The same request would fail again. Alertmanager keeps the valid alerts of
		// a request that has invalid ones.
		s.log.Error("alerts refused", "count", len(batch), "error", response.Error())
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, i := range batch {
		// The alert may have changed during the request.
		if s.pending[key] == i {
			delete(s.pending, key)
		}
	}
	return true, nil
}

// next returns alerts that can be sent in the same request.
func (s *sender) next(now time.Time) map[string]*item {
	s.mu.Lock()
	defer s.mu.Unlock()
	batch := map[string]*item{}
	tenant := ""
	for key, i := range s.pending {
		if i.expiresAt.Before(now) {
			delete(s.pending, key)
			continue
		}
		if len(batch) == 0 {
			tenant = i.tenant
		}
		if i.tenant == tenant && len(batch) < maxBatch {
			batch[key] = i
		}
	}
	return batch
}
