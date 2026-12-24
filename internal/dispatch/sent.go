package dispatch

import (
	"maps"
	"slices"
	"time"

	"github.com/prometheus/alertmanager/alert"
	"github.com/prometheus/common/model"
)

// Reason tells why a notification is due. The texts are those of Alertmanager, which the
// templates can use. It is empty if there is nothing to notify.
type Reason string

// Reasons of the notifications.
const (
	FirstNotification Reason = "first notification"
	NewAlerts         Reason = "new alerts added"
	SomeResolved      Reason = "some alerts resolved"
	AllResolved       Reason = "all alerts resolved"
	Repeat            Reason = "repeat interval elapsed"
)

// sentID identifies the notifications of a channel about a group.
type sentID struct {
	group, receiver, channel string
	index                    int
}

type fingerprints map[model.Fingerprint]struct{}

func (f fingerprints) includes(other fingerprints) bool {
	for fingerprint := range other {
		if _, exists := f[fingerprint]; !exists {
			return false
		}
	}
	return true
}

// sentState is the content of a notification.
type sentState struct {
	at, expires      time.Time
	firing, resolved fingerprints
	memory           map[string]string
}

func newSentState(alerts []*alert.Alert, now time.Time, lifetime time.Duration) sentState {
	s := sentState{at: now, expires: now.Add(lifetime), firing: fingerprints{}, resolved: fingerprints{}}
	for _, a := range alerts {
		if a.EndsAt.IsZero() {
			s.firing[a.Fingerprint()] = struct{}{}
		} else {
			s.resolved[a.Fingerprint()] = struct{}{}
		}
	}
	return s
}

// sentLog has the last notification of each channel about each group, if it had firing
// alerts.
type sentLog map[sentID]sentState

// reason compares the state of a group with what the channel knows.
func (l sentLog) reason(id sentID, state sentState, sendResolved bool, repeat time.Duration) Reason {
	last, exists := l[id]
	switch {
	case !exists || !state.at.Before(last.expires):
		if len(state.firing) > 0 {
			return FirstNotification
		}
		return ""
	case !last.firing.includes(state.firing):
		return NewAlerts
	case len(state.firing) == 0:
		return AllResolved
	case sendResolved && !last.resolved.includes(state.resolved):
		return SomeResolved
	case state.at.Sub(last.at) >= repeat:
		return Repeat
	}
	return ""
}

func (l sentLog) record(id sentID, state sentState, memory map[string]string) {
	maps.DeleteFunc(l, func(_ sentID, s sentState) bool { return !state.at.Before(s.expires) })
	if len(state.firing) == 0 {
		delete(l, id) // The next alert will be a first notification.
		return
	}
	state.memory = memory
	l[id] = state
}

// Sent is what a channel knows about a group, in a form that can be stored.
type Sent struct {
	Group     string    `json:"group"`
	Receiver  string    `json:"receiver"`
	Channel   string    `json:"channel"`
	Index     int       `json:"index"`
	At        time.Time `json:"at"`
	ExpiresAt time.Time `json:"expiresAt"`
	// Firing and Resolved are the fingerprints of the alerts of the last notification.
	Firing   []string          `json:"firing"`
	Resolved []string          `json:"resolved,omitempty"`
	Memory   map[string]string `json:"memory,omitempty"`
}

func (l sentLog) export(now time.Time) []Sent {
	list := make([]Sent, 0, len(l))
	for id, s := range l {
		if now.Before(s.expires) {
			list = append(list, Sent{
				Group: id.group, Receiver: id.receiver, Channel: id.channel, Index: id.index,
				At: s.at.Round(0), ExpiresAt: s.expires.Round(0), Firing: s.firing.export(), Resolved: s.resolved.export(), Memory: s.memory,
			})
		}
	}
	return list
}

func importSent(list []Sent) sentLog {
	l := make(sentLog, len(list))
	for _, s := range list {
		l[sentID{s.Group, s.Receiver, s.Channel, s.Index}] = sentState{
			at: s.At, expires: s.ExpiresAt, firing: importFingerprints(s.Firing), resolved: importFingerprints(s.Resolved), memory: s.Memory,
		}
	}
	return l
}

func (f fingerprints) export() []string {
	list := make([]string, 0, len(f))
	for fingerprint := range f {
		list = append(list, fingerprint.String())
	}
	slices.Sort(list)
	return list
}

func importFingerprints(list []string) fingerprints {
	f := make(fingerprints, len(list))
	for _, text := range list {
		// An invalid one is an alert that is not known: at worst, it is notified again.
		if fingerprint, err := model.ParseFingerprint(text); err == nil {
			f[fingerprint] = struct{}{}
		}
	}
	return f
}
