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

// failures has the last ones of a channel, the oldest first.
type failures struct {
	mu   sync.Mutex
	list []Failure
}

func (f *failures) add(one Failure, retention time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.list = append(recent(f.list, retention), one)
	f.list = f.list[max(0, len(f.list)-maxFailures):]
}

func (f *failures) recent(retention time.Duration) []Failure {
	f.mu.Lock()
	defer f.mu.Unlock()
	return recent(f.list, retention)
}

func recent(list []Failure, retention time.Duration) []Failure {
	oldest := time.Now().Add(-retention)
	return slices.DeleteFunc(slices.Clone(list), func(f Failure) bool { return f.At.Before(oldest) })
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
}

// Changes returns a number that increases with each failure, and when a channel works again.
func (s *Set) Changes() uint64 { return s.changes.Load() }

// Save returns the recent failures of the channels that have some.
func (s *Set) Save() []Saved {
	list := []Saved{}
	for _, c := range s.Status() {
		if c.LastError != "" || len(c.Failures) > 0 {
			list = append(list, Saved{c.Receiver, c.Channel, c.LastSent, c.LastError, c.LastErrorAt, c.Failures})
		}
	}
	return list
}

// Restore remembers the failures of a previous run that are still recent. It must be called
// before Send.
func (s *Set) Restore(list []Saved) {
	for _, one := range list {
		channel := s.channels[id{one.Receiver, one.Channel}]
		if channel == nil {
			continue // It is no longer in the configuration.
		}
		channel.failures.list = recent(one.Failures, s.retention)
		if time.Since(one.LastErrorAt) < s.retention {
			channel.last.err, channel.last.failedAt = one.LastError, one.LastErrorAt
		}
		channel.last.sentAt = one.LastSent
	}
}
