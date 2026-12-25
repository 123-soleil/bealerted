package status

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bealerted/bealerted/internal/accounts"
	"github.com/bealerted/bealerted/internal/watch"
)

const (
	// maxBody is far more than a correction needs.
	maxBody    = 64 << 10
	maxComment = 1000
	// correctionsFile is the name of the data in the storage.
	correctionsFile = "corrections"
)

// Correction is a state that a member of the team chose, instead of the one of the alerts.
type Correction struct {
	State string `json:"state"`
	// Until is when the alerts decide again. If it is zero, someone must remove the correction.
	Until time.Time `json:"until,omitzero"`
	// Comment is for the team only, and may be empty.
	Comment string    `json:"comment"`
	By      string    `json:"by"`
	At      time.Time `json:"at"`
}

func (c Correction) over(now time.Time) bool { return !c.Until.IsZero() && !now.Before(c.Until) }

// check finds what is wrong in the correction that someone sends.
func (c Correction) check(now time.Time) error {
	switch {
	case !slices.Contains([]string{Operational, Degraded, Unavailable}, c.State):
		return errors.New("invalid state, want operational, degraded or unavailable")
	case c.over(now):
		return errors.New("the end must be in the future")
	case c.State == Operational && c.Until.IsZero():
		// Otherwise a forgotten correction would hide the next problems for ever.
		return errors.New("an operational correction must have an end")
	case utf8.RuneCountInString(c.Comment) > maxComment:
		return fmt.Errorf("the comment must have %d characters at most", maxComment)
	}
	return nil
}

// apply gives the state that the customers see.
func (c Correction) apply(r result) result {
	since := c.At
	switch c.State {
	case r.state:
		since = r.since
	case Operational:
		since = time.Time{}
	}
	return result{c.State, since, "correction by " + watch.OneLine(c.By)}
}

// TeamView is what the team sees.
type TeamView struct {
	Version  string        `json:"version"`
	Title    string        `json:"title"`
	Products []TeamProduct `json:"products"`
}

// TeamProduct is a product for the team: what the customers see, and what the alerts tell.
type TeamProduct struct {
	ProductView
	// Computed is the state without the correction, and Cause explains it. It may be empty.
	Computed   string      `json:"computed"`
	Cause      string      `json:"cause"`
	Correction *Correction `json:"correction"`
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body) // The client may be gone.
}

// member tells whether the program knows who sends the request. Unlike the pages of the other
// programs, this one is made for the internet: without accounts nor passwords, nobody is of the team.
func (s *status) member(w http.ResponseWriter, r *http.Request) bool {
	if accounts.From(r).Name != "" {
		return true
	}
	reply(w, http.StatusForbidden, "add accounts to the configuration of ba-status to correct the page")
	return false
}

// session tells who opens the page of the team.
func (s *status) session(w http.ResponseWriter, r *http.Request) {
	if s.member(w, r) {
		who := accounts.From(r)
		reply(w, http.StatusOK, map[string]any{"user": who.Name, "canEdit": who.Editor, "accounts": who.Session})
	}
}

func (s *status) showTeam(w http.ResponseWriter, r *http.Request) {
	if s.member(w, r) {
		s.mu.Lock()
		team := s.team
		s.mu.Unlock()
		reply(w, http.StatusOK, team)
	}
}

// correct sets the correction of a product, or removes it.
func (s *status) correct(w http.ResponseWriter, r *http.Request) {
	if !s.member(w, r) {
		return
	}
	who := accounts.From(r)
	if !who.Editor {
		reply(w, http.StatusForbidden, "your account can only read")
		return
	}
	var c *Correction
	now := time.Now()
	if r.Method != http.MethodDelete {
		c = &Correction{}
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err == nil {
			err = json.Unmarshal(data, c)
		}
		if err == nil {
			c.Comment = strings.TrimSpace(watch.OneLine(strings.ToValidUTF8(c.Comment, "")))
			err = c.check(now)
		}
		if err != nil {
			reply(w, http.StatusBadRequest, "invalid request: "+watch.OneLine(err.Error()))
			return
		}
		c.By, c.At = who.Name, now.UTC().Truncate(time.Second)
	}
	known, err := s.setCorrection(r.PathValue("product"), c, now)
	switch {
	case !known:
		reply(w, http.StatusNotFound, "this product is not in the configuration")
	case err != nil:
		s.Log.Error("a correction is not saved, nothing changes", "error", err)
		reply(w, http.StatusServiceUnavailable, "the correction cannot be saved, so nothing changes: see the log of ba-status")
	default:
		product := watch.OneLine(r.PathValue("product"))
		if c == nil {
			s.Log.Info("correction removed", "product", product, "by", watch.OneLine(who.Name))
		} else {
			until := "removed"
			if !c.Until.IsZero() {
				until = c.Until.UTC().Format(time.RFC3339)
			}
			s.Log.Info("correction set", "product", product, "state", watch.OneLine(c.State), "until", watch.OneLine(until), "by", watch.OneLine(who.Name), "comment", watch.OneLine(c.Comment))
		}
		reply(w, http.StatusOK, map[string]any{})
	}
}

// setCorrection saves the corrections, then uses them. It removes the one of the product if c is
// nil, and tells whether the product exists.
func (s *status) setCorrection(product string, c *Correction, now time.Time) (bool, error) {
	s.changing.Lock()
	defer s.changing.Unlock()
	s.mu.Lock()
	next := map[string]Correction{}
	known := false
	for i := range s.current.Products {
		name := s.current.Products[i].Name
		known = known || name == product
		if old, exists := s.corrections[name]; exists && !old.over(now) {
			next[name] = old
		}
	}
	s.mu.Unlock()
	if !known {
		return false, nil
	}
	if c == nil {
		delete(next, product)
	} else {
		next[product] = *c
	}
	if err := s.storage.Write(correctionsFile, now, next); err != nil {
		return true, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.corrections = next
	s.write()
	return true, nil
}
