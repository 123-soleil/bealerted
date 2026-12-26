package test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bealerted/bealerted/internal/incident"
)

func TestIncidentSimilar(t *testing.T) {
	testIncidentSimilar(t, `{path: "`+filepath.Join(t.TempDir(), "a.db")+`"}`)
}

// The names of the alerts are only used here, as the database may have other incidents.
func testIncidentSimilar(t *testing.T, database string) {
	const at = "2026-01-01T10:00:00Z"
	server := newFakeServer(t, "[]")
	b := startProgram(t, incident.Run, `servers: [{name: a, url: "`+server.URL+`/prefix"}]`+"\ndatabase: "+database+"\n")
	// fire replaces the current alerts, and returns their keys by host, or name.
	fire := func(alerts ...string) map[string]string {
		t.Helper()
		list := make([]string, len(alerts))
		for i, labels := range alerts {
			list[i] = fakeAlert(labels, at, free)
		}
		groups := "[" + fakeGroup("ops", list...) + "]"
		server.groups.Store(&groups)
		var keys map[string]string
		waitFor(t, "the alerts", func() bool {
			keys = map[string]string{}
			for _, a := range b.incidentAlerts().Alerts {
				name := a.Labels["host"]
				if name == "" {
					name = a.Labels["alertname"]
				}
				keys[name] = a.ID
				if !slices.ContainsFunc(alerts, func(labels string) bool { return strings.Contains(labels, `"`+name+`"`) }) {
					return false
				}
			}
			return len(keys) == len(alerts)
		})
		return keys
	}
	open := func(title string, keys map[string]string) int64 {
		t.Helper()
		return b.must("POST", "incidents", incident.Change{Title: title, Text: "first", Alerts: slices.Collect(maps.Values(keys))}).ID
	}
	read := func(path string, answer any) {
		t.Helper()
		response, body := b.ask("GET", incidentAPI+path)
		if err := json.Unmarshal([]byte(body), answer); err != nil || response.StatusCode != 200 {
			t.Fatalf("%s: status %d: %s", path, response.StatusCode, body)
		}
	}
	names := map[int64]string{}
	reasons := func(list []incident.Similar) string {
		var lines []string
		for _, one := range list {
			line := names[one.ID]
			for _, r := range one.Reasons {
				line += fmt.Sprintf(" %s", r.Name)
				if r.Same {
					line += "!"
				}
				line += "(" + strings.Join(slices.Sorted(maps.Keys(r.Labels)), ",") + ")"
			}
			lines = append(lines, line)
		}
		return strings.Join(lines, "; ")
	}

	same := open("same", fire(`{"alertname":"SimDisk","host":"db-1","team":"infra"}`))
	names[same] = "same"
	b.must("POST", fmt.Sprintf("incidents/%d/messages", same), incident.Change{Text: "The logs were removed <b>", Status: "resolved"})
	b.must("POST", fmt.Sprintf("incidents/%d/messages", same), incident.Change{Status: "monitoring"})
	b.must("POST", fmt.Sprintf("incidents/%d/messages", same), incident.Change{Status: "resolved"})
	names[open("two", fire(`{"alertname":"SimDisk","host":"db-9","team":"infra"}`, `{"alertname":"SimSlow","host":"web","team":"infra"}`))] = "two"
	names[open("other", fire(`{"alertname":"SimDisk","host":"db-7","team":"web"}`, `{"alertname":"SimOther","host":"db-1","team":"infra"}`))] = "other"
	names[open("alone", fire(`{"alertname":"SimAlone"}`))] = "alone"

	keys := fire(`{"alertname":"SimDisk","host":"db-1","team":"infra"}`, `{"alertname":"SimSlow","host":"web-2","team":"infra"}`, `{"alertname":"SimAlone","host":"x"}`, `{"alertname":"simdisk","host":"y"}`)
	ask := func(hosts ...string) (list []incident.Similar) {
		t.Helper()
		query := url.Values{}
		for _, host := range hosts {
			query.Add("alert", keys[host])
		}
		read("similar?"+query.Encode(), &list)
		return list
	}
	// The same alert is first, then the same name with a common label. A label of another alert, or
	// a name in another case, does not count.
	list := ask("db-1")
	if got := reasons(list); got != "same SimDisk!(host,team); two SimDisk(team)" {
		t.Errorf("one alert: %s", got)
	}
	if one := list[0]; one.Title != "same" || one.Status != "resolved" || one.ResolvedAt.IsZero() || one.LastMessage != "The logs were removed <b>" || one.Reasons[0].Labels["host"] != "db-1" || one.AlertCount != 1 {
		t.Errorf("similar = %+v", one)
	}
	if got := reasons(ask("db-1", "web-2")); got != "two SimDisk(team) SimSlow(team); same SimDisk!(host,team)" {
		t.Errorf("two alerts: %s", got)
	}
	if got := reasons(ask("x")); got != "alone SimAlone()" {
		t.Errorf("without other labels: %s", got)
	}
	if got := ask("y"); got == nil || len(got) != 0 {
		t.Errorf("another case: %+v", got)
	}
	var byKey map[string]incident.Similar
	read("alerts/similar", &byKey)
	if len(byKey) != 3 || names[byKey[keys["db-1"]].ID] != "same" || names[byKey[keys["web-2"]].ID] != "two" || names[byKey[keys["x"]].ID] != "alone" {
		t.Errorf("by alert: %+v", byKey)
	}

	// An incident is not similar to itself, and its alerts are no longer proposed.
	id := open("new", map[string]string{"db-1": keys["db-1"]})
	names[id] = "new"
	read(fmt.Sprintf("incidents/%d/similar", id), &list)
	if got := reasons(list); got != "same SimDisk!(host,team); two SimDisk(team)" {
		t.Errorf("incident: %s", got)
	}
	byKey = nil
	read("alerts/similar", &byKey)
	if _, exists := byKey[keys["db-1"]]; exists || len(byKey) != 2 {
		t.Errorf("by alert: %+v", byKey)
	}
	// Five at most, the most recent ones if they are as similar.
	many := make([]string, 6)
	for i := range many {
		many[i] = fmt.Sprintf(`{"alertname":"SimMany","host":"n%d","rack":"many","team":"a"}`, i)
	}
	all := fire(many...)
	for i := range many {
		names[open("many", map[string]string{"": all[fmt.Sprintf("n%d", i)]})] = fmt.Sprint(i)
	}
	keys = fire(`{"alertname":"SimMany","host":"n9","rack":"many","team":"a"}`)
	if got := reasons(ask("n9")); got != "5 SimMany(rack,team); 4 SimMany(rack,team); 3 SimMany(rack,team); 2 SimMany(rack,team); 1 SimMany(rack,team)" {
		t.Errorf("many: %s", got)
	}
	byKey = nil
	read("alerts/similar", &byKey)
	if got := byKey[keys["n9"]]; names[got.ID] != "5" || len(got.Reasons) != 1 || got.Reasons[0].Same || len(got.Reasons[0].Labels) != 2 {
		t.Errorf("best of many: %+v", got)
	}
	// The best reason is given for each name, whatever the order of the alerts.
	keys = fire(`{"alertname":"SimBest","host":"far","team":"a"}`, `{"alertname":"SimBest","host":"near","team":"a"}`)
	id = open("best", map[string]string{"": keys["far"]})
	names[id] = "best"
	b.must("POST", fmt.Sprintf("incidents/%d/alerts", id), incident.Change{Alerts: []string{keys["near"]}})
	if got := reasons(ask("near")); got != "best SimBest!(host,team)" {
		t.Errorf("best reason for the last alert: %s", got)
	}
	if got := reasons(ask("far")); got != "best SimBest!(host,team)" {
		t.Errorf("best reason for the first alert: %s", got)
	}
	empty := b.must("POST", "incidents", incident.Change{Title: "empty"})
	read(fmt.Sprintf("incidents/%d/similar", empty.ID), &list)
	if len(list) != 0 {
		t.Errorf("without alerts: %+v", list)
	}
	for path, want := range map[string]int{"incidents/999999/similar": 404, "similar": 400, "similar?" + strings.Repeat("alert=a&", 501): 400, "similar?alert=gone": 200} {
		if response, body := b.ask("GET", incidentAPI+path); response.StatusCode != want {
			t.Errorf("%.40s: status %d: %s", path, response.StatusCode, body)
		}
	}
}

// During a storm, the comparisons must not stop the others, who write what they do.
func TestIncidentSimilarStorm(t *testing.T) {
	const current, incidents = 500, 6
	alerts := make([]string, current)
	for i := range alerts {
		alerts[i] = fakeAlert(fmt.Sprintf(`{"alertname":"InstanceDown","cluster":"a","env":"b","job":"c","region":"d","team":"e","namespace":"f","service":"g","instance":"%d","pod":"%d"}`, i, i), "2026-01-01T10:00:00Z", free)
	}
	server := newFakeServer(t, "["+fakeGroup("ops", alerts...)+"]")
	b := startProgram(t, incident.Run, `servers: [{name: a, url: "`+server.URL+`/prefix"}]`+"\ndatabase: {path: \""+filepath.Join(t.TempDir(), "a.db")+"\"}\n")
	waitFor(t, "the alerts", func() bool { return len(b.incidentAlerts().Alerts) == current })
	var keys []string
	for _, a := range b.incidentAlerts().Alerts {
		keys = append(keys, a.ID)
	}
	for range incidents {
		i := b.must("POST", "incidents", incident.Change{Title: "x", Alerts: keys})
		b.must("POST", fmt.Sprintf("incidents/%d/messages", i.ID), incident.Change{Status: "resolved"})
	}
	// It took more than the 10 s of a request.
	response, answer := b.ask("GET", incidentAPI+"alerts/similar")
	var found map[string]incident.Similar
	if err := json.Unmarshal([]byte(answer), &found); err != nil || response.StatusCode != 200 || len(found) != current {
		t.Fatalf("status %d, %d alerts, %v", response.StatusCode, len(found), err)
	}
	for _, one := range found {
		if one.ID != incidents || len(one.Reasons) != 1 || !one.Reasons[0].Same || len(one.Reasons[0].Labels) != 9 {
			t.Fatalf("similar = %+v", one)
		}
	}
}
