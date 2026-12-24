// Package alertstore keeps the alerts received from the rules and from other servers,
// like Alertmanager.
package alertstore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/prometheus/alertmanager/alert"
	"github.com/prometheus/common/model"
)

// cleanupInterval is how often the resolved alerts are forgotten.
const cleanupInterval = time.Minute

// Store holds the last state of each alert, identified by its labels.
type Store struct {
	changed func([]*alert.Alert)

	mu     sync.RWMutex
	alerts map[model.Fingerprint]*alert.Alert
}

// New returns an empty store. The function, if any, is given the new state of the alerts
// received, in order. It must not use the store.
func New(changed func([]*alert.Alert)) *Store {
	return &Store{changed: changed, alerts: map[model.Fingerprint]*alert.Alert{}}
}

// Run forgets the resolved alerts until the context is done.
func (s *Store) Run(ctx context.Context) {
	ticker := time.NewTicker(cleanupInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.cleanup(time.Now())
		}
	}
}

func (s *Store) cleanup(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	maps.DeleteFunc(s.alerts, func(_ model.Fingerprint, a *alert.Alert) bool { return a.ResolvedAt(now) })
}

// Receive stores alerts. An alert without an end is resolved after the timeout, if it is
// not received again. The valid alerts are stored even if others are not: there is an
// error for each of these.
func (s *Store) Receive(alerts []model.Alert, timeout time.Duration) []error {
	now := time.Now().Round(0)
	valid := make([]*alert.Alert, 0, len(alerts))
	var errs []error
	for _, a := range alerts {
		expires := a.EndsAt.IsZero()
		if a.StartsAt.IsZero() {
			a.StartsAt = cmp.Or(a.EndsAt, now)
		}
		if expires {
			a.EndsAt = now.Add(timeout)
		}
		// An empty label is the same as no label.
		a.Labels = maps.Clone(a.Labels)
		maps.DeleteFunc(a.Labels, func(_ model.LabelName, value model.LabelValue) bool { return value == "" })
		if err := validate(a); err != nil {
			errs = append(errs, fmt.Errorf("alert %v: %w", a.Labels, err))
			continue
		}
		valid = append(valid, alert.New(a, now, expires))
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for i, a := range valid {
		// It is the same occurrence of the alert if the periods overlap. Same rule as
		// Alertmanager.
		if old := s.alerts[a.Fingerprint()]; old != nil &&
			(a.EndsAt.After(old.StartsAt) && a.EndsAt.Before(old.EndsAt) || a.StartsAt.After(old.StartsAt) && a.StartsAt.Before(old.EndsAt)) {
			a = old.Merge(a)
		}
		s.alerts[a.Fingerprint()] = a
		valid[i] = a
	}
	if s.changed != nil && len(valid) > 0 {
		s.changed(valid)
	}
	return errs
}

func validate(a model.Alert) error {
	if a.EndsAt.Before(a.StartsAt) {
		return errors.New("it ends before it starts")
	}
	if len(a.Labels) == 0 {
		return errors.New("it has no label")
	}
	for _, set := range []model.LabelSet{a.Labels, a.Annotations} {
		for name := range set {
			if name == "" || !utf8.ValidString(string(name)) {
				return fmt.Errorf("invalid name %q", name)
			}
		}
	}
	return nil
}

// Active returns the alerts that are not resolved, in a stable order. They must not be
// changed.
func (s *Store) Active() []*alert.Alert {
	now := time.Now()
	s.mu.RLock()
	defer s.mu.RUnlock()
	active := make([]*alert.Alert, 0, len(s.alerts))
	for _, a := range s.alerts {
		if !a.ResolvedAt(now) {
			active = append(active, a)
		}
	}
	slices.SortFunc(active, func(a, b *alert.Alert) int { return cmp.Compare(a.Fingerprint(), b.Fingerprint()) })
	return active
}
