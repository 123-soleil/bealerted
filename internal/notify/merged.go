package notify

import (
	"cmp"
	"slices"
	"sync"
	"time"

	"github.com/bealerted/bealerted/internal/relabel"
)

// labeled is an alert with its new labels.
type labeled struct {
	// original identifies the alert, whatever its new labels.
	original string
	// tenant identifies the headers: Alertmanager does not merge alerts that have others.
	tenant string
	Alert
}

// merged follows the alerts that relabeling makes identical, for example once the name of
// a replica is removed. They are a single alert for those that receive them, so its end
// must wait for the last one.
type merged struct {
	mu sync.Mutex
	// firing has, for the labels of each alert sent, when each original one expires.
	firing  map[string]map[string]time.Time
	cleaned time.Time
}

// add returns the alerts to send, one for each set of labels.
func (m *merged) add(alerts []labeled) []labeled {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	if m.firing == nil {
		m.firing = map[string]map[string]time.Time{}
	}
	if now.Sub(m.cleaned).Abs() > time.Minute {
		for key := range m.firing {
			m.clean(key, now)
		}
		m.cleaned = now
	}

	groups := map[string][]labeled{}
	for _, alert := range alerts {
		key := alert.tenant + relabel.Key(alert.Labels)
		groups[key] = append(groups[key], alert)
		if alert.EndsAt.After(now) {
			if m.firing[key] == nil {
				m.firing[key] = map[string]time.Time{}
			}
			m.firing[key][alert.original] = alert.EndsAt
		} else {
			delete(m.firing[key], alert.original)
		}
	}
	list := make([]labeled, 0, len(groups))
	for key, group := range groups {
		m.clean(key, now)
		// A firing alert first, always the same one: the text does not change each time.
		first := slices.MinFunc(group, func(a, b labeled) int {
			if a, b := a.EndsAt.After(now), b.EndsAt.After(now); a != b {
				if a {
					return -1
				}
				return 1
			}
			return cmp.Or(a.StartsAt.Compare(b.StartsAt), b.EndsAt.Compare(a.EndsAt), cmp.Compare(a.original, b.original))
		})
		if first.EndsAt.After(now) || len(m.firing[key]) == 0 {
			list = append(list, first)
		}
	}
	return list
}

// clean forgets the alerts without news.
func (m *merged) clean(key string, now time.Time) {
	for original, expires := range m.firing[key] {
		if !expires.After(now) {
			delete(m.firing[key], original)
		}
	}
	if len(m.firing[key]) == 0 {
		delete(m.firing, key)
	}
}

func (m *merged) adopt(old *merged) {
	old.mu.Lock()
	firing := old.firing
	old.firing = nil
	old.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.firing == nil {
		m.firing = firing
	}
}
