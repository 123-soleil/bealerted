package test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bealerted/bealerted/internal/inventory"
)

const inventoryAPI = "/api/ba-inventory/v1/"

// projects is a server that gives a text or a status for each path, with the query.
type projects struct {
	*httptest.Server
	mu       sync.Mutex
	answers  map[string]string
	requests []*http.Request
}

func newProjects(t *testing.T, answers map[string]string) *projects {
	t.Helper()
	p := &projects{answers: answers}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		p.mu.Lock()
		p.requests = append(p.requests, r)
		answer, exists := p.answers[r.URL.Path]
		if paged, ok := p.answers[r.URL.Path+"#"+r.URL.Query().Get("page")]; ok {
			answer, exists = paged, true
		}
		p.mu.Unlock()
		if to, moved := strings.CutPrefix(answer, "to "); moved {
			http.Redirect(w, r, to, http.StatusFound)
			return
		}
		if limit, closed := strings.CutPrefix(answer, "closed until "); closed {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", limit)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if code, err := strconv.Atoi(answer); err == nil && code >= 400 {
			w.WriteHeader(code)
			_, _ = io.WriteString(w, "secret-page")
			return
		}
		if !exists {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *projects) set(path, answer string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.answers[path] = answer
}

// asked counts the requests to a path.
func (p *projects) asked(path string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, r := range p.requests {
		if r.URL.Path == path {
			n++
		}
	}
	return n
}

func (b *board) inventory() map[string]inventory.Status {
	b.t.Helper()
	_, body := b.ask("GET", inventoryAPI+"services")
	var view inventory.View
	if err := json.Unmarshal([]byte(body), &view); err != nil {
		b.t.Fatalf("%v: %s", err, body)
	}
	all := map[string]inventory.Status{}
	for _, s := range view.Services {
		all[s.Name] = s
	}
	return all
}

// inventoryLine writes a service on a line: "update minor: 1.2 < 1.3".
func inventoryLine(s inventory.Status) string {
	var running []string
	for _, one := range s.Running {
		text := one.Version
		if len(one.Instances) > 0 {
			text += "(" + strings.Join(one.Instances, " ") + ")"
		}
		running = append(running, text)
	}
	latest := "none"
	if s.Latest != nil {
		latest = s.Latest.Version
	}
	return strings.TrimSpace(s.State+" "+s.Size) + ": " + strings.Join(running, " ") + " < " + latest
}

// waitInventory waits until each service has been read once.
func (b *board) waitInventory(want map[string]string) {
	b.t.Helper()
	waitFor(b.t, "the versions", func() bool {
		for _, s := range b.inventory() {
			if s.RunningCheck.ReadAt.IsZero() && s.RunningCheck.Error == "" || s.LatestCheck != nil && s.LatestCheck.ReadAt.IsZero() && s.LatestCheck.Error == "" {
				return false
			}
		}
		return true
	})
	for name, s := range b.inventory() {
		if got := inventoryLine(s); got != want[name] {
			b.t.Errorf("%s: %s, want %s (%s, %+v, %+v)", name, got, want[name], s.Reason, s.RunningCheck, s.LatestCheck)
		}
	}
}

func TestInventoryCompare(t *testing.T) {
	answers, want := map[string]string{}, map[string]string{}
	server := newProjects(t, answers)
	config := "services:\n"
	for i, tt := range []struct{ running, latest, state string }{
		{"1.2.3", "v1.2.3", "current"},
		{"1.2", "1.2.0", "current"},
		{"1.2.3", "1.10.0", "update minor"},
		{"1.9.9", "1.10", "update minor"},
		{"v1.2.3", "2.0.0", "update major"},
		{"1.2.3", "1.2.4", "update patch"},
		{"2.0.0", "1.9.0", "current"}, // The project is behind: a version built by the team.
		{"2.0.0-rc.1", "2.0.0", "update patch"},
		{"2.0.0-beta.2", "2.0.0", "update patch"},
		{"17.4-1.pgdg13+1", "17.4", "current"},
		{"0.10.0-7-g7bb7932", "0.10.0", "current"},
		{"8.0.44-0ubuntu0.24.04.1", "8.0.45", "update patch"},
		{"go1.27.4", "go1.27.5", "update patch"},
		{"OpenSSH_9.9p1", "9.9p2", "update patch"},
		{"RELEASE.2025-09-07T16-13-09Z", "RELEASE.2025-10-15T17-29-55Z", "update minor"},
		{"RELEASE.2025-10-15T17-29-55Z", "RELEASE.2025-10-15T17-29-55Z", "current"},
		{"20261225123456789012345", "20261225123456789012346", "update major"},
		{"latest", "1.0", "unknown"},
		{"Error: 42", "1.0", "unknown"},
	} {
		name := fmt.Sprintf("s%d", i)
		answers["/"+name+"/running"], answers["/"+name+"/latest"] = tt.running+"\n", tt.latest
		config += fmt.Sprintf("  - {name: %s, version: {url: %q}, latest: {url: %q}}\n", name, server.URL+"/"+name+"/running", server.URL+"/"+name+"/latest")
		want[name] = tt.state + ": " + tt.running + " < " + tt.latest
	}
	b := startProgram(t, inventory.Run, config)
	b.waitInventory(want)
	if reason := b.inventory()["s17"].Reason; reason != `"latest" cannot be compared` {
		t.Errorf("reason: %s", reason)
	}
}

func TestInventoryPages(t *testing.T) {
	server := newProjects(t, map[string]string{
		"/health": `{"build": {"version": "1.4.0"}, "number": 1.10, "list": [{"v": "1.0"}, {"v": "1.12"}, {"v": "2.0-rc1"}, {"v": null}]}`,
		"/page":   `<a href="app-1.3.0.tgz"> <a href="app-1.20.1.tgz"> <a href="other-9.0.tgz"> <a href="app-1.21.0-beta1.tgz">`,
		"/moved":  "to /health", "/elsewhere": "to http://127.0.0.2:1/", "/down": "500", "/html": "<html>\n<h1>Log in</h1>",
	})
	at := func(path, more string) string { return `{url: "` + server.URL + path + `"` + more + "}" }
	b := startProgram(t, inventory.Run, `services:
  - {name: json, version: `+at("/health", ", json: build.version")+`, latest: `+at("/health", `, json: "list.*.v"`)+`}
  - {name: number, version: `+at("/health", ", json: number")+`, latest: `+at("/health", ", json: list.0.v")+`}
  - {name: before, version: `+at("/health", ", json: build.version")+`, latest: `+at("/health", `, json: "list.*.v", prereleases: true`)+`}
  - {name: page, version: `+at("/page", `, pattern: 'app-[0-9.]+[0-9]'`)+`, latest: `+at("/page", `, pattern: 'app-(.*?)\.tgz'`)+`}
  - {name: moved, title: Moved, link: "https://moved.example.com", labels: {team: web}, version: `+at("/moved", ", json: build.version")+`}
  - {name: elsewhere, version: `+at("/elsewhere", ", headers: ['X-Key: secret-key']")+`}
  - {name: down, version: `+at("/down?key=secret-query", "")+`}
  - {name: html, version: `+at("/html", "")+`}
  - {name: nothing, version: `+at("/health", ", json: build.gone")+`}
  - {name: notjson, version: `+at("/html", ", json: a")+`}
  - {name: nomatch, version: `+at("/html", ", pattern: 'v([0-9]+)'")+`}
`)
	b.waitInventory(map[string]string{
		"json": "update minor: 1.4.0 < 1.12", "number": "current: 1.10 < 1.0", "before": "update major: 1.4.0 < 2.0-rc1", "page": "update minor: app-1.3.0 < 1.20.1",
		"moved": "untracked: 1.4.0 < none", "elsewhere": "untracked:  < none", "down": "untracked:  < none", "html": "untracked:  < none",
		"nothing": "untracked:  < none", "notjson": "untracked:  < none", "nomatch": "untracked:  < none",
	})
	all := b.inventory()
	for name, want := range map[string]string{
		"elsewhere": "HTTP status 302 Found: the server redirects elsewhere, use the final address", "down": "HTTP status 500 Internal Server Error",
		"html": "the answer is not a version: json or pattern can tell where it is", "nothing": "the answer has no text at build.gone",
		"notjson": "the answer is not JSON", "nomatch": "nothing matches the pattern",
	} {
		if got := all[name].RunningCheck.Error; got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
	if s := all["moved"]; s.Title != "Moved" || s.Link != "https://moved.example.com" || s.Labels["team"] != "web" || s.LatestCheck != nil {
		t.Errorf("moved: %+v", s)
	}
	_, body := b.ask("GET", inventoryAPI+"services")
	if strings.Contains(body+b.logs.String(), "secret-") {
		t.Errorf("a secret is shown: %s\n%s", body, b.logs)
	}
}

func TestInventoryGitHub(t *testing.T) {
	tags := make([]string, 100)
	for i := range tags {
		tags[i] = fmt.Sprintf(`{"name":"v1.%d.0"}`, i)
	}
	const releases = "/api/v3/repos/acme/%s/releases"
	server := newProjects(t, map[string]string{
		"/version": "1.0.0",
		fmt.Sprintf(releases, "app"): `[
			{"tag_name":"v3.0.0","draft":true},
			{"tag_name":"v2.9.0","prerelease":true},
			{"tag_name":"v2.0.9","html_url":"https://github.com/acme/app/releases/tag/v2.0.9","published_at":"2026-12-02T10:00:00Z"},
			{"tag_name":"v2.1.0","html_url":"https://github.com/acme/app/releases/tag/v2.1.0","published_at":"2026-12-01T10:00:00Z"},
			{"tag_name":"operator-7.0.0"}]`,
		fmt.Sprintf(releases, "tags"):  "[]",
		"/api/v3/repos/acme/tags/tags": "[" + strings.Join(tags, ",") + "]", "/api/v3/repos/acme/tags/tags#2": `[{"name":"v1.250.0"},{"name":"nightly"}]`,
		fmt.Sprintf(releases, "moved"): "to /api/v3/repositories/1", fmt.Sprintf(releases, "empty"): "[]", "/api/v3/repos/acme/empty/tags": "[]",
	})
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("secret-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	service := func(name, latest string) string {
		return "  - {name: " + name + `, version: {url: "` + server.URL + `/version"}, latest: {` + latest + "}}\n"
	}
	github := `github: {url: "` + server.URL + `/api/v3", bearer_token_file: ` + token + "}\n"
	b := startProgram(t, inventory.Run, github+"services:\n"+
		service("app", `github: acme/app, pattern: '^v(.*)'`)+service("operator", `github: acme/app, pattern: '^operator-(.*)'`)+
		service("before", `github: acme/app, pattern: '^v(.*)', prereleases: true`)+service("branch", `github: acme/app, pattern: '^v2\.0\..*'`)+
		service("tags", "github: acme/tags")+service("moved", "github: acme/moved")+service("gone", "github: acme/gone")+service("empty", "github: acme/empty"))
	b.waitInventory(map[string]string{
		"app": "update major: 1.0.0 < 2.1.0", "operator": "update major: 1.0.0 < 7.0.0", "before": "update major: 1.0.0 < 2.9.0", "branch": "update major: 1.0.0 < v2.0.9",
		"tags": "update minor: 1.0.0 < v1.250.0", "moved": "unknown: 1.0.0 < none", "gone": "unknown: 1.0.0 < none", "empty": "unknown: 1.0.0 < none",
	})
	all := b.inventory()
	if latest := all["app"].Latest; latest.Link != "https://github.com/acme/app/releases/tag/v2.1.0" || latest.PublishedAt.Format("2006-01-02") != "2026-12-01" {
		t.Errorf("latest: %+v", latest)
	}
	for name, want := range map[string]string{
		"moved": "this repository has another name now", "gone": "this repository does not exist, or the token cannot read it",
		"empty": "the repository has no release nor tag that can be used",
	} {
		if got := all[name].LatestCheck.Error; got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
	// Four services are the same project: it is asked once.
	if n := server.asked(fmt.Sprintf(releases, "app")); n != 1 {
		t.Errorf("%d requests", n)
	}
	server.mu.Lock()
	for _, r := range server.requests {
		if got := r.Header.Get("Authorization"); strings.HasPrefix(r.URL.Path, "/api/v3/") != (got == "Bearer secret-token") {
			t.Errorf("%s: authorization %q", r.URL.Path, got)
		}
	}
	server.mu.Unlock()

	// Too many requests: nothing else is asked until the time that it gives.
	server.set(fmt.Sprintf(releases, "limited"), "closed until "+strconv.FormatInt(time.Now().Add(30*time.Minute).Unix(), 10))
	server.set(fmt.Sprintf(releases, "denied"), "403")
	b.configure(github + "services:\n" + service("limited", "github: acme/limited"))
	b.reload()
	b.waitInventory(map[string]string{"limited": "unknown: 1.0.0 < none"})
	if got := b.inventory()["limited"].LatestCheck.Error; !strings.HasPrefix(got, "GitHub accepts no more requests until ") {
		t.Errorf("limited: %s", got)
	}
	b.configure(github + "services:\n" + service("denied", "github: acme/denied"))
	b.reload()
	b.waitInventory(map[string]string{"denied": "unknown: 1.0.0 < none"})
	if got := b.inventory()["denied"].LatestCheck.Error; got != "HTTP status 403 Forbidden" {
		t.Errorf("denied: %s", got)
	}
}

func TestInventoryMetrics(t *testing.T) {
	sample := func(labels string) string { return `{"metric":{` + labels + `},"value":[1767225600,"1"]}` }
	vector := func(samples ...string) string {
		return `{"status":"success","data":{"resultType":"vector","result":[` + strings.Join(samples, ",") + `]}}`
	}
	server := newProjects(t, map[string]string{
		"/latest": "1.10.0",
		"/prom/api/v1/query": vector(sample(`"version":"1.10.0","instance":"c:1"`), sample(`"version":"1.9.0","instance":"b:1"`), sample(`"version":"1.10.0","instance":"a:1"`),
			sample(`"version":"1.10.0","instance":"a:1","job":"other"`)),
	})
	config := `datasources: [{name: main, type: prometheus, url: "` + server.URL + `/prom"}]
services: [{name: app, version: {query: app_build_info}, latest: {url: "` + server.URL + `/latest"}}]
`
	b := startProgram(t, inventory.Run, config)
	b.waitInventory(map[string]string{"app": "update minor: 1.9.0(b:1) 1.10.0(a:1 c:1) < 1.10.0"})
	for _, want := range []string{
		`ba_inventory_update_available{service="app"} 1`, `ba_inventory_version_info{latest="1.10.0",running="1.9.0",service="app"} 1`,
		`ba_inventory_check_up{check="running",service="app"} 1`, `ba_inventory_check_up{check="latest",service="app"} 1`,
	} {
		if metrics := b.metrics(); !strings.Contains(metrics, want+"\n") {
			t.Errorf("no %s in %s", want, metrics)
		}
	}

	// A failure is not an answer: the versions remain, and the page tells it.
	refresh := strings.Replace(config, "services:", "latest_interval: 1m\nservices:", 1)
	b.configure(refresh) // refresh_interval is 1s in the tests.
	for answer, want := range map[string]string{
		"500": "HTTP status 500", vector(): "the query finds no series", vector(sample(`"instance":"a:1"`)): `a series has no label "version"`,
	} {
		server.set("/prom/api/v1/query", answer)
		waitFor(t, want, func() bool { return strings.Contains(b.inventory()["app"].RunningCheck.Error, want) })
		s := b.inventory()["app"]
		if got := inventoryLine(s); got != "update minor: 1.9.0(b:1) 1.10.0(a:1 c:1) < 1.10.0" || s.RunningCheck.ReadAt.IsZero() {
			t.Errorf("after %s: %s", want, got)
		}
	}
	b.waitMetric(`ba_inventory_check_up{check="running",service="app"} 0`)

	// A reload keeps what did not change, and does not ask the project again.
	asked := server.asked("/latest")
	b.reload()
	if s := b.inventory()["app"]; len(s.Running) != 2 || s.Latest == nil {
		t.Errorf("after a reload: %+v", s)
	}
	server.set("/prom/api/v1/query", vector(sample(`"version":"1.10.0"`)))
	waitFor(t, "the end of the update", func() bool { return inventoryLine(b.inventory()["app"]) == "current: 1.10.0 < 1.10.0" })
	b.waitMetric(`ba_inventory_update_available{service="app"} 0`)
	if n := server.asked("/latest"); n != asked {
		t.Errorf("the project was asked %d times more", n-asked)
	}
	waitFor(t, "the log", func() bool {
		return strings.Contains(b.logs.String(), `msg="the version that runs is read again" service=app`)
	})
	b.configure("services: []")
	b.reloadFails("services must have at least one service")
	if len(b.inventory()) != 1 {
		t.Error("an invalid configuration changed something")
	}
}

func TestInventoryAccess(t *testing.T) {
	server := newProjects(t, map[string]string{"/v": "1"})
	b := startProgram(t, inventory.Run, `accounts: {users: [{name: bob, password_hash: "`+hashed(t, "two")+`"}]}
services: [{name: a, version: {url: "`+server.URL+`/v"}}]
`)
	for path, want := range map[string]int{
		"/ba-inventory/": 200, "/ba-inventory/app.js": 200, "/-/ready": 200, "/ba-inventory/gone": 404, inventoryAPI + "services": 401, inventoryAPI + "session": 401, "/metrics": 401,
	} {
		if response, _ := b.ask("GET", path); response.StatusCode != want {
			t.Errorf("%s: status %d, want %d", path, response.StatusCode, want)
		}
	}
	b.user, b.passwd = "bob", "two"
	response, _ := b.ask("GET", inventoryAPI+"services")
	if response.StatusCode != 200 {
		t.Fatalf("bob: status %d", response.StatusCode)
	}
	waitFor(t, "the version", func() bool { return len(b.inventory()["a"].Running) == 1 })
	response, _ = b.ask("GET", inventoryAPI+"services")
	if again, _ := b.ask("GET", inventoryAPI+"services", "If-None-Match", response.Header.Get("ETag")); again.StatusCode != 304 {
		t.Errorf("nothing new: status %d", again.StatusCode)
	}
}

func TestInventoryConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.yml")
	const version, sources = "version: {url: 'http://a'}", "datasources: [{name: m, type: prometheus, url: 'http://m'}]\n"
	service := func(fields string) string { return "services: [{name: a, " + fields + "}]\n" }
	for config, want := range map[string]string{
		service(version): "",
		sources + service("version: {query: up, label: v, pattern: 'v(.*)'}, latest: {github: a/b.c}"): "",
		"":                              "the configuration is empty",
		"web: {}":                       "services must have at least one service",
		"services: [{" + version + "}]": "name is required",
		"services: [{name: a}]":         "version is required",
		"services: [a]":                 "service must be a mapping",
		"services: [{name: a, " + version + "}, {name: a, " + version + "}]": `service "a" is defined twice`,
		service(version + ", x: 1"):                                                          `unknown field "x" in service`,
		service(version + ", link: 'javascript:1'"):                                          "invalid link",
		service("version: {}"):                                                               "version needs url or query",
		service("version: {url: a}"):                                                         "invalid url",
		service("version: {url: 'http://u:p@a'}"):                                            "must not hold credentials",
		service("version: {url: 'http://a', label: v}"):                                      "label needs query",
		service("version: {query: up}"):                                                      "datasource is required, as the configuration has 0 data sources",
		sources + service("version: {query: up, datasource: x}"):                             `unknown data source "x"`,
		sources + service("version: {datasource: m}"):                                        "query is required",
		sources + service("version: {query: up, url: 'http://a'}"):                           "url cannot be used with query",
		sources + service("version: {query: up, json: a}"):                                   "json cannot be used with query",
		service("version: {url: 'http://a', json: a..b}"):                                    "invalid json",
		service("version: {url: 'http://a', pattern: '('}"):                                  "invalid pattern",
		service("version: {url: 'http://a', pattern: '(a)(b)'}"):                             "pattern must have one group at most",
		service("version: {url: 'https://a', tls: {ca_file: gone}}"):                         "gone",
		service(version + ", latest: {}"):                                                    "latest needs github or url",
		service(version + ", latest: {github: a}"):                                           "invalid github, want owner/name",
		service(version + ", latest: {github: a/..}"):                                        "invalid github, want owner/name",
		service(version + ", latest: {github: a/b, url: 'http://a'}"):                        "url cannot be used with github",
		"refresh_interval: 0s\n" + service(version):                                          "refresh_interval must be at least 1s",
		"latest_interval: 1s\n" + service(version):                                           "latest_interval must be at least 1m",
		"github: {url: x}\n" + service(version):                                              "invalid url",
		"datasources: [{name: l, type: victorialogs, url: 'http://m'}]\n" + service(version): `unknown type "victorialogs", want victoriametrics or prometheus`,
		"datasources: [{name: m, type: prometheus}]\n" + service(version):                    "url is required",
	} {
		if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
		var out, logs strings.Builder
		code := inventory.Run(t.Context(), []string{"check", "--config", path}, "1", &out, &logs)
		if want == "" && (code != 0 || !strings.Contains(out.String(), "valid, services: 1")) || want != "" && (code != 1 || !strings.Contains(logs.String(), want)) {
			t.Errorf("%s: code %d, want %q: %s", config, code, want, logs.String())
		}
	}
}
