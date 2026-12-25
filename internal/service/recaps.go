package service

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/bealerted/bealerted/internal/channels"
	"github.com/bealerted/bealerted/internal/config"
	"github.com/bealerted/bealerted/internal/recap"
)

// newRecaps prepares what sends the recaps. There is none without history or receivers.
func (s *Service) newRecaps() {
	if s.dispatcher == nil || s.history == nil {
		return
	}
	options := recap.Options{History: s.history, LogOnly: s.options.LogNotifications, Log: s.log, Changed: func() {
		s.persistence.saveRecaps()
		s.cluster.Changed()
	}}
	if s.cluster != nil {
		options.Turn = s.cluster.Turn
	}
	s.recaps = recap.NewRunner(options)
}

// updateRecaps gives the recaps of a configuration.
func (s *Service) updateRecaps(files loaded, set *channels.Set) {
	if s.recaps == nil {
		return
	}
	target := recap.Target{Routing: files.routing, ExternalURL: set.ExternalURL(), Send: set.SendRecap}
	if files.config != nil && files.config.Enabled(config.Recaps) {
		target.Recaps = files.config.Recaps
	}
	s.recaps.Update(target)
}

// startRecaps gives the recaps of the configuration to a new program. This is before the
// cluster, which only shares the recaps that are known.
func (s *Service) startRecaps() {
	s.reloading.Lock()
	defer s.reloading.Unlock()
	s.mu.Lock()
	files, set := loaded{config: s.config, routing: s.routing}, s.channels
	s.mu.Unlock()
	s.updateRecaps(files, set)
	s.persistence.saveRecaps()
}

type uiRecapChannel struct {
	Name   string    `json:"name"`
	SentAt time.Time `json:"sentAt,omitzero"`
	Error  string    `json:"error"`
}

func newUIRecapChannels(results map[string]recap.Result) []uiRecapChannel {
	list := []uiRecapChannel{}
	for _, name := range slices.Sorted(maps.Keys(results)) {
		list = append(list, uiRecapChannel{name, results[name].SentAt, results[name].Error})
	}
	return list
}

type uiRecapRun struct {
	At time.Time `json:"at"`
	// State is running, sent, skipped, logged or error.
	State    string           `json:"state"`
	Alerts   int              `json:"alerts"`
	Error    string           `json:"error"`
	Channels []uiRecapChannel `json:"channels"`
}

type uiRecap struct {
	Name     string `json:"name"`
	Schedule string `json:"schedule"`
	Timezone string `json:"timezone"`
	// Period is in seconds.
	Period    float64   `json:"period"`
	Receiver  string    `json:"receiver"`
	Channels  []string  `json:"channels"`
	Matchers  []string  `json:"matchers"`
	GroupBy   []string  `json:"groupBy"`
	SendEmpty bool      `json:"sendEmpty"`
	Next      time.Time `json:"next"`
	// Last is null before the first one.
	Last *uiRecapRun `json:"last"`
}

func recapState(run recap.Run, logOnly bool) string {
	switch {
	case !run.Finished:
		return "running"
	case run.Failed():
		return "error"
	case run.Skipped:
		return "skipped"
	case logOnly:
		return "logged"
	}
	return "sent"
}

// uiRecaps gives the recaps and their last results.
func (s *Service) uiRecaps(w http.ResponseWriter, _ *http.Request) {
	list := []uiRecap{}
	if s.recaps != nil {
		for _, r := range s.recaps.Status() {
			one := uiRecap{
				Name: r.Name, Schedule: r.Schedule.String(), Timezone: r.Schedule.Location().String(), Period: r.Period.Seconds(),
				Receiver: r.Receiver, Channels: r.Channels, Matchers: r.Filters(), GroupBy: r.GroupBy, SendEmpty: r.SendEmpty, Next: r.Next,
			}
			if run := r.Run; !run.At.IsZero() {
				one.Last = &uiRecapRun{run.At, recapState(run, s.options.LogNotifications), run.Alerts, run.Error, newUIRecapChannels(run.Channels)}
			}
			list = append(list, one)
		}
	}
	write(w, http.StatusOK, list)
}

// recapError answers with an error of a recap.
func (s *Service) recapError(w http.ResponseWriter, name string, err error) {
	if errors.Is(err, recap.ErrUnknown) {
		write(w, http.StatusNotFound, err.Error())
		return
	}
	s.log.Error("the recap cannot be written", "recap", logText(name), "error", err)
	write(w, http.StatusInternalServerError, err.Error())
}

// uiRecapPreview gives a recap as if it was due now.
func (s *Service) uiRecapPreview(w http.ResponseWriter, r *http.Request) {
	if s.recaps == nil {
		write(w, http.StatusNotFound, recap.ErrUnknown.Error())
		return
	}
	name := r.URL.Query().Get("name")
	m, err := s.recaps.Preview(r.Context(), name)
	if err != nil {
		s.recapError(w, name, err)
		return
	}
	write(w, http.StatusOK, map[string]any{"title": m.Title, "text": m.Text, "alerts": m.Data.Total})
}

// sendRecap sends a recap at once, and answers when it knows the result.
func (s *Service) sendRecap(w http.ResponseWriter, r *http.Request) {
	if s.recaps == nil || s.options.LogNotifications {
		write(w, http.StatusConflict, "this bealerted does not send notifications")
		return
	}
	var posted struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxTestBody)).Decode(&posted); err != nil {
		write(w, http.StatusBadRequest, "invalid request: "+err.Error())
		return
	}
	results, err := s.recaps.SendNow(r.Context(), posted.Name)
	if err != nil {
		s.recapError(w, posted.Name, err)
		return
	}
	write(w, http.StatusOK, newUIRecapChannels(results))
}
