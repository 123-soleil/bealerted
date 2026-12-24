package test

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bealerted/bealerted/internal/channels"
	"github.com/bealerted/bealerted/internal/service"
)

// failureSet has one channel for a server.
func failureSet(t *testing.T, address string, retention time.Duration, previous *channels.Set) *chatNotifier {
	t.Helper()
	n := newChatNotifier(t, "webhook_configs: [{url: '"+address+"/hidden'}]")
	c := parseRouting(t, "route: {receiver: ops}\nreceivers: [{name: ops, webhook_configs: [{url: '"+address+"/hidden'}]}]")
	set, err := channels.New(c, channels.Options{ExternalURL: &url.URL{}, Log: slog.New(slog.DiscardHandler), FailureRetention: retention}, previous)
	if err != nil {
		t.Fatal(err)
	}
	n.set = set
	return n
}

func describeFailures(s channels.Status) string {
	var list []string
	for _, f := range s.Failures {
		list = append(list, fmt.Sprintf("%s lost=%t attempts=%d alerts=%d %v", f.Error, f.Lost, f.Attempts, f.Alerts, f.Labels))
	}
	return strings.Join(list, "\n")
}

func TestFailures(t *testing.T) {
	server := newChatServer(t, chatAnswer(500, "later"), chatAnswer(200, ""), chatAnswer(400, "refused"), chatAnswer(200, ""))
	n := failureSet(t, server.URL, time.Hour, nil)
	want := func(when string, parts ...string) {
		t.Helper()
		got := describeFailures(n.set.Status()[0])
		if len(n.set.Status()[0].Failures) != len(parts) {
			t.Errorf("%s: failures = %s", when, got)
		}
		for i, line := range strings.Split(got, "\n") {
			if i < len(parts) && !strings.Contains(line, parts[i]) || strings.Contains(line, "hidden") {
				t.Errorf("%s: failure %q, want %q", when, line, parts)
			}
		}
	}
	want("at the start")
	before := n.set.Changes()
	if err := n.send(20 * time.Second); err != nil {
		t.Fatal(err)
	}
	later, refused := `lost=false attempts=2 alerts=2 {team="db"}`, `lost=true attempts=1 alerts=2 {team="db"}`
	want("after a retry", later)
	if err := n.send(20 * time.Second); err == nil {
		t.Fatal("no error")
	}
	want("after a refusal", later, refused)
	changes := n.set.Changes()
	if changes <= before {
		t.Error("the failures are not changes")
	}
	if err := n.send(20 * time.Second); err != nil {
		t.Fatal(err)
	}
	want("after a success", later, refused)
	if n.set.Changes() == changes {
		t.Error("the end of the error is not a change")
	}
	changes = n.set.Changes()
	if err := n.send(20 * time.Second); err != nil || n.set.Changes() != changes {
		t.Errorf("a success is a change: %v", err)
	}
	n = failureSet(t, server.URL, time.Hour, n.set)
	want("after a reload", later, refused)
	if n.set.Changes() != changes {
		t.Error("a reload loses the number of changes")
	}

	saved := n.set.Save()
	saved[0].Failures[0].At = time.Now().Add(-2 * time.Hour)
	n = failureSet(t, server.URL, time.Hour, nil)
	n.set.Restore(append(saved, channels.Saved{Receiver: "gone", Channel: "webhook[0]", LastError: "x", LastErrorAt: time.Now()}))
	want("after a restart", refused)
	if got := n.set.Status()[0]; got.LastSent.IsZero() || got.LastError != "" {
		t.Errorf("after a restart: %+v", got)
	}
	n = failureSet(t, server.URL, 0, nil)
	n.set.Restore(saved)
	want("without retention")
	if err := failureSet(t, gone, 0, nil).send(100 * time.Millisecond); err == nil {
		t.Error("no error")
	}

	// They are limited.
	n = failureSet(t, server.URL, time.Hour, nil)
	server.answers = []func(w http.ResponseWriter){}
	for range 105 {
		n.notification.Alerts = nil
		saved[0].Failures = append(saved[0].Failures, channels.Failure{At: time.Now(), Error: "old"})
	}
	n.set.Restore(saved)
	bad := failureSet(t, "http://a/{{ index .Alerts 9 }}", time.Hour, nil)
	bad.set.Restore(saved)
	if err := bad.send(time.Second); err == nil {
		t.Fatal("no error")
	}
	if list := bad.set.Status()[0].Failures; len(list) != 100 || list[99].Attempts != 0 || !strings.Contains(list[99].Error, "invalid template") {
		t.Errorf("%d failures, the last is %+v", len(list), list[len(list)-1])
	}
}

type failureStatus struct {
	Receivers []struct {
		Channels []struct {
			State, LastError string
			Failures         []channels.Failure
		}
	}
	Failures *struct {
		Stored    bool
		Retention float64
	}
}

func (r *running) failures() failureStatus {
	r.t.Helper()
	_, body := r.uiStatus()
	var status failureStatus
	if err := json.Unmarshal([]byte(body), &status); err != nil {
		r.t.Fatal(err)
	}
	return status
}

// The failures remain after a restart, with the alerts, for a short time.
func TestFailuresStored(t *testing.T) {
	r := storedRunning(t, gone)
	file := filepath.Join(r.dir, "state", "failures.json")
	keep := func(o *service.Options) { o.FailureRetention = time.Hour }
	startStored(t, r, keep)
	if status, body := r.post(`[{"labels":{"alertname":"A"}}]`); status != 200 {
		t.Fatalf("status %d: %s", status, body)
	}
	waitForLong(t, "failure", func() bool { return len(r.failures().Receivers[0].Channels[0].Failures) > 0 })
	// It does not wait for the stop, as there may be a crash.
	waitForLong(t, "file", func() bool {
		content, err := os.ReadFile(file)
		return err == nil && strings.Contains(string(content), "connection refused")
	})
	r.stop()
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("file: %v, %v", info, err)
	}
	startStored(t, r, keep)
	status := r.failures()
	if c := status.Receivers[0].Channels[0]; c.State != "error" || !strings.Contains(c.LastError, "connection refused") || len(c.Failures) == 0 || c.Failures[0].Labels["alertname"] != "A" {
		t.Errorf("after a restart: %+v", c)
	}
	if status.Failures == nil || !status.Failures.Stored || status.Failures.Retention != 3600 || !r.metric(`bealerted_storage_last_save_successful{file="failures"} 1`) {
		t.Errorf("failures = %+v", status.Failures)
	}
	r.stop()

	// Without retention, the file is not used.
	content, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	startStored(t, r)
	if status := r.failures(); status.Failures != nil || len(status.Receivers[0].Channels[0].Failures) != 0 {
		t.Errorf("without retention: %+v", status)
	}
	r.stop()
	if after, err := os.ReadFile(file); err != nil || string(after) != string(content) {
		t.Errorf("the file changed: %v", err)
	}
	startStored(t, r, keep, func(o *service.Options) { o.Storage = "" })
	if status := r.failures(); status.Failures == nil || status.Failures.Stored {
		t.Errorf("without storage: %+v", status.Failures)
	}
}
