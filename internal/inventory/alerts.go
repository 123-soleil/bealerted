package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bealerted/bealerted/internal/watch"
)

const (
	// alertRepeat is how often the alerts are sent, and alertLife how long they last without news:
	// a restart or an outage of ba-inventory is not an update.
	alertRepeat = time.Minute
	alertLife   = time.Hour
	// endRepeat is how long an end is sent, for a server that did not have it.
	endRepeat = 15 * time.Minute
	// settle is how long the changes are gathered.
	settle      = time.Second
	sendTimeout = 30 * time.Second
	// maxInstances limits those that an alert names.
	maxInstances = 5
)

// alert is in the format of the API of Alertmanager.
type alert struct {
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	StartsAt    time.Time         `json:"startsAt"`
	EndsAt      time.Time         `json:"endsAt"`
	Link        string            `json:"generatorURL,omitempty"`
}

// alerts are what the servers are told.
type alerts struct {
	// active has the services, and ended the labels.
	active map[string]alert
	ended  map[string]alert
}

func newAlerts() alerts { return alerts{active: map[string]alert{}, ended: map[string]alert{}} }

func key(labels map[string]string) string {
	text, _ := json.Marshal(labels) // The names are sorted.
	return string(text)
}

// alert returns the alert of a service, or nil if there is none.
func (s *Status) alert(service *Service, common map[string]string) *alert {
	level := service.Levels[s.Size]
	if s.State != Update || level == "" {
		return nil
	}
	labels := map[string]string{}
	maps.Copy(labels, common)
	maps.Copy(labels, service.Labels)
	maps.Copy(labels, map[string]string{"alertname": "ServiceUpdateAvailable", "service": s.Name, "level": level})
	oldest := s.Running[0]
	text := map[string]string{"major": "Major update.", "minor": "Minor update.", "patch": "Patch."}[s.Size]
	if !s.Latest.PublishedAt.IsZero() {
		text += " Published on " + s.Latest.PublishedAt.UTC().Format(time.DateOnly) + "."
	}
	if names := oldest.Instances; len(names) > 0 {
		text += " Instances with " + oldest.Version + ": " + strings.Join(names[:min(len(names), maxInstances)], ", ")
		if more := len(names) - maxInstances; more > 0 {
			text += fmt.Sprintf(" and %d more", more)
		}
		text += "."
	}
	return &alert{Labels: labels, Link: s.Latest.Link, Annotations: map[string]string{
		"summary": fmt.Sprintf("%s: %s can be updated to %s", s.Title, oldest.Version, s.Latest.Version), "description": text,
	}}
}

// refresh finds the alerts that start and those that end, and returns what to send. The lock must
// be held.
func (i *inventory) refresh(now time.Time) []alert {
	a := &i.alerts
	end := func(name string) {
		one := a.active[name]
		one.EndsAt = now
		a.ended[key(one.Labels)] = one
		delete(a.active, name)
	}
	services := map[string]bool{}
	for _, e := range i.entries {
		name := e.service.Name
		services[name] = true
		status := e.status()
		if status.State == Unknown {
			continue // Nobody knows whether it is over: it remains as it is.
		}
		before, active := a.active[name]
		next := status.alert(&e.service, i.config.Labels)
		if active && (next == nil || key(next.Labels) != key(before.Labels)) {
			end(name)
		}
		if next == nil {
			continue
		}
		if next.StartsAt = now; active {
			next.StartsAt = before.StartsAt
		}
		a.active[name] = *next
		delete(a.ended, key(next.Labels))
	}
	for name := range a.active {
		if !services[name] {
			end(name)
		}
	}
	maps.DeleteFunc(a.ended, func(_ string, one alert) bool { return now.Sub(one.EndsAt) > endRepeat })
	list := slices.Collect(maps.Values(a.ended))
	for _, one := range a.active {
		one.EndsAt = now.Add(alertLife)
		list = append(list, one)
	}
	return list
}

// tell sends the alerts until the end of the context.
func (i *inventory) tell(ctx context.Context, servers []*watch.Source) {
	ticker := time.NewTicker(alertRepeat)
	defer ticker.Stop()
	var last string
	for {
		repeat := false
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			repeat = true
		case <-i.changed:
			select {
			case <-time.After(settle):
			case <-ctx.Done():
				return
			}
		}
		now := time.Now()
		i.mu.Lock()
		list := i.refresh(now)
		text := i.alerts.text()
		i.mu.Unlock()
		if !repeat && text == last {
			continue
		}
		last = text
		// Without any alert, this only checks that the servers accept them.
		if list == nil {
			list = []alert{}
		}
		body, err := json.Marshal(list)
		if err != nil {
			i.Log.Error("the alerts cannot be written", "error", err)
			continue
		}
		i.send(ctx, servers, body)
	}
}

// text is the same while nothing changes.
func (a *alerts) text() string {
	text, _ := json.Marshal([]any{a.active, a.ended})
	return string(text)
}

func (i *inventory) send(ctx context.Context, servers []*watch.Source, body []byte) {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	errs := make([]error, len(servers))
	var wg sync.WaitGroup
	for k, server := range servers {
		wg.Go(func() { errs[k] = server.SendAlerts(ctx, body) })
	}
	wg.Wait()
	if errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	failures := false
	for k, err := range errs {
		r := &i.receivers[k]
		before := r.Error
		if err == nil {
			if r.Error, r.SentAt = "", time.Now(); before != "" {
				i.Log.Info("the server receives the alerts again", "server", r.Name)
			}
		} else {
			if r.Error = err.Error(); errors.Is(err, watch.ErrNotFound) {
				r.Error = "it accepts no alerts: its configuration needs a route"
			}
			if before == "" {
				i.Log.Error("the alerts are not sent", "server", r.Name, "error", r.Error)
			}
		}
		failures = failures || before != r.Error
	}
	if failures {
		i.render()
	}
}
