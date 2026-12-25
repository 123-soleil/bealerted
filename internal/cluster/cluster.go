// Package cluster shares the silences, and what was notified, between several bealerted
// that receive the same alerts. Each instance reads the changes of the others: none can
// be changed by a server that it does not know.
//
// Like the members of an Alertmanager cluster, the instances notify in turn: each one
// waits for those before it, and only notifies what they did not. If they cannot talk to
// each other, a notification is sent several times rather than never.
package cluster

import (
	"context"
	"crypto/hmac"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/bealerted/bealerted/internal/digest"
	"github.com/bealerted/bealerted/internal/dispatch"
	"github.com/bealerted/bealerted/internal/silence"
)

const (
	// Path is where an instance gives its changes, after its address.
	Path = "/api/cluster/v1/changes"
	// DefaultPeerTimeout is the one of Alertmanager.
	DefaultPeerTimeout = 15 * time.Second
	// maxHold is how long an instance waits for a change before it answers.
	maxHold = 5 * time.Second
	// maxAnswer limits the memory used by an answer.
	maxAnswer = 256 << 20
	// maxClockSkew is the difference between the clocks from which a warning is useful.
	maxClockSkew = 5 * time.Second
)

// Position tells which changes are already known.
type Position struct {
	Silences      uint64 `json:"silences"`
	Notifications uint64 `json:"notifications"`
	Digests       uint64 `json:"digests"`
}

// Changes are the last versions of what changed.
type Changes struct {
	Silences      []*silence.Silence `json:"silences,omitempty"`
	Notifications []dispatch.Sent    `json:"notifications,omitempty"`
	Digests       []digest.Run       `json:"digests,omitempty"`
}

// State is what the instances share.
type State interface {
	// Since returns what changed after a position, and the position to give next time.
	Since(p Position) (Changes, Position)
	// Merge takes the changes of another instance, if they are newer.
	Merge(c Changes)
}

// Options describes the cluster.
type Options struct {
	// Peers are the addresses of the instances. The one of this instance may be in the
	// list, so that all of them can have the same options.
	Peers []*url.URL
	// Token is asked to the other instances, and given to them. It may be empty.
	Token string
	// TLS has the settings to reach the other instances. It may be nil.
	TLS *tls.Config
	// PeerTimeout is how long an instance waits for each of those before it to notify.
	// An instance without news for this time is considered stopped.
	PeerTimeout time.Duration
	Log         *slog.Logger
}

// Cluster is this instance in the cluster.
type Cluster struct {
	id      string
	options Options
	state   State
	client  *http.Client
	// ready is closed when the state of the other instances is known, or they do not
	// answer. Nothing is notified before.
	ready chan struct{}
	// stopping is closed when the instance stops.
	stopping chan struct{}

	mu    sync.Mutex
	peers []*peer
	// changed is closed at the next change.
	changed chan struct{}
}

// peer is another instance. Its fields are protected by the mutex of the cluster.
type peer struct {
	address *url.URL
	// id is empty until the first answer. It changes when the instance restarts.
	id string
	// self tells that the address is the one of this instance.
	self bool
	// answered is the time of the last answer, connected of the first one in a row.
	answered, connected time.Time
	failing             bool
	// refusal is the last reason given by the server.
	refusal string
	// The warnings already given.
	warnedUnknown, warnedClock bool
}

// answer is what an instance gives to another one.
type answer struct {
	ID string `json:"id"`
	// Members are the instances that this one reads.
	Members  []string  `json:"members"`
	Time     time.Time `json:"time"`
	Position Position  `json:"position"`
	Changes  Changes   `json:"changes"`
}

// New returns an instance that does not know the others yet.
func New(options Options, state State) (*Cluster, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if options.TLS != nil {
		transport.TLSClientConfig = options.TLS
	}
	c := &Cluster{
		id: id.String(), options: options, state: state,
		ready: make(chan struct{}), stopping: make(chan struct{}), changed: make(chan struct{}),
		client: &http.Client{
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("redirections are not followed, use the final address")
			},
		},
	}
	for i, address := range options.Peers {
		if slices.ContainsFunc(options.Peers[:i], func(u *url.URL) bool { return u.String() == address.String() }) {
			continue // It is written twice.
		}
		c.peers = append(c.peers, &peer{address: address})
	}
	return c, nil
}

// Run reads the changes of the other instances until the context is done.
func (c *Cluster) Run(ctx context.Context) {
	defer c.client.CloseIdleConnections()
	var wg, first sync.WaitGroup
	for _, p := range c.peers {
		first.Add(1)
		wg.Go(func() { c.follow(ctx, p, sync.OnceFunc(first.Done)) })
	}
	known := make(chan struct{})
	go func() {
		first.Wait()
		close(known)
	}()
	timer := time.NewTimer(c.options.PeerTimeout)
	defer timer.Stop()
	select {
	case <-known:
		c.options.Log.Info("the state of the cluster is known", "id", c.id, "members", len(c.Status().Members))
		close(c.ready)
	case <-timer.C:
		c.options.Log.Warn("some instances of the cluster do not answer, starting without them")
		close(c.ready)
	case <-ctx.Done():
	}
	<-ctx.Done()
	close(c.stopping)
	wg.Wait()
}

// follow reads the changes of an instance. It calls known after the first ones.
func (c *Cluster) follow(ctx context.Context, p *peer, known func()) {
	defer known()
	log := c.options.Log.With("peer", p.address.String())
	var last answer
	for ctx.Err() == nil {
		a, err := c.fetch(ctx, p.address, last)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			c.failed(p, err, log)
			select {
			case <-ctx.Done():
			case <-time.After(min(time.Second, c.options.PeerTimeout/10)):
			}
			continue
		}
		if a.ID == c.id {
			c.mu.Lock()
			p.self, p.failing = true, false
			c.mu.Unlock()
			return
		}
		c.state.Merge(a.Changes)
		c.succeeded(p, a, log)
		known()
		last = a
	}
}

func (c *Cluster) failed(p *peer, err error, log *slog.Logger) {
	c.mu.Lock()
	first := !p.failing
	p.failing, p.connected = true, time.Time{}
	if refused := (refusal)(""); errors.As(err, &refused) && string(refused) != p.refusal {
		first, p.refusal = true, string(refused)
	}
	c.mu.Unlock()
	if first { // It is likely to last. Only another answer of the server is worth telling.
		log.Warn("an instance of the cluster does not answer", "error", err)
	}
}

func (c *Cluster) succeeded(p *peer, a answer, log *slog.Logger) {
	now := time.Now()
	c.mu.Lock()
	restarted := p.id != a.ID
	if restarted {
		p.warnedUnknown, p.warnedClock = false, false
	}
	if restarted || p.connected.IsZero() {
		p.connected = now
	}
	connected := restarted || p.failing
	p.id, p.answered, p.failing, p.refusal = a.ID, now, false, ""
	// The other instance needs some time to read this one.
	unknown := !p.warnedUnknown && now.Sub(p.connected) > 2*c.options.PeerTimeout && !slices.Contains(a.Members, c.id)
	p.warnedUnknown = p.warnedUnknown || unknown
	skew := now.Sub(a.Time).Abs()
	clock := !p.warnedClock && skew > maxClockSkew
	p.warnedClock = p.warnedClock || clock
	c.mu.Unlock()
	if connected {
		log.Info("connected to an instance of the cluster", "id", a.ID)
	}
	if unknown {
		log.Warn("an instance of the cluster does not read this one, notifications may be sent twice: add this one to its --cluster-peer")
	}
	if clock {
		log.Warn("the clocks of the instances differ, notifications may be sent twice or late", "difference", skew.Round(time.Second))
	}
}

// hold is how long the other instances wait for a change, so that their answers are
// frequent enough to know that they run.
func (c *Cluster) hold() time.Duration { return min(maxHold, c.options.PeerTimeout/3) }

// refusal is an answer that is not the one of an instance of the cluster.
type refusal string

func (r refusal) Error() string { return string(r) }

func (c *Cluster) fetch(ctx context.Context, address *url.URL, last answer) (answer, error) {
	ctx, cancel := context.WithTimeout(ctx, c.hold()+max(c.options.PeerTimeout/3, time.Second))
	defer cancel()
	u := address.JoinPath(Path)
	u.RawQuery = url.Values{
		"known": {last.ID}, "wait": {c.hold().String()},
		"silences":      {strconv.FormatUint(last.Position.Silences, 10)},
		"notifications": {strconv.FormatUint(last.Position.Notifications, 10)},
		"digests":       {strconv.FormatUint(last.Position.Digests, 10)},
	}.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return answer{}, err
	}
	if c.options.Token != "" {
		request.Header.Set("Authorization", "Bearer "+c.options.Token)
	}
	response, err := c.client.Do(request)
	if err != nil {
		if urlError := (*url.Error)(nil); errors.As(err, &urlError) {
			err = urlError.Err
		}
		return answer{}, err
	}
	defer func() { _ = response.Body.Close() }()
	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return answer{}, refusal("the token is refused: all the instances need the same one")
	case http.StatusNotFound:
		return answer{}, refusal("the server is not a bealerted in a cluster")
	default:
		return answer{}, refusal("status " + response.Status)
	}
	var a answer
	if err := json.NewDecoder(io.LimitReader(response.Body, maxAnswer)).Decode(&a); err != nil {
		return answer{}, fmt.Errorf("invalid answer: %w", err)
	}
	if a.ID == "" {
		return answer{}, errors.New("invalid answer: no identifier")
	}
	return a, nil
}

// ServeHTTP gives the changes to another instance. It waits for one if there is none.
func (c *Cluster) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if c.options.Token != "" && !hmac.Equal([]byte(r.Header.Get("Authorization")), []byte("Bearer "+c.options.Token)) {
		http.Error(w, "invalid token", http.StatusUnauthorized)
		return
	}
	var (
		query = r.URL.Query()
		from  Position
		hold  time.Duration
	)
	if query.Get("known") == c.id {
		var errs [4]error
		from.Silences, errs[0] = strconv.ParseUint(query.Get("silences"), 10, 64)
		from.Notifications, errs[1] = strconv.ParseUint(query.Get("notifications"), 10, 64)
		hold, errs[2] = time.ParseDuration(query.Get("wait"))
		if query.Has("digests") {
			from.Digests, errs[3] = strconv.ParseUint(query.Get("digests"), 10, 64)
		}
		if err := errors.Join(errs[:]...); err != nil {
			http.Error(w, "invalid parameters", http.StatusBadRequest)
			return
		}
	}
	timer := time.NewTimer(min(hold, maxHold))
	defer timer.Stop()
	for waiting := true; ; {
		c.mu.Lock()
		changed := c.changed // First, not to miss a change.
		c.mu.Unlock()
		changes, position := c.state.Since(from)
		if !query.Has("digests") { // An older version does not know them: they are not a change for it.
			changes.Digests, position.Digests = nil, from.Digests
		}
		if hold <= 0 || !waiting || position != from {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(answer{ID: c.id, Members: c.members(), Time: time.Now(), Position: position, Changes: changes})
			return
		}
		select {
		case <-changed:
		case <-timer.C:
			waiting = false
		case <-c.stopping:
			waiting = false
		case <-r.Context().Done():
			return
		}
	}
}

// Changed tells the other instances that the state changed.
func (c *Cluster) Changed() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	close(c.changed)
	c.changed = make(chan struct{})
}

// members returns the identifiers of the other instances that run.
func (c *Cluster) members() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	ids := []string{}
	for _, p := range c.peers {
		if c.running(p) && !slices.Contains(ids, p.id) {
			ids = append(ids, p.id)
		}
	}
	return ids
}

func (c *Cluster) running(p *peer) bool {
	return p.id != "" && time.Since(p.answered) < c.options.PeerTimeout
}

// Turn waits until this instance may notify: the ones before it had the time to do it, and
// to tell it.
func (c *Cluster) Turn(ctx context.Context) error {
	select {
	case <-c.ready:
	case <-ctx.Done():
		return ctx.Err()
	}
	timer := time.NewTimer(time.Duration(c.Status().Position) * c.options.PeerTimeout)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Member is an instance of the cluster.
type Member struct {
	ID string
	// Address is empty for this instance, if it is not in its own list.
	Address string
}

// Peer is the state of a configured address.
type Peer struct {
	Address string
	Running bool
}

// Status is the state of the cluster.
type Status struct {
	ID    string
	Ready bool
	// Position is the rank of this instance to notify, from 0.
	Position int
	// Members are the instances that run, this one included, in the order to notify.
	Members []Member
	// Peers are the other instances, in the order of the options.
	Peers []Peer
}

// Status returns the state of the cluster.
func (c *Cluster) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := Status{ID: c.id}
	select {
	case <-c.ready:
		s.Ready = true
	default:
	}
	self := Member{ID: c.id}
	for _, p := range c.peers {
		address := p.address.String()
		if p.self {
			self.Address = address
			continue
		}
		running := c.running(p)
		s.Peers = append(s.Peers, Peer{address, running})
		if running && !slices.ContainsFunc(s.Members, func(m Member) bool { return m.ID == p.id }) {
			s.Members = append(s.Members, Member{p.id, address})
		}
	}
	s.Members = append(s.Members, self)
	slices.SortFunc(s.Members, func(a, b Member) int { return strings.Compare(a.ID, b.ID) })
	s.Position = slices.Index(s.Members, self)
	return s
}
