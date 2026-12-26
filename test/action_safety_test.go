package test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// An alert that ends during a slow query no longer counts.
func TestActionSlowQuery(t *testing.T) {
	s := newSite(t, stuck)
	asked, answers := make(chan struct{}, 100), make(chan string)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked <- struct{}{}
		if answer, open := <-answers; open {
			_, _ = io.WriteString(w, answer)
			return
		}
		_, _ = io.WriteString(w, oneSeries)
	}))
	t.Cleanup(slow.Close)
	path, runs := script(t, "")
	b := startAction(t, strings.Replace(s.config(`  - {name: a, when: [{matchers: [alertname=QueueStuck]}, {query: up}], command: [`+path+"]}\n"), s.URL+"/ds", slow.URL, 1))
	<-asked
	b.waitMetric(`ba_action_server_alerts{server="main"} 1`)
	answers <- noSeries // The next look at the conditions starts with the alert.
	<-asked
	s.fire()
	b.waitMetric(`ba_action_server_alerts{server="main"} 0`)
	close(answers)
	<-asked // The previous answer was used.
	b.waitAction("a", "unmet 0/1")
	if runs() != 0 {
		t.Error("it ran without the alert")
	}
	s.fire(stuck)
	b.waitAction("a", "stopped 1/1 success")
	if runs() != 1 {
		t.Errorf("%d runs", runs())
	}
}

// An approval only covers what its page showed.
func TestActionApprovalChanges(t *testing.T) {
	const second, third = `{"alertname":"QueueStuck","instance":"node-2"}`, `{"alertname":"QueueStuck","instance":"node-3"}`
	s := newSite(t, stuck, second)
	path, runs := script(t, "cat")
	config := func(more string) string {
		return `accounts: {users: [{name: ann, password_hash: "` + hashed(t, "one") + `", role: editor}]}` + "\n" + s.config(`  - {name: a, approval: true, when: [{matchers: [alertname=QueueStuck]}, {query: up}], command: [`+path+`]`+more+"}\n")
	}
	b := startAction(t, config(""))
	b.user, b.passwd = "ann", "one"
	first := b.waitAction("a", "approval 0/1").Approval
	now := func(alerts int) string {
		t.Helper()
		waitFor(t, fmt.Sprintf("%d alerts", alerts), func() bool { a := b.actions()["a"].Approval; return a != nil && len(a.Alerts) == alerts })
		return b.actions()["a"].Approval.ID
	}
	s.fire(stuck)
	if now(1) != first.ID {
		t.Error("another request, with less alerts")
	}
	s.change(func() { s.query = strings.Replace(oneSeries, "9500", "9600", 1) })
	waitFor(t, "the value", func() bool { return strings.Contains(b.actions()["a"].Approval.Reasons[1], "9600") })
	if now(1) != first.ID {
		t.Error("another request, with another value")
	}
	s.fire(stuck, second) // It was over, so this is a new one.
	id := now(2)
	if status, text := b.answer(first.ID, true, ""); id == first.ID || status != 409 || !strings.Contains(text, "something else") {
		t.Errorf("an old page: %d %s", status, text)
	}
	if got := b.actions()["a"].Approval; !got.Since.Equal(first.Since) {
		t.Errorf("since %s, not %s", got.Since, first.Since)
	}
	s.change(func() { s.query = strings.Replace(oneSeries, "q:1", "q:2", 1) })
	waitFor(t, "another series", func() bool { return now(2) != id })

	// The alerts of now decide, even before the next look at the conditions.
	id = now(2)
	s.fire(stuck, second, third)
	b.waitMetric(`ba_action_server_alerts{server="main"} 3`)
	if status, _ := b.answer(id, true, ""); status != 409 || runs() != 0 {
		t.Errorf("status %d, %d runs", status, runs())
	}

	// Without anybody to ask, the request and its alert end.
	waitFor(t, "the alert", func() bool { return s.alert("a") != "" })
	b.configure(config(", dry_run: true"))
	b.reload()
	b.waitAction("a", "stopped 1/1 trial")
	b.waitMetric(`ba_action_approval_waiting{action="a"} 0`)
	waitFor(t, "the end of the alert", func() bool { return s.alert("a") == "" })
}

// An action that is removed, then comes back during its run, does not start again.
func TestActionRemoved(t *testing.T) {
	s := newSite(t, stuck)
	path, runs := script(t, "sleep 3")
	const other = "  - {name: other, when: [{matchers: [alertname=None]}], command: [/bin/true]}\n"
	one := `  - {name: a, when: [{matchers: [alertname=QueueStuck]}], command: [` + path + "]}\n"
	b := startAction(t, s.config(one+other))
	b.waitAction("a", "running 1/1 running")
	for _, actions := range []string{other, one + other} {
		b.configure(s.config(actions))
		b.reload()
	}
	b.waitAction("a", "stopped 1/1 success")
	time.Sleep(1200 * time.Millisecond)
	if runs() != 1 {
		t.Errorf("%d runs", runs())
	}
}

func TestActionRequestOnce(t *testing.T) {
	s := newSite(t, stuck)
	var received atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/large" {
			_, _ = w.Write(make([]byte, 2<<20))
			return
		}
		if received.Add(1) == 2 {
			panic(http.ErrAbortHandler) // As if a connection that is used again was cut.
		}
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(server.Close)
	b := startAction(t, s.config(`  - {name: get, runs: 2, wait: 1s, when: [{matchers: [alertname=QueueStuck]}], request: {method: GET, url: "`+server.URL+`/x"}}
  - {name: large, when: [{matchers: [alertname=QueueStuck]}], request: {url: "`+server.URL+`/large"}}
`))
	b.waitAction("large", "stopped 1/1 success")
	b.waitAction("get", "stopped 2/2 unknown")
	if received.Load() != 2 {
		t.Errorf("%d requests", received.Load())
	}
}

func TestActionEnds(t *testing.T) {
	s := newSite(t, stuck)
	// This one ends well just before its timeout, and leaves something that keeps its output.
	left, _ := script(t, "sleep 1; sleep 30 & exit 0")
	// The shell ends at once, and what it started needs some time.
	children, _ := script(t, `D=$(dirname $0); sh -c "trap 'sleep 1; echo clean > $D/clean; exit' TERM; sleep 20 & wait" >/dev/null 2>&1 & wait`)
	fails, _ := script(t, "sleep 3; exit 3")
	b := startAction(t, s.config(`  - {name: left, timeout: 3s, when: [{query: up}], command: [`+left+`]}
  - {name: children, timeout: 1s, when: [{query: up}], command: [`+children+`]}
  - {name: fails, reset_after: 2s, when: [{matchers: [alertname=QueueStuck]}], command: [`+fails+`]}
`))
	b.waitAction("fails", "running 1/1 running")
	s.fire()
	b.waitAction("children", "stopped 1/1 failed")
	if _, err := os.Stat(filepath.Join(filepath.Dir(children), "clean")); err != nil {
		t.Error("the children had no time to end")
	}
	// Its conditions are over before its end, which does not hide its failure.
	b.waitAction("fails", "unmet 1/1 failed")
	waitFor(t, "the alert", func() bool { return strings.Contains(s.alert("fails"), "the last run failed") })
	b.waitAction("fails", "unmet 0/1 failed")
	b.waitAction("left", "stopped 1/1 success")
}

func TestActionDoubts(t *testing.T) {
	s := newSite(t, stuck)
	path, _ := script(t, "")
	directory := t.TempDir()
	state := `{"version":1,"savedAt":"2026-01-01T00:00:00Z","data":{"a":{"runs":1,"lastEnd":"2136-01-01T00:00:00Z","dryRun":false,"history":[]}}}`
	if err := os.WriteFile(filepath.Join(directory, "actions.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	// Thanos tells in this way that some data is missing.
	s.change(func() {
		s.query = strings.Replace(noSeries, `{"status"`, `{"warnings":["No StoreAPIs matched"],"status"`, 1)
	})
	b := startAction(t, "storage_path: "+directory+"\n"+s.config(`  - {name: a, runs: 2, wait: 1s, when: [{matchers: [alertname=QueueStuck]}], command: [`+path+`]}
  - {name: warned, when: [{query: absent(up)}], command: [`+path+`]}
`))
	b.waitAction("a", "stopped 2/2 success") // The clock was wrong when it was written.
	if got := b.waitAction("warned", "unknown 0/1").Conditions[0].Detail; got != "the data source has a warning: No StoreAPIs matched" {
		t.Errorf("detail: %s", got)
	}
}
