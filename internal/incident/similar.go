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

// compare returns what two alerts of the same name have in common. They are not similar without any
// common label, except if one of them has no other label than its name.
func compare(a, b map[string]string) (r Reason, similar bool) {
	r.Labels = map[string]string{}
	others := func(labels map[string]string) int {
		if _, named := labels["alertname"]; named {
			return len(labels) - 1
		}
		return len(labels)
	}
	for name, value := range a {
		if other, exists := b[name]; exists && other == value && name != "alertname" {
			r.Labels[name] = value
		}
	}
	inA, inB, common := others(a), others(b), len(r.Labels)
	r.Same = common == inA && common == inB
	r.score = 1 // For the name, and up to 1 more for the labels.
	if all := inA + inB - common; all > 0 {
		r.score += float64(common) / float64(all)
	} else {
		r.score++
	}
	return r, common > 0 || inA == 0 || inB == 0
}

// past is an alert of an incident.
type past struct {
	incident int64
	labels   map[string]string
}

// past reads the alerts of the incidents that have some names, except those of an incident.
func (s *store) past(ctx context.Context, q querier, alerts []named, except int64) (map[string][]past, error) {
	names := map[string]bool{}
	args := []any{except}
	for _, a := range alerts {
		if !names[a.name] {
			names[a.name] = true
			args = append(args, a.name)
		}
	}
	found := map[string][]past{}
	if len(names) == 0 {
		return found, nil
	}
	err := s.each(ctx, q, func(scan func(...any) error) error {
		var one past
		var name, labels string
		if err := scan(&one.incident, &name, &labels); err != nil {
			return err
		}
		found[name] = append(found[name], one)
		return json.Unmarshal([]byte(labels), &found[name][len(found[name])-1].labels)
	}, "SELECT incident_id, name, labels FROM alerts WHERE incident_id <> ? AND name IN (?"+strings.Repeat(", ?", len(names)-1)+") ORDER BY id DESC LIMIT "+strconv.Itoa(maxPast), args...)
	return found, err
}

// rank finds the incidents that are the most like some alerts. They only have their identifier.
func rank(alerts []named, found map[string][]past, most int) []*Similar {
	best := map[int64]map[string]Reason{} // The best reason for each name.
	for _, a := range alerts {
		for _, one := range found[a.name] {
			r, similar := compare(a.labels, one.labels)
			if !similar {
				continue
			}
			reasons := best[one.incident]
			if reasons == nil {
				reasons = map[string]Reason{}
				best[one.incident] = reasons
			}
			if r.score > reasons[a.name].score {
				r.Name = a.name
				reasons[a.name] = r
			}
		}
	}
	list := []*Similar{}
	for id, reasons := range best {
		one := &Similar{Incident: Incident{ID: id}, Reasons: slices.Collect(maps.Values(reasons))}
		slices.SortFunc(one.Reasons, func(a, b Reason) int {
			return cmp.Or(cmp.Compare(b.score, a.score), strings.Compare(a.Name, b.Name))
		})
		for _, r := range one.Reasons {
			one.score += r.score
		}
		list = append(list, one)
	}
	slices.SortFunc(list, func(a, b *Similar) int { return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(b.ID, a.ID)) })
	return list[:min(len(list), most)]
}

// fill reads what the page shows of the incidents.
func (s *store) fill(ctx context.Context, q querier, lists ...[]*Similar) error {
	known := map[int64]*Similar{}
	for _, list := range lists {
		for _, one := range list {
			if known[one.ID] == nil {
				i, err := s.head(ctx, q, one.ID)
				if err != nil {
					return err
				}
				first := &Similar{Incident: i}
				err = s.each(ctx, q, func(scan func(...any) error) error { return scan(&first.LastMessage) },
					"SELECT content FROM entries WHERE incident_id = ? AND kind = ? AND content <> '' ORDER BY id DESC LIMIT 1", one.ID, message)
				if err != nil {
					return err
				}
				known[one.ID] = first
			}
			one.Incident, one.LastMessage = known[one.ID].Incident, known[one.ID].LastMessage
		}
	}
	return nil
}

// similar returns the incidents that are the most like some alerts, except one.
func (s *store) similar(ctx context.Context, alerts []named, except int64) (list []*Similar, err error) {
	err = s.db.transaction(ctx, func(q querier) error {
		list, err = s.similarIn(ctx, q, alerts, except)
		return err
	})
	return list, err
}

func (s *store) similarIn(ctx context.Context, q querier, alerts []named, except int64) ([]*Similar, error) {
	found, err := s.past(ctx, q, alerts, except)
	if err != nil {
		return nil, err
	}
	list := rank(alerts, found, maxSimilar)
	return list, s.fill(ctx, q, list)
}

// similarTo returns the incidents that are the most like another one.
func (s *store) similarTo(ctx context.Context, id int64) (list []*Similar, err error) {
	err = s.db.transaction(ctx, func(q querier) error {
		if _, err := s.head(ctx, q, id); err != nil {
			return err
		}
		var alerts []named
		err := s.each(ctx, q, func(scan func(...any) error) error {
			var a named
			var labels string
			if err := scan(&a.name, &labels); err != nil {
				return err
			}
			alerts = append(alerts, a)
			return json.Unmarshal([]byte(labels), &alerts[len(alerts)-1].labels)
		}, "SELECT name, labels FROM alerts WHERE incident_id = ? ORDER BY id LIMIT "+strconv.Itoa(maxAlerts), id)
		if err != nil {
			return err
		}
		list, err = s.similarIn(ctx, q, alerts, id)
		return err
	})
	return list, err
}

// similarToEach returns the incident that is the most like each alert, by the key of the alert.
func (s *store) similarToEach(ctx context.Context, alerts []named) (byKey map[string]*Similar, err error) {
	byKey = map[string]*Similar{}
	err = s.db.transaction(ctx, func(q querier) error {
		found, err := s.past(ctx, q, alerts, 0)
		if err != nil {
			return err
		}
		var all []*Similar
		for _, a := range alerts {
			if list := rank([]named{a}, found, 1); len(list) > 0 {
				byKey[a.key] = list[0]
				all = append(all, list[0])
			}
		}
		return s.fill(ctx, q, all)
	})
	return byKey, err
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
