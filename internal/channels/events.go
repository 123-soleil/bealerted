package channels

import (
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/common/model"
)

// maxFailures is how many failures are kept for each channel.
const maxFailures = 100

// Failure is a notification that could not be sent, or not at once.
type Failure struct {
	At time.Time `json:"at"`
	// Error is the one of the last attempt that failed. It may name a server, without the
	// rest of its address, which may be a secret.
	Error string `json:"error"`
	// Lost tells that nobody got the notification. Otherwise, another attempt succeeded.
	Lost bool `json:"lost"`
	// Attempts is zero if the message could not be written.
	Attempts int `json:"attempts"`
	// Labels are those of the group, and Alerts the number of its alerts.
	Labels model.LabelSet `json:"labels"`
	Alerts int            `json:"alerts"`
}

// Hour has the results of the notifications of an hour. A busy channel sends thousands of them:
// only their numbers are kept.
type Hour struct {
	// At is the start of the hour in UTC.
	At time.Time `json:"at"`
	// Sent includes those that needed several attempts. Lost counts the others.
	Sent int `json:"sent"`
	Lost int `json:"lost"`
}

// events has what a channel did recently, the oldest first.
type events struct {
	mu       sync.Mutex
	failures []Failure
	hours    []Hour
}

// add counts a notification. The failure is nil if it was sent at once.
func (e *events) add(sent bool, failure *Failure, retention time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now().UTC().Truncate(time.Hour)
	if len(e.hours) == 0 || e.hours[len(e.hours)-1].At.Before(now) {
		e.hours = append(recentHours(e.hours, retention), Hour{At: now})
	}
	last := &e.hours[len(e.hours)-1]
	if sent {
		last.Sent++
	} else {
		last.Lost++
	}
	if failure != nil {
		e.failures = append(recentFailures(e.failures, retention), *failure)
		e.failures = e.failures[max(0, len(e.failures)-maxFailures):]
	}
}

func (e *events) recent(retention time.Duration) ([]Failure, []Hour) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return recentFailures(e.failures, retention), recentHours(e.hours, retention)
}

func recentFailures(list []Failure, retention time.Duration) []Failure {
	oldest := time.Now().Add(-retention)
	return slices.DeleteFunc(slices.Clone(list), func(f Failure) bool { return f.At.Before(oldest) })
}

func recentHours(list []Hour, retention time.Duration) []Hour {
	oldest := time.Now().Add(-retention)
	return slices.DeleteFunc(slices.Clone(list), func(h Hour) bool { return !h.At.Add(time.Hour).After(oldest) })
}

// last has the last results of a channel.
type last struct {
	changes *atomic.Uint64

	mu     sync.Mutex
	sentAt time.Time
	// err is empty if the last attempt succeeded.
	err      string
	failedAt time.Time
}

func (l *last) success() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != "" {
		l.changes.Add(1)
	}
	l.sentAt, l.err, l.failedAt = time.Now().Round(0), "", time.Time{}
}

func (l *last) failure(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.err, l.failedAt = err.Error(), time.Now().Round(0)
	l.changes.Add(1)
}

// Saved is what a restart must not lose about a channel.
type Saved struct {
	Receiver    string    `json:"receiver"`
	Channel     string    `json:"channel"`
	LastSent    time.Time `json:"lastSent,omitzero"`
	LastError   string    `json:"lastError,omitempty"`
	LastErrorAt time.Time `json:"lastErrorAt,omitzero"`
	Failures    []Failure `json:"failures,omitempty"`
	Hours       []Hour    `json:"hours,omitempty"`
}

// Changes returns a number that increases with each failure, and when a channel works again.
func (s *Set) Changes() uint64 { return s.changes.Load() }

// Notifications returns a number that increases with each notification.
func (s *Set) Notifications() uint64 { return s.notifications.Load() }

// Save returns the recent results of the channels that have some.
func (s *Set) Save() []Saved {
	list := []Saved{}
	for _, c := range s.Status() {
		if c.LastError != "" || len(c.Failures)+len(c.Hours) > 0 {
			list = append(list, Saved{c.Receiver, c.Channel, c.LastSent, c.LastError, c.LastErrorAt, c.Failures, c.Hours})
		}
	}
	return list
}

// Restore remembers the results of a previous run that are still recent. It must be called
// before Send.
func (s *Set) Restore(list []Saved) {
	for _, one := range list {
		channel := s.channels[id{one.Receiver, one.Channel}]
		if channel == nil {
			continue // It is no longer in the configuration.
		}
		channel.events.failures, channel.events.hours = recentFailures(one.Failures, s.retention), recentHours(one.Hours, s.retention)
		if time.Since(one.LastErrorAt) < s.retention {
			channel.last.err, channel.last.failedAt = one.LastError, one.LastErrorAt
		}
		channel.last.sentAt = one.LastSent
	}
}
