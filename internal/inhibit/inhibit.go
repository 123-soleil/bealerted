// Package inhibit applies the inhibition rules: an alert mutes others while it fires, like
// in Alertmanager.
package inhibit

import (
	"sync"
	"time"

	"github.com/prometheus/alertmanager/alert"
	"github.com/prometheus/common/model"

	"github.com/bealerted/bealerted/internal/alertmanager"
)

// cleanupInterval is how often the resolved alerts are forgotten.
const cleanupInterval = 5 * time.Minute

type alerts map[model.Fingerprint]*alert.Alert

// Inhibitor knows the alerts that can mute others.
type Inhibitor struct {
	mu sync.RWMutex
	// alerts has all of them, for the rules of the next configuration.
	alerts  alerts
	rules   []rule
	cleaned time.Time
}

type rule struct {
	alertmanager.InhibitRule
	// sources are the alerts that match the source, by the values of the equal labels.
	sources map[model.Fingerprint]alerts
}

// New returns an inhibitor without alerts.
func New(rules []alertmanager.InhibitRule) *Inhibitor {
	i := &Inhibitor{alerts: alerts{}, cleaned: time.Now()}
	i.Update(rules)
	return i
}

// Update replaces the rules. The alerts remain.
func (i *Inhibitor) Update(rules []alertmanager.InhibitRule) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.rules = make([]rule, len(rules))
	for n, r := range rules {
		i.rules[n] = rule{r, map[model.Fingerprint]alerts{}}
	}
	for _, a := range i.alerts {
		i.add(a)
	}
}

// Add gives alerts, new or changed. They must not be changed afterwards.
func (i *Inhibitor) Add(list []*alert.Alert) {
	now := time.Now()
	i.mu.Lock()
	defer i.mu.Unlock()
	for _, a := range list {
		i.alerts[a.Fingerprint()] = a
		i.add(a)
	}
	if now.Sub(i.cleaned) < cleanupInterval {
		return
	}
	i.cleaned = now
	for fingerprint, a := range i.alerts {
		if a.ResolvedAt(now) {
			i.remove(fingerprint, a)
		}
	}
}

func (i *Inhibitor) add(a *alert.Alert) {
	for _, r := range i.rules {
		if r.Source.Matches(a.Labels) {
			key := r.key(a.Labels)
			if r.sources[key] == nil {
				r.sources[key] = alerts{}
			}
			r.sources[key][a.Fingerprint()] = a
		}
	}
}

func (i *Inhibitor) remove(fingerprint model.Fingerprint, a *alert.Alert) {
	delete(i.alerts, fingerprint)
	for _, r := range i.rules {
		key := r.key(a.Labels)
		delete(r.sources[key], fingerprint)
		if len(r.sources[key]) == 0 {
			delete(r.sources, key)
		}
	}
}

// key identifies the values of the equal labels. A missing label is an empty one.
func (r rule) key(set model.LabelSet) model.Fingerprint {
	equal := make(model.LabelSet, len(r.Equal))
	for _, name := range r.Equal {
		equal[model.LabelName(name)] = set[model.LabelName(name)]
	}
	return equal.Fingerprint()
}

// MutedBy returns the identifier of a firing alert that mutes the one with these labels,
// if any.
func (i *Inhibitor) MutedBy(set model.LabelSet, now time.Time) []string {
	if a := i.Source(set, now); a != nil {
		return []string{a.Fingerprint().String()}
	}
	return nil
}

// Source returns a firing alert that mutes the one with these labels, or nil.
func (i *Inhibitor) Source(set model.LabelSet, now time.Time) *alert.Alert {
	i.mu.RLock()
	defer i.mu.RUnlock()
	for _, r := range i.rules {
		if !r.Target.Matches(set) {
			continue
		}
		// Alerts that match both sides do not mute each other, nor themselves.
		both := r.Source.Matches(set)
		for _, a := range r.sources[r.key(set)] {
			if !a.ResolvedAt(now) && (!both || !r.Target.Matches(a.Labels)) {
				return a
			}
		}
	}
	return nil
}
