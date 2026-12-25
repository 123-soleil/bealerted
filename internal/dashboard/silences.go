package dashboard

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bealerted/bealerted/internal/httpclient"
)

const (
	// maxBody is far more than a silence needs.
	maxBody = 1 << 20
	// maxRefresh is how long a change waits for the page to have it.
	maxRefresh = 5 * time.Second
)

// Matcher is a condition on a label, in the format of Alertmanager.
type Matcher struct {
	Name    string `json:"name"`
	Value   string `json:"value"`
	IsRegex bool   `json:"isRegex"`
	// IsEqual is true if it is missing.
	IsEqual *bool `json:"isEqual,omitempty"`
}

// apiSilence is a silence in the format of Alertmanager.
type apiSilence struct {
	ID          string            `json:"id,omitempty"`
	Matchers    []Matcher         `json:"matchers"`
	StartsAt    time.Time         `json:"startsAt"`
	EndsAt      time.Time         `json:"endsAt"`
	CreatedBy   string            `json:"createdBy"`
	Comment     string            `json:"comment"`
	Annotations map[string]string `json:"annotations,omitempty"`
	Status      struct {
		State string `json:"state"`
	} `json:"status,omitzero"`
}

// Target is a silence of a server. To create one, it has no identifier.
type Target struct {
	Server string `json:"server"`
	ID     string `json:"id"`
}

// PageSilence is a silence of one or several servers.
type PageSilence struct {
	Matchers  []Matcher `json:"matchers"`
	StartsAt  time.Time `json:"startsAt"`
	EndsAt    time.Time `json:"endsAt"`
	CreatedBy string    `json:"createdBy"`
	Comment   string    `json:"comment"`
	// State is active or pending.
	State string `json:"state"`
	// Annotations are those of the bealerted that have some.
	Annotations map[string]string `json:"annotations,omitempty"`
	Targets     []Target          `json:"targets"`
}

// mergeSilences gathers the silences that differ only by their server. Each server has its own
// start, as it replaces one in the past.
func mergeSilences(sources []*source) []*PageSilence {
	found := map[string]*PageSilence{}
	list := []*PageSilence{}
	for _, s := range sources {
		for _, one := range s.result.silences {
			matchers := make([]string, len(one.Matchers))
			for i, m := range one.Matchers {
				matchers[i] = fmt.Sprintf("%q %q %t %t", m.Name, m.Value, m.IsRegex, m.IsEqual == nil || *m.IsEqual)
			}
			slices.Sort(matchers)
			// An Alertmanager only keeps the milliseconds.
			key := fmt.Sprintf("%q %d %q %q %q %q", matchers, one.EndsAt.UnixMilli(), one.CreatedBy, one.Comment, one.Status.State, one.Annotations)
			merged := found[key]
			if merged == nil {
				merged = &PageSilence{
					Matchers: one.Matchers, StartsAt: one.StartsAt, EndsAt: one.EndsAt, CreatedBy: one.CreatedBy, Comment: one.Comment,
					State: one.Status.State, Annotations: one.Annotations,
				}
				found[key] = merged
				list = append(list, merged)
			}
			if one.StartsAt.Before(merged.StartsAt) {
				merged.StartsAt = one.StartsAt
			}
			merged.Targets = append(merged.Targets, Target{s.server.Name, one.ID})
		}
	}
	slices.SortStableFunc(list, func(a, b *PageSilence) int {
		return cmp.Or(a.EndsAt.Compare(b.EndsAt), strings.Compare(a.Targets[0].ID, b.Targets[0].ID))
	})
	return list
}

// send does a request that changes something. It only tries another instance of a cluster if
// the first one could not receive it: the same silence must not be created twice.
func (s *source) send(ctx context.Context, request httpclient.Request, answer any) (err error) {
	used := int(s.used.Load())
	for i := range s.clients {
		err = do(ctx, s.clients[(used+i)%len(s.clients)], request, answer)
		if dial := (*net.OpError)(nil); !errors.As(err, &dial) || dial.Op != "dial" {
			break
		}
	}
	if err == nil || errors.Is(err, errNotFound) {
		return err
	}
	return errors.New(oneLine(err.Error()))
}

// refresh reads a server again, and returns once the page has the result.
func (s *source) refresh(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, maxRefresh)
	defer cancel()
	done := make(chan struct{})
	select {
	case s.wake <- done:
		select {
		case <-done:
		case <-ctx.Done():
		}
	case <-ctx.Done():
	}
}

// Change is what the page sends: a silence, except to end one, and where.
type Change struct {
	Targets     []Target          `json:"targets"`
	Matchers    []Matcher         `json:"matchers"`
	StartsAt    time.Time         `json:"startsAt"`
	EndsAt      time.Time         `json:"endsAt"`
	CreatedBy   string            `json:"createdBy"`
	Comment     string            `json:"comment"`
	Annotations map[string]string `json:"annotations"`
}

// ChangeResult is the result on one server. The error is empty if it did the change.
type ChangeResult struct {
	Target
	Error string `json:"error"`
}

// user returns who is logged in, or nothing if the page has no password.
func (d *dashboard) user(r *http.Request) string {
	if d.web.Users() == 0 {
		return "" // Anyone can send a name.
	}
	name, _, _ := r.BasicAuth()
	return name
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body) // The client may be gone.
}

// session tells who opens the page, as the rest is the same for everyone.
func (d *dashboard) session(w http.ResponseWriter, r *http.Request) {
	reply(w, http.StatusOK, map[string]string{"user": d.user(r)})
}

// change reads and checks a change, and does it on all its servers at the same time.
func (d *dashboard) change(one func(ctx context.Context, s *source, c *Change, id string) (string, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if d.config().ReadOnly {
			reply(w, http.StatusForbidden, "this ba-dashboard is read-only")
			return
		}
		var c Change
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err == nil {
			err = json.Unmarshal(data, &c)
		}
		var sources []*source
		if err == nil {
			sources, err = d.targets(c.Targets)
		}
		if err != nil {
			reply(w, http.StatusBadRequest, "invalid request: "+oneLine(err.Error()))
			return
		}
		if name := d.user(r); name != "" {
			c.CreatedBy = name
		}
		// Once it is started, it does not depend on the browser.
		ctx := context.WithoutCancel(r.Context())
		results := make([]ChangeResult, len(sources))
		var wg sync.WaitGroup
		for i, s := range sources {
			wg.Go(func() {
				results[i].Target = c.Targets[i]
				id, err := one(ctx, s, &c, c.Targets[i].ID)
				if err != nil {
					results[i].Error = oneLine(err.Error())
					d.log.Warn("silence not changed", "server", s.server.Name, "id", oneLine(c.Targets[i].ID), "by", oneLine(c.CreatedBy), "error", results[i].Error)
					return
				}
				results[i].ID = id
				s.refresh(ctx)
			})
		}
		wg.Wait()
		reply(w, http.StatusOK, results)
	}
}

// targets returns the servers of a change.
func (d *dashboard) targets(targets []Target) ([]*source, error) {
	if len(targets) == 0 {
		return nil, errors.New("choose at least one server")
	}
	d.watcher.mu.Lock()
	defer d.watcher.mu.Unlock()
	sources := make([]*source, len(targets))
	for i, target := range targets {
		n := slices.IndexFunc(d.watcher.sources, func(s *source) bool { return s.server.Name == target.Server })
		if n < 0 {
			return nil, fmt.Errorf("unknown server %q", target.Server)
		}
		if slices.Index(targets, target) != i {
			return nil, fmt.Errorf("the server %q is given twice", target.Server)
		}
		sources[i] = d.watcher.sources[n]
	}
	return sources, nil
}

// setSilence creates a silence, or changes the one that has this identifier.
func (d *dashboard) setSilence(ctx context.Context, s *source, c *Change, id string) (string, error) {
	switch {
	case len(c.Matchers) == 0:
		return "", errors.New("a silence needs at least one label")
	case strings.TrimSpace(c.CreatedBy) == "" || strings.TrimSpace(c.Comment) == "":
		return "", errors.New("a silence needs an author and a comment")
	}
	body, err := json.Marshal(apiSilence{
		ID: id, Matchers: c.Matchers, StartsAt: c.StartsAt, EndsAt: c.EndsAt, CreatedBy: c.CreatedBy, Comment: c.Comment, Annotations: c.Annotations,
	})
	if err != nil {
		return "", err
	}
	var answer struct{ SilenceID string }
	err = s.send(ctx, httpclient.Request{Method: http.MethodPost, Path: "/api/v2/silences", ContentType: "application/json", Body: body, Once: true}, &answer)
	if err != nil {
		if id == "" {
			return "", known(err, "this server has no silences: it only evaluates rules")
		}
		return "", known(err, noSilence)
	}
	d.log.Info("silence set", "server", s.server.Name, "id", oneLine(answer.SilenceID), "to", c.EndsAt, "by", oneLine(c.CreatedBy), "comment", oneLine(c.Comment))
	return answer.SilenceID, nil
}

func (d *dashboard) endSilence(ctx context.Context, s *source, c *Change, id string) (string, error) {
	if id == "" {
		return "", errors.New("the identifier of the silence is required")
	}
	if err := s.send(ctx, httpclient.Request{Method: http.MethodDelete, Path: "/api/v2/silence/" + url.PathEscape(id)}, nil); err != nil {
		return "", known(err, noSilence)
	}
	d.log.Info("silence ended", "server", s.server.Name, "id", oneLine(id), "by", oneLine(c.CreatedBy))
	return id, nil
}

const noSilence = "this silence no longer exists"

// known explains that a server does not know what is asked.
func known(err error, text string) error {
	if errors.Is(err, errNotFound) {
		return errors.New(text)
	}
	return err
}
