package incident

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strconv"
	"time"
)

const (
	// maxPublic is how many incidents and maintenances the public content has, the open ones first,
	// then the newest ones.
	maxPublic = 100
	// publicHistory is how long the resolved incidents stay in it, by default.
	publicHistory = 7 * 24 * time.Hour
)

// Public is all that the customers can know, for ba-status: what was written for them, and nothing
// about the team or the alerts.
type Public struct {
	// Incidents are those with a public message, the newest first.
	Incidents []PublicIncident `json:"incidents"`
	// Maintenances are those with a public title that are not over, the first to start first.
	Maintenances []PublicMaintenance `json:"maintenances"`
}

// PublicIncident is an incident for the customers.
type PublicIncident struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
	// Status is the one of the last public message: a later change was not announced. Only the
	// end of the incident is always there.
	Status     string    `json:"status"`
	ResolvedAt time.Time `json:"resolvedAt,omitzero"`
	// Messages have the oldest first.
	Messages []PublicMessage `json:"messages"`
}

// PublicMessage is a public message, with the status that the incident had.
type PublicMessage struct {
	At     time.Time `json:"at"`
	Status string    `json:"status"`
	Text   string    `json:"text"`
}

// PublicMaintenance is a maintenance for the customers.
type PublicMaintenance struct {
	ID       int64     `json:"id"`
	Title    string    `json:"title"`
	Text     string    `json:"text"`
	StartsAt time.Time `json:"startsAt"`
	EndsAt   time.Time `json:"endsAt"`
}

func (s *service) public(ctx context.Context, r *http.Request) (any, error) {
	now := time.Now()
	since := now.Add(-publicHistory)
	if text := r.URL.Query().Get("since"); text != "" {
		var err error
		if since, err = time.Parse(time.RFC3339, text); err != nil {
			return nil, invalid("since must be a date such as 2026-01-31T10:00:00Z")
		}
	}
	return s.store.public(ctx, now, since)
}

// public returns the open incidents, those that are resolved since a time, and the maintenances.
func (s *store) public(ctx context.Context, now, since time.Time) (*Public, error) {
	p := &Public{Incidents: []PublicIncident{}, Maintenances: []PublicMaintenance{}}
	err := s.db.transaction(ctx, func(q querier) error {
		places, resolvedAt := map[int64]int{}, map[int64]int64{}
		err := s.each(ctx, q, func(scan func(...any) error) error {
			var i PublicIncident
			var end int64
			err := scan(&i.ID, &i.Title, &end)
			resolvedAt[i.ID] = end
			p.Incidents = append(p.Incidents, i)
			return err
		}, "SELECT i.id, i.public_title, i.resolved_at FROM incidents i WHERE i.public_title <> '' AND (i.status <> ? OR i.resolved_at >= ?)"+
			" AND EXISTS (SELECT 1 FROM entries e WHERE e.incident_id = i.id AND e.public = 1) ORDER BY CASE WHEN i.status = ? THEN 1 ELSE 0 END, i.id DESC LIMIT "+strconv.Itoa(maxPublic), resolved, millis(since), resolved)
		if err != nil {
			return err
		}
		slices.SortFunc(p.Incidents, func(a, b PublicIncident) int { return cmp.Compare(b.ID, a.ID) })
		for place, i := range p.Incidents {
			places[i.ID] = place
		}
		if n := len(p.Incidents); n > 0 {
			status := map[int64]string{}
			err = s.each(ctx, q, func(scan func(...any) error) error {
				var id, at int64
				var m PublicMessage
				var public int
				if err := scan(&id, &at, &m.Text, &public, &m.Status); err != nil {
					return err
				}
				m.Status, m.At = cmp.Or(m.Status, status[id]), fromMillis(at)
				status[id] = m.Status
				if place, exists := places[id]; exists && public != 0 {
					i := &p.Incidents[place]
					i.Status, i.ResolvedAt = m.Status, time.Time{}
					if m.Status == resolved {
						i.ResolvedAt = m.At
					}
					i.Messages = append(i.Messages, m)
				}
				return nil
			}, "SELECT incident_id, at, content, public, status FROM entries WHERE incident_id BETWEEN ? AND ? AND (public = 1 OR status <> '') ORDER BY id", p.Incidents[n-1].ID, p.Incidents[0].ID)
			if err != nil {
				return err
			}
		}
		for i := range p.Incidents {
			if end := resolvedAt[p.Incidents[i].ID]; end != 0 {
				p.Incidents[i].Status, p.Incidents[i].ResolvedAt = resolved, fromMillis(end)
			}
		}
		return s.each(ctx, q, func(scan func(...any) error) error {
			var m PublicMaintenance
			var startsAt, endsAt int64
			err := scan(&m.ID, &m.Title, &m.Text, &startsAt, &endsAt)
			m.StartsAt, m.EndsAt = fromMillis(startsAt), fromMillis(endsAt)
			p.Maintenances = append(p.Maintenances, m)
			return err
		}, "SELECT id, public_title, public_text, starts_at, ends_at FROM maintenances WHERE public_title <> '' AND canceled = 0 AND ends_at > ? ORDER BY starts_at, id LIMIT "+strconv.Itoa(maxPublic), millis(now))
	})
	return p, err
}
