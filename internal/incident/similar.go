package incident

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/bealerted/bealerted/internal/watch"
)

const (
	// maxPast is how many alerts of the past are compared, the most recent ones.
	maxPast = 5000
	// maxSimilar is how many incidents are proposed.
	maxSimilar = 5
)

// Similar is an incident that had alerts like others, with the reasons.
type Similar struct {
	Incident
	Reasons []Reason `json:"reasons"`
	// LastMessage is the last text of its log, which often tells the solution.
	LastMessage string `json:"lastMessage"`
	score       float64
}

// Reason is an alert that both have.
type Reason struct {
	Name string `json:"name"`
	// Same tells that all the labels are the same.
	Same bool `json:"same"`
	// Labels are those that both alerts have, without the name.
	Labels map[string]string `json:"labels"`
	score  float64
}

// named is an alert to compare.
type named struct {
	key, name string
	labels    map[string]string
}

// past is an alert of an incident.
type past struct {
	incident int64
	labels   map[string]string
	pairs    []int
}

// numbers gives a number to each label with its value. During a storm, millions of alerts are
// compared: this is much faster with numbers in order than with texts.
type numbers map[[2]string]int

func (n numbers) of(labels map[string]string) []int {
	list := make([]int, 0, len(labels))
	for name, value := range labels {
		if name == "alertname" {
			continue
		}
		pair := [2]string{name, value}
		if _, exists := n[pair]; !exists {
			n[pair] = len(n)
		}
		list = append(list, n[pair])
	}
	slices.Sort(list)
	return list
}

// compare tells how much two alerts of the same name have in common, or 0 if they are not similar:
// without any common label, except if one of them has no other label than its name.
func compare(a, b []int) float64 {
	common := 0
	for i, j := 0, 0; i < len(a) && j < len(b); {
		switch {
		case a[i] == b[j]:
			common++
			i++
			j++
		case a[i] < b[j]:
			i++
		default:
			j++
		}
	}
	if common == 0 && len(a) > 0 && len(b) > 0 {
		return 0
	}
	// 1 for the name, and up to 1 more for the labels.
	if all := len(a) + len(b) - common; all > 0 {
		return 1 + float64(common)/float64(all)
	}
	return 2
}

// reason tells what two similar alerts have in common.
func reason(name string, score float64, a, b map[string]string) Reason {
	r := Reason{Name: name, Labels: map[string]string{}, score: score, Same: score == 2}
	for name, value := range a {
		if other, exists := b[name]; exists && other == value && name != "alertname" {
			r.Labels[name] = value
		}
	}
	return r
}

// past reads the alerts of the incidents that have some names, except those of an incident.
func (s *store) past(ctx context.Context, alerts []named, except int64) (map[string][]past, numbers, error) {
	names := map[string]bool{}
	args := []any{except}
	for _, a := range alerts {
		if !names[a.name] {
			names[a.name] = true
			args = append(args, a.name)
		}
	}
	found, known := map[string][]past{}, numbers{}
	if len(names) == 0 {
		return found, known, nil
	}
	err := s.each(ctx, s.db, func(scan func(...any) error) error {
		var one past
		var name, labels string
		if err := scan(&one.incident, &name, &labels); err != nil {
			return err
		}
		err := json.Unmarshal([]byte(labels), &one.labels)
		one.pairs = known.of(one.labels)
		found[name] = append(found[name], one)
		return err
	}, "SELECT incident_id, name, labels FROM alerts WHERE incident_id <> ? AND name IN (?"+strings.Repeat(", ?", len(names)-1)+") ORDER BY id DESC LIMIT "+strconv.Itoa(maxPast), args...)
	return found, known, err
}

// rank finds the incidents that are the most like some alerts. They only have their identifier.
func rank(ctx context.Context, known numbers, alerts []named, found map[string][]past) ([]*Similar, error) {
	type match struct {
		score float64
		a     *named
		b     *past
	}
	best := map[int64]map[string]match{} // The best match for each name.
	for i := range alerts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		a := &alerts[i]
		pairs := known.of(a.labels)
		for j := range found[a.name] {
			one := &found[a.name][j]
			score := compare(pairs, one.pairs)
			if score == 0 {
				continue
			}
			matches := best[one.incident]
			if matches == nil {
				matches = map[string]match{}
				best[one.incident] = matches
			}
			if score > matches[a.name].score {
				matches[a.name] = match{score, a, one}
			}
		}
	}
	list := []*Similar{}
	for id, matches := range best {
		one := &Similar{Incident: Incident{ID: id}}
		for _, name := range slices.Sorted(maps.Keys(matches)) { // In order: the sum of the scores is always the same.
			one.score += matches[name].score
		}
		list = append(list, one)
	}
	slices.SortFunc(list, func(a, b *Similar) int { return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(b.ID, a.ID)) })
	list = list[:min(len(list), maxSimilar)]
	for _, one := range list {
		for name, m := range best[one.ID] {
			one.Reasons = append(one.Reasons, reason(name, m.score, m.a.labels, m.b.labels))
		}
		slices.SortFunc(one.Reasons, func(a, b Reason) int {
			return cmp.Or(cmp.Compare(b.score, a.score), strings.Compare(a.Name, b.Name))
		})
	}
	return list, nil
}

// fill reads what the page shows of the incidents.
func (s *store) fill(ctx context.Context, list []*Similar) error {
	known := map[int64]*Similar{}
	for _, one := range list {
		if known[one.ID] == nil {
			i, err := s.head(ctx, s.db, one.ID)
			if err != nil {
				return err
			}
			first := &Similar{Incident: i}
			err = s.each(ctx, s.db, func(scan func(...any) error) error { return scan(&first.LastMessage) },
				"SELECT content FROM entries WHERE incident_id = ? AND kind = ? AND content <> '' ORDER BY id DESC LIMIT 1", one.ID, message)
			if err != nil {
				return err
			}
			known[one.ID] = first
		}
		one.Incident, one.LastMessage = known[one.ID].Incident, known[one.ID].LastMessage
	}
	return nil
}

// similar returns the incidents that are the most like some alerts, except one. The comparisons are
// not in a transaction: SQLite can only do one at a time, and the others would wait.
func (s *store) similar(ctx context.Context, alerts []named, except int64) ([]*Similar, error) {
	found, known, err := s.past(ctx, alerts, except)
	if err != nil {
		return nil, err
	}
	list, err := rank(ctx, known, alerts, found)
	if err != nil {
		return nil, err
	}
	return list, s.fill(ctx, list)
}

// similarTo returns the incidents that are the most like another one.
func (s *store) similarTo(ctx context.Context, id int64) ([]*Similar, error) {
	if _, err := s.head(ctx, s.db, id); err != nil {
		return nil, err
	}
	var alerts []named
	err := s.each(ctx, s.db, func(scan func(...any) error) error {
		var a named
		var labels string
		if err := scan(&a.name, &labels); err != nil {
			return err
		}
		alerts = append(alerts, a)
		return json.Unmarshal([]byte(labels), &alerts[len(alerts)-1].labels)
	}, "SELECT name, labels FROM alerts WHERE incident_id = ? ORDER BY id LIMIT "+strconv.Itoa(maxAlerts), id)
	if err != nil {
		return nil, err
	}
	return s.similar(ctx, alerts, id)
}

// closest keeps only the best match for a single alert. As in rank, a tie
// goes to the higher incident ID, then to the first alert in that incident.
func closest(a named, pairs []int, history []past) *Similar {
	var best *past
	var score float64
	for i := range history {
		one := &history[i]
		if n := compare(pairs, one.pairs); n > score || (n == score && best != nil && one.incident > best.incident) {
			best, score = one, n
		}
	}
	if best == nil {
		return nil
	}
	return &Similar{Incident: Incident{ID: best.incident}, score: score, Reasons: []Reason{reason(a.name, score, a.labels, best.labels)}}
}

// similarToEach returns the incident that is the most like each alert, by the key of the alert.
func (s *store) similarToEach(ctx context.Context, alerts []named) (map[string]*Similar, error) {
	found, known, err := s.past(ctx, alerts, 0)
	if err != nil {
		return nil, err
	}
	byKey := map[string]*Similar{}
	var all []*Similar
	for _, a := range alerts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if one := closest(a, known.of(a.labels), found[a.name]); one != nil {
			byKey[a.key] = one
			all = append(all, one)
		}
	}
	return byKey, s.fill(ctx, all)
}

func newNamed(a *watch.Alert) named { return named{a.ID, alertName(a.Labels), a.Labels} }

// similar answers for the current alerts whose keys are given.
func (s *service) similar(ctx context.Context, r *http.Request) (any, error) {
	keys := r.URL.Query()["alert"]
	if len(keys) == 0 || len(keys) > maxAlerts {
		return nil, invalid("want from 1 to %d alerts", maxAlerts)
	}
	var alerts []named
	for _, a := range s.current().Alerts {
		if slices.Contains(keys, a.ID) {
			alerts = append(alerts, newNamed(a))
		}
	}
	return s.store.similar(ctx, alerts, 0)
}

// similarAlerts answers for all the current alerts without an incident. If there are too many, the
// less serious ones are left out.
func (s *service) similarAlerts(ctx context.Context, _ *http.Request) (any, error) {
	opened, err := s.store.opened(ctx)
	if err != nil {
		return nil, err
	}
	var alerts []named
	for _, a := range s.current().Alerts {
		if opened[a.ID] == 0 && len(alerts) < maxAlerts {
			alerts = append(alerts, newNamed(a))
		}
	}
	return s.store.similarToEach(ctx, alerts)
}
