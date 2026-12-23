// Package evaluation evaluates alerting rules at regular intervals and keeps the
// state of their alerts.
package evaluation

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bealerted/bealerted/internal/datasource"
	"github.com/bealerted/bealerted/internal/rules"
)

// State is the state of an alert.
type State string

// States of an alert. An alert that is neither pending, firing nor resolved does
// not exist.
const (
	Pending  State = "pending"
	Firing   State = "firing"
	Resolved State = "resolved"
)

// resolvedRetention is how long resolved alerts are kept, so that their
// resolution can be sent several times. Same duration as Prometheus and vmalert.
const resolvedRetention = 15 * time.Minute

// Alert is an alert produced by a rule. It is identified by its labels.
type Alert struct {
	Labels map[string]string
	// Annotations are those of the rule. Templates are not expanded yet.
	Annotations map[string]string
	State       State
	// Value is the last value of the expression.
	Value float64
	// ActiveAt is when the expression started to match.
	ActiveAt time.Time
	// FiredAt is when the alert started to fire. Zero if it has not.
	FiredAt time.Time
	// KeepFiringSince is when the expression stopped to match, for an alert that
	// keeps firing because of keep_firing_for. Zero otherwise.
	KeepFiringSince time.Time
	// ResolvedAt is when the alert was resolved. Zero if it is not.
	ResolvedAt time.Time
}

// Change is a change of state. From is empty for a new alert, To is empty for a
// pending alert that disappeared.
type Change struct {
	Alert    Alert
	From, To State
}

// Querier evaluates expressions. *datasource.Client implements it.
type Querier interface {
	Query(ctx context.Context, q datasource.Query) (datasource.Result, error)
}

// AlertingRule evaluates an alerting rule. It can be used concurrently, but
// evaluations must not overlap.
type AlertingRule struct {
	rule   rules.Rule
	labels map[string]string
	limit  int

	mu     sync.Mutex
	alerts map[string]Alert
}

// NewAlertingRule returns a rule of a group, without any alert.
func NewAlertingRule(group *rules.Group, rule rules.Rule) *AlertingRule {
	labels := maps.Clone(group.Labels)
	if labels == nil {
		labels = map[string]string{}
	}
	maps.Copy(labels, rule.Labels)
	// They identify the rule, so they cannot be changed.
	labels["alertname"] = rule.Alert
	labels["alertgroup"] = group.Name
	r := &AlertingRule{rule: rule, labels: labels, alerts: map[string]Alert{}}
	if group.Limit != nil {
		r.limit = *group.Limit
	}
	return r
}

// Name returns the name of the alert.
func (r *AlertingRule) Name() string { return r.rule.Alert }

// Alerts returns the current alerts, sorted by labels.
func (r *AlertingRule) Alerts() []Alert {
	r.mu.Lock()
	defer r.mu.Unlock()
	alerts := make([]Alert, 0, len(r.alerts))
	for _, key := range slices.Sorted(maps.Keys(r.alerts)) {
		alerts = append(alerts, r.alerts[key])
	}
	return alerts
}

// Eval updates the alerts with the result of the expression at the given time.
//
// If it returns an error, the alerts are unchanged: a data source that is not
// available must not resolve alerts. In the same way, a partial result can start
// alerts but not end them.
func (r *AlertingRule) Eval(at time.Time, result datasource.Result) ([]Change, error) {
	active := make(map[string]Alert, len(result.Samples))
	for _, sample := range result.Samples {
		labels := r.alertLabels(sample.Labels)
		key := labelsKey(labels)
		if _, ok := active[key]; ok {
			return nil, fmt.Errorf("several series give the same alert %v: they only differ by a label that is removed or replaced", labels)
		}
		active[key] = Alert{Labels: labels, Annotations: r.rule.Annotations, State: Pending, Value: sample.Value, ActiveAt: at}
	}

	// Only this function changes the alerts, and it does not run concurrently.
	r.mu.Lock()
	next := maps.Clone(r.alerts)
	r.mu.Unlock()

	var changes []Change
	for key, seen := range active {
		alert, ok := next[key]
		from := alert.State
		if !ok || alert.State == Resolved {
			alert, from = seen, ""
		}
		alert.Value = seen.Value
		alert.KeepFiringSince = time.Time{}
		if alert.State == Pending && at.Sub(alert.ActiveAt) >= r.rule.For {
			alert.State, alert.FiredAt = Firing, at
		}
		next[key] = alert
		if alert.State != from {
			changes = append(changes, Change{Alert: alert, From: from, To: alert.State})
		}
	}
	for key, alert := range next {
		if _, ok := active[key]; ok {
			continue
		}
		if alert.State == Resolved {
			if at.Sub(alert.ResolvedAt) > resolvedRetention {
				delete(next, key)
			}
			continue
		}
		if result.Partial {
			continue
		}
		if alert.State == Pending {
			delete(next, key)
			changes = append(changes, Change{Alert: alert, From: Pending})
			continue
		}
		if alert.KeepFiringSince.IsZero() {
			alert.KeepFiringSince = at
		}
		if at.Sub(alert.KeepFiringSince) >= r.rule.KeepFiringFor {
			alert.State, alert.ResolvedAt, alert.KeepFiringSince = Resolved, at, time.Time{}
			changes = append(changes, Change{Alert: alert, From: Firing, To: Resolved})
		}
		next[key] = alert
	}

	if count := countActive(next); r.limit > 0 && count > r.limit {
		return nil, fmt.Errorf("the rule gives %d alerts, more than the limit of %d", count, r.limit)
	}
	r.mu.Lock()
	r.alerts = next
	r.mu.Unlock()
	slices.SortFunc(changes, func(a, b Change) int {
		return cmp.Compare(labelsKey(a.Alert.Labels), labelsKey(b.Alert.Labels))
	})
	return changes, nil
}

func countActive(alerts map[string]Alert) int {
	count := 0
	for _, alert := range alerts {
		if alert.State != Resolved {
			count++
		}
	}
	return count
}

// alertLabels returns the labels of the alert for a series. As in vmalert, a
// label of the series that the rule replaces is kept with the prefix exported_,
// and an empty label of the rule removes the one of the series.
func (r *AlertingRule) alertLabels(series map[string]string) map[string]string {
	labels := maps.Clone(series)
	if labels == nil {
		labels = map[string]string{}
	}
	// They describe the metric, not the alert.
	for _, name := range []string{"__name__", "__type__", "__unit__"} {
		delete(labels, name)
	}
	for name, value := range r.labels {
		if value == "" {
			delete(labels, name)
			continue
		}
		if old := series[name]; old != "" && old != value {
			labels["exported_"+name] = old
		}
		labels[name] = value
	}
	// An empty label is the same as no label.
	maps.DeleteFunc(labels, func(_, value string) bool { return value == "" })
	return labels
}

// labelsKey returns a string that identifies a set of labels.
func labelsKey(labels map[string]string) string {
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(labels)) {
		fmt.Fprintf(&b, "%q=%q,", name, labels[name])
	}
	return b.String()
}
