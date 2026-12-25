package status

import (
	"slices"
	"time"

	"github.com/prometheus/alertmanager/pkg/labels"

	"github.com/bealerted/bealerted/internal/watch"
)

// The states of a product.
const (
	Operational = "operational"
	Degraded    = "degraded"
	Unavailable = "unavailable"
	// Unknown is when a server does not answer and no alert tells more. The page never says that
	// all is well during an outage of bealerted.
	Unknown = "unknown"
)

// worst has the states, the worst one first.
var worst = []string{Unavailable, Degraded, Unknown, Operational}

// result is the state of a product, and why.
type result struct {
	state string
	// since is when the first alert that explains the state started, or when the server stopped
	// to answer. It may be zero.
	since time.Time
	// cause is for the logs only, never for the customers.
	cause string
}

// evaluate only depends on what the servers tell and on the time: a restart changes nothing, and
// several instances agree.
//
// Muted alerts count: a silence, an inhibition or a time interval stops the notifications, not the
// problem of the customers.
func (p *Product) evaluate(state watch.State, now time.Time) result {
	// seen is when the alerts of each server were true for the last time.
	seen := map[string]time.Time{}
	doubt := result{state: Operational}
	for _, s := range state.Servers {
		if len(p.Servers) > 0 && !slices.Contains(p.Servers, s.Name) {
			continue
		}
		if s.State == "up" {
			seen[s.Name] = now
			continue
		}
		if !s.ReadAt.IsZero() {
			seen[s.Name] = s.ReadAt
			if now.Sub(s.FailedAt) < p.Delay {
				continue // As for an alert, a short outage changes nothing.
			}
		}
		if doubt.state == Operational || s.FailedAt.Before(doubt.since) {
			doubt = result{Unknown, s.FailedAt, "server " + s.Name}
		}
	}
	for _, level := range []struct {
		state      string
		conditions []labels.Matchers
	}{{Unavailable, p.Unavailable}, {Degraded, p.Degraded}} {
		found := result{state: level.state}
		for _, a := range state.Alerts {
			if !p.lasts(a, seen) || !slices.ContainsFunc(level.conditions, a.Matches) {
				continue
			}
			if found.cause == "" || a.StartsAt.Before(found.since) {
				found.since, found.cause = a.StartsAt, "alert "+watch.OneLine(a.Labels["alertname"])
			}
		}
		if found.cause != "" {
			return found
		}
	}
	return doubt
}

// lasts tells whether one of the servers of the product saw the alert for long enough. What
// happens after a server stops to answer is not known: that time does not count.
func (p *Product) lasts(a *watch.Alert, seen map[string]time.Time) bool {
	return slices.ContainsFunc(a.Servers, func(s watch.AlertServer) bool {
		at, exists := seen[s.Name]
		return exists && at.Sub(a.StartsAt) >= p.Delay
	})
}

// calm tells whether nothing points to a problem, not even a recent alert or a short outage of a
// server. This is more than being operational.
func (p *Product) calm(state watch.State) bool {
	seen := map[string]bool{}
	for _, s := range state.Servers {
		if len(p.Servers) > 0 && !slices.Contains(p.Servers, s.Name) {
			continue
		}
		if s.State != "up" {
			return false
		}
		seen[s.Name] = true
	}
	return !slices.ContainsFunc(state.Alerts, func(a *watch.Alert) bool {
		return slices.ContainsFunc(a.Servers, func(s watch.AlertServer) bool { return seen[s.Name] }) &&
			(slices.ContainsFunc(p.Unavailable, a.Matches) || slices.ContainsFunc(p.Degraded, a.Matches))
	})
}
