// Package simulate tells who would be notified of an alert, without sending anything. It uses
// the routes as the notifications do.
package simulate

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/prometheus/alertmanager/pkg/labels"
	"github.com/prometheus/alertmanager/timeinterval"
	"github.com/prometheus/common/model"

	"github.com/bealerted/bealerted/internal/alertmanager"
)

// Result is what happens to an alert.
type Result struct {
	Labels model.LabelSet `json:"labels"`
	At     time.Time      `json:"at"`
	// Notified are the receivers that get a notification, each one once.
	Notified []string `json:"notified"`
	// SilencedBy and InhibitedBy mute the alert for all the receivers.
	SilencedBy  []Silence        `json:"silencedBy"`
	InhibitedBy []model.LabelSet `json:"inhibitedBy"`
	// Routes are those that the alert follows, in the order of the configuration.
	Routes []Route `json:"routes"`
}

// Silence is a silence that mutes the alert.
type Silence struct {
	ID        string    `json:"id"`
	CreatedBy string    `json:"createdBy"`
	Comment   string    `json:"comment"`
	EndsAt    time.Time `json:"endsAt"`
}

// Route is a route that the alert follows.
type Route struct {
	Receiver string   `json:"receiver"`
	Channels []string `json:"channels"`
	// Fallbacks are the receivers used, one after the other, when a channel of the previous one
	// fails.
	Fallbacks []string `json:"fallbacks,omitempty"`
	// Path has the matchers of each route from the first one, which has none, to this one.
	Path        []string       `json:"path"`
	GroupLabels model.LabelSet `json:"groupLabels"`
	// The waits are in seconds.
	GroupWait      float64 `json:"groupWait"`
	GroupInterval  float64 `json:"groupInterval"`
	RepeatInterval float64 `json:"repeatInterval"`
	// MutedBy has the time intervals that mute the route.
	MutedBy []string `json:"mutedBy"`
}

// Run follows the routes with the labels of an alert, at some time.
func Run(c *alertmanager.Config, set model.LabelSet, at time.Time) Result {
	result := Result{Labels: set, At: at, Notified: []string{}, SilencedBy: []Silence{}, InhibitedBy: []model.LabelSet{}, Routes: []Route{}}
	paths := map[*alertmanager.Route][]string{}
	var walk func(r *alertmanager.Route, path []string)
	walk = func(r *alertmanager.Route, path []string) {
		paths[r] = path
		for _, child := range r.Routes {
			walk(child, append(slices.Clone(path), child.Matchers.String()))
		}
	}
	walk(c.Route, []string{})
	intervals := timeinterval.NewIntervener(c.TimeIntervals)
	for _, r := range c.Route.Match(set) {
		one := Route{
			Receiver: r.Receiver, Channels: []string{}, Path: paths[r], GroupLabels: r.GroupLabels(set),
			GroupWait: r.GroupWait.Seconds(), GroupInterval: r.GroupInterval.Seconds(), RepeatInterval: r.RepeatInterval.Seconds(),
			MutedBy: append([]string{}, r.MutedBy(intervals, at)...),
		}
		for _, channel := range c.Receiver(r.Receiver).Channels() {
			one.Channels = append(one.Channels, channel.String())
		}
		for _, fallback := range c.Fallbacks(r.Receiver)[1:] {
			one.Fallbacks = append(one.Fallbacks, fallback.Name)
		}
		if len(one.Channels) > 0 && len(one.MutedBy) == 0 && !slices.Contains(result.Notified, r.Receiver) {
			result.Notified = append(result.Notified, r.Receiver)
		}
		result.Routes = append(result.Routes, one)
	}
	return result
}

// Mute adds what mutes the alert: nobody is notified.
func (r *Result) Mute(silences []Silence, inhibitors []model.LabelSet) {
	r.SilencedBy, r.InhibitedBy = append(r.SilencedBy, silences...), append(r.InhibitedBy, inhibitors...)
	if len(r.SilencedBy)+len(r.InhibitedBy) > 0 {
		r.Notified = []string{}
	}
}

// Labels makes the labels of an alert from matchers such as team="db". Like for a real
// alert, an empty label is the same as none.
func Labels(matchers labels.Matchers) (model.LabelSet, error) {
	set, seen := model.LabelSet{}, map[string]bool{}
	for _, m := range matchers {
		switch {
		case m.Type != labels.MatchEqual:
			return nil, fmt.Errorf("%s is not a label: an alert has exact values, with =", m)
		case seen[m.Name]:
			return nil, fmt.Errorf("the label %q is given twice", m.Name)
		case !model.UTF8Validation.IsValidLabelName(m.Name):
			return nil, fmt.Errorf("invalid label name %q", m.Name)
		case !model.LabelValue(m.Value).IsValid():
			return nil, fmt.Errorf("invalid value %q of the label %q", m.Value, m.Name)
		}
		if seen[m.Name] = true; m.Value != "" {
			set[model.LabelName(m.Name)] = model.LabelValue(m.Value)
		}
	}
	if len(set) == 0 {
		return nil, errors.New("an alert needs at least one label")
	}
	return set, nil
}
