package test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bealerted/bealerted/internal/incident"
)

func TestIncidentActions(t *testing.T) {
	const cousin = `{"alertname":"QueueStuck","instance":"node-2","queue":"mails"}`
	s := newSite(t, `{"alertname":"QueueStuck","instance":"node-1","queue":"mails"}`, cousin, `{"alertname":"Other"}`)
	path, runs := script(t, "")
	account := func(name, role string) string {
		return fmt.Sprintf("{name: %s, password_hash: %q, role: %s}", name, hashed(t, "one"), role)
	}
	acting := startAction(t, "accounts: {users: ["+account("tickets", "editor")+"]}\n"+s.config(`  - {name: a, title: Restart it, approval: true, runs: 3, wait: 1s, when: [{matchers: [alertname=QueueStuck, instance=node-1]}], command: [`+path+`]}
  - {name: b, title: By a metric, approval: true, when: [{query: up}], command: [`+path+"]}\n"))
	acting.user, acting.passwd = "tickets", "one"

	// This one receives the answers, and never replies.
	var lost atomic.Int32
	silent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			lost.Add(1)
			panic(http.ErrAbortHandler)
		}
		_, _ = io.WriteString(w, `{"actions":[{"title":"Lose\u001b it","does":"x","approval":{"id":"1","since":"2026-12-26T00:00:00Z","reasons":[],"alerts":[{"alertname":"Other"}]}},{"title":"No request","does":"x"}]}`)
	}))
	t.Cleanup(silent.Close)

	b := startProgram(t, incident.Run, fmt.Sprintf(`accounts: {users: [%s, %s]}
servers: [{name: main, url: %q}]
database: {path: %q}
actions: [{name: web-1, url: %q, basic_auth: {username: tickets, password: one}}, {name: silent, url: %q}]
`, account("ann", "editor"), account("bob", "viewer"), s.URL, filepath.Join(t.TempDir(), "a.db"), acting.url, silent.URL))
	b.user, b.passwd = "ann", "one"
	keys := map[string]string{}
	waitFor(t, "the alerts", func() bool {
		for _, a := range b.incidentAlerts().Alerts {
			keys[a.Labels["alertname"]+a.Labels["instance"]] = a.ID
		}
		return len(keys) == 3
	})
	// The first one has another alert than the action, but with a common label.
	first := b.must("POST", "incidents", incident.Change{Title: "x", Alerts: []string{keys["QueueStucknode-2"]}}).ID
	other := b.must("POST", "incidents", incident.Change{Title: "y", Alerts: []string{keys["Other"]}}).ID
	empty := b.must("POST", "incidents", incident.Change{Title: "z"}).ID
	actions := func(id int64) incident.Actions {
		t.Helper()
		var found incident.Actions
		response, body := b.ask("GET", fmt.Sprintf("%sincidents/%d/actions", incidentAPI, id))
		if err := json.Unmarshal([]byte(body), &found); err != nil || response.StatusCode != 200 || found.Waiting == nil {
			t.Fatalf("status %d: %s", response.StatusCode, body)
		}
		return found
	}
	answer := func(incident int64, server, id string, approve bool) string {
		t.Helper()
		response, body := b.logged(nil, "POST", fmt.Sprintf("%sincidents/%d/actions", incidentAPI, incident), fmt.Sprintf(`{"server":%q,"id":%q,"approve":%t}`, server, id, approve))
		return fmt.Sprintf("%d %s", response.StatusCode, strings.TrimSpace(body))
	}
	log := func(id int64) string {
		return incidentLog(b.must("GET", fmt.Sprintf("incidents/%d", id), incident.Change{}))
	}

	waitFor(t, "the run", func() bool { return len(actions(first).Waiting) == 1 })
	one := actions(first).Waiting[0]
	if one.Server != "web-1" || one.Title != "Restart it" || len(one.Common) != 1 || one.Common[0].Same || fmt.Sprint(one.Common[0].Labels) != "map[queue:mails]" {
		t.Errorf("waiting: %+v", one)
	}
	if got := actions(empty).Waiting; len(got) != 0 {
		t.Errorf("without alert: %+v", got)
	}
	gone := `409 {"error":"this action no longer waits for this incident"}`
	for name, got := range map[string][2]string{
		"another incident":   {answer(other, "web-1", one.ID, true), gone},
		"another server":     {answer(first, "silent", one.ID, true), gone},
		"another run":        {answer(first, "web-1", "x", true), gone},
		"a missing incident": {answer(999, "web-1", one.ID, true)[:4], "404 "},
	} {
		if got[0] != got[1] {
			t.Errorf("%s: %s", name, got[0])
		}
	}
	b.user = "bob"
	if got := answer(first, "web-1", one.ID, true); got != `403 {"error":"your account can only read"}` || len(actions(first).Waiting) != 1 {
		t.Errorf("a viewer: %s", got)
	}
	b.user = "ann"
	if runs() != 0 {
		t.Fatal("it ran")
	}
	if got := answer(first, "web-1", one.ID, true); !strings.HasPrefix(got, "200 ") || !strings.Contains(got, "action-approved") {
		t.Errorf("approval: %s", got)
	}
	waitFor(t, "the next one", func() bool { w := actions(first).Waiting; return len(w) == 1 && w[0].ID != one.ID })
	if got := answer(first, "web-1", actions(first).Waiting[0].ID, false); !strings.HasPrefix(got, "200 ") {
		t.Errorf("refusal: %s", got)
	}
	if got := log(first); !strings.HasSuffix(got, "\naction-approved by ann: Restart it\naction-refused by ann: Restart it") {
		t.Errorf("log: %s", got)
	}
	if got := acting.actions()["a"]; runs() != 1 || got.History[0].Result != "refused" || got.History[1].By != "ann, through tickets" {
		t.Errorf("%d runs: %+v", runs(), got)
	}

	// The reply is lost: it is told, written, and never sent again.
	if got := answer(other, "silent", "1", true); !strings.HasPrefix(got, `502 {"error":"nobody knows whether ba-action received the answer`) || lost.Load() != 1 {
		t.Errorf("%d requests: %s", lost.Load(), got)
	}
	if got := log(other); !strings.HasSuffix(got, "\naction-unknown by ann: Lose  it") {
		t.Errorf("log: %q", got)
	}
	b.must("POST", fmt.Sprintf("incidents/%d/messages", other), incident.Change{Status: "resolved"})
	if got := actions(other).Waiting; len(got) != 0 {
		t.Errorf("resolved: %+v", got)
	}

	// An outage of ba-action changes nothing else.
	silent.Close()
	waitFor(t, "the outage", func() bool { return actions(other).Servers[1].Error != "" })
	if got := actions(first); got.Servers[0].Error != "" || len(b.incidentAlerts().Alerts) != 3 {
		t.Errorf("actions: %+v", got)
	}
}

// A stop during an answer waits for the log to have it, even if ba-action is slow.
func TestIncidentActionsStop(t *testing.T) {
	t.Parallel()
	s := newSite(t, `{"alertname":"Other","a":"b"}`)
	received := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			close(received)
			time.Sleep(6 * time.Second) // The HTTP server only waits 5 seconds.
		}
		_, _ = io.WriteString(w, `{"actions":[{"title":"Restart it","does":"x","approval":{"id":"1","since":"2026-12-26T00:00:00Z","reasons":[],"alerts":[{"alertname":"Other","a":"b"}]}}]}`)
	}))
	t.Cleanup(slow.Close)
	config := fmt.Sprintf(`accounts: {users: [{name: ann, password_hash: %q, role: editor}]}
servers: [{name: main, url: %q}]
database: {path: %q}
actions: [{name: slow, url: %q}]
`, hashed(t, "one"), s.URL, filepath.Join(t.TempDir(), "a.db"), slow.URL)
	b := startProgram(t, incident.Run, config)
	b.user, b.passwd = "ann", "one"
	waitFor(t, "the alert", func() bool { return len(b.incidentAlerts().Alerts) == 1 })
	id := b.must("POST", "incidents", incident.Change{Title: "x", Alerts: []string{b.incidentAlerts().Alerts[0].ID}}).ID
	path := fmt.Sprintf("%sincidents/%d/actions", incidentAPI, id)
	waitFor(t, "the run", func() bool { _, body := b.ask("GET", path); return strings.Contains(body, `"id":"1"`) })

	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, b.url+path, strings.NewReader(`{"server":"slow","id":"1","approve":true}`))
	if err != nil {
		t.Fatal(err)
	}
	request.SetBasicAuth("ann", "one")
	request.Header.Set("Content-Type", "application/json")
	go func() {
		if response, err := http.DefaultClient.Do(request); err == nil {
			_ = response.Body.Close()
		}
	}()
	select {
	case <-received:
	case <-time.After(5 * time.Second):
		t.Fatal("ba-action received nothing")
	}
	b.stop()

	b = startProgram(t, incident.Run, config)
	b.user, b.passwd = "ann", "one"
	if got := incidentLog(b.must("GET", fmt.Sprintf("incidents/%d", id), incident.Change{})); !strings.HasSuffix(got, "\naction-approved by ann: Restart it") {
		t.Errorf("log: %s", got)
	}
}
