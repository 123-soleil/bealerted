package inventory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/bealerted/bealerted/internal/httpclient"
	"github.com/bealerted/bealerted/internal/watch"
)

const (
	osvURL = "https://api.osv.dev"
	// osvPage is where people read about a vulnerability.
	osvPage = "https://osv.dev/vulnerability/"
	// defaultEcosystem has the programs that run on servers, such as PostgreSQL or Grafana.
	defaultEcosystem = "Bitnami"
	maxSummary       = 300
)

// ecosystems are those of OSV whose versions are compared as here. The ones of the distributions
// have other rules.
var ecosystems = []string{"Bitnami", "Go", "npm", "PyPI", "crates.io", "RubyGems", "Packagist", "NuGet", "Maven", "Hex", "Pub"}

// severities have the most serious first. A vulnerability may have none.
var severities = []string{"critical", "high", "medium", "low"}

// Vulnerabilities tells where the known vulnerabilities of a service are.
type Vulnerabilities struct {
	// Ecosystem and Package are the names in OSV. They are empty without it.
	Ecosystem, Package string
	// GitHub is the repository whose advisories are read too. It may be empty.
	GitHub string
	// MinSeverity leaves out those that are less serious. It may be empty.
	MinSeverity string
	// Ignore has the names of those that do not matter here, such as CVE-2026-1234.
	Ignore []string
}

// same tells whether the answers of the servers are the same ones.
func (v *Vulnerabilities) same(other *Vulnerabilities) bool {
	return v != nil && other != nil && v.Ecosystem == other.Ecosystem && v.Package == other.Package && v.GitHub == other.GitHub
}

// Vulnerability is one that a version that runs has.
type Vulnerability struct {
	// ID is the CVE if there is one.
	ID string `json:"id"`
	// Severity may be empty.
	Severity string `json:"severity,omitempty"`
	Summary  string `json:"summary,omitempty"`
	Link     string `json:"link"`
	// Versions are those that run and have it.
	Versions []string `json:"versions"`
	// Fixed is the first version without it, for all of them. It may be empty.
	Fixed string `json:"fixed,omitempty"`
}

// ofProject is the source of the advisories that a project publishes. The others are the databases
// of OSV, such as GHSA for the ones that GitHub has checked.
const ofProject = "project"

// trust gives the order of the sources, for the versions. The projects write them by hand, and the
// database of Go often does not know where a vulnerability ends.
func trust(source string) int {
	switch source {
	case "GHSA":
		return 0
	case ofProject:
		return 2
	case "GO":
		return 3
	}
	return 1
}

// advisory is what a source knows about a vulnerability of a package.
type advisory struct {
	source                      string
	id, severity, summary, link string
	// names are all those that it has.
	names  []string
	ranges []affected
	// versions are affected too, whatever the ranges.
	versions []number
}

// affected has the changes in the order of the versions.
type affected []change

type change struct {
	at number
	// kind is introduced, fixed or last_affected, and text the version as it is written.
	kind, text string
	// next is the first version with the correction after a last_affected, if it is known.
	next string
}

// has tells whether a version is affected, and the first one that no longer is.
func (a affected) has(version number) (bool, string) {
	vulnerable := false
	for _, c := range a {
		order := version.compare(c.at)
		switch c.kind {
		case "introduced":
			vulnerable = vulnerable || order >= 0
		case "fixed":
			if order >= 0 {
				vulnerable = false
			} else if vulnerable {
				return true, c.text
			}
		case "last_affected":
			if order > 0 {
				vulnerable = false
			} else if vulnerable {
				return true, c.next
			}
		}
	}
	return vulnerable, ""
}

func (a *advisory) has(version number) (bool, string) {
	for _, one := range a.ranges {
		if found, fixed := one.has(version); found {
			return true, fixed
		}
	}
	return slices.ContainsFunc(a.versions, func(v number) bool { return v.compare(version) == 0 }), ""
}

// vulnerable returns the vulnerabilities of the versions that run, the most serious first.
func (v *Vulnerabilities) vulnerable(all []advisory, running []Version) []Vulnerability {
	found := []Vulnerability{}
	numbers := make([]number, len(running))
	for i, version := range running {
		numbers[i], _ = parse(version.Version)
	}
	for i := range all {
		a := &all[i]
		if v.MinSeverity != "" && a.severity != "" && slices.Index(severities, a.severity) > slices.Index(severities, v.MinSeverity) ||
			slices.ContainsFunc(v.Ignore, func(name string) bool {
				return slices.ContainsFunc(a.names, func(other string) bool { return strings.EqualFold(name, other) })
			}) {
			continue
		}
		one := Vulnerability{ID: a.id, Severity: a.severity, Summary: a.summary, Link: a.link}
		var ends []string
		for k, version := range running {
			if has, fixed := a.has(numbers[k]); has {
				ends = append(ends, fixed)
				one.Versions = append(one.Versions, version.Version)
			}
		}
		if one.Fixed = last(ends); len(one.Versions) > 0 {
			found = append(found, one)
		}
	}
	slices.SortFunc(found, func(a, b Vulnerability) int {
		return cmp.Or(cmp.Compare(rank(a.Severity), rank(b.Severity)), cmp.Compare(b.ID, a.ID))
	})
	return found
}

// last returns the newest of the versions, or an empty text if one of them is unknown.
func last(versions []string) string {
	newest := ""
	for _, version := range versions {
		if version == "" {
			return ""
		}
		if newest == "" || order(version, newest) > 0 {
			newest = version
		}
	}
	return newest
}

func rank(severity string) int {
	if i := slices.Index(severities, severity); i >= 0 {
		return i
	}
	return len(severities)
}

// osv reads the vulnerabilities of the packages. It never tells which version runs.
type osv struct {
	client *httpclient.Client
	cache  *cache[[]advisory]
}

type osvAnswer struct {
	Vulns []struct {
		ID        string    `json:"id"`
		Aliases   []string  `json:"aliases"`
		Summary   string    `json:"summary"`
		Details   string    `json:"details"`
		Withdrawn time.Time `json:"withdrawn"`
		Database  struct {
			// Severity is not always a text.
			Severity any `json:"severity"`
		} `json:"database_specific"`
		Affected []struct {
			Package struct {
				Ecosystem string `json:"ecosystem"`
				Name      string `json:"name"`
			} `json:"package"`
			Ranges []struct {
				Type   string              `json:"type"`
				Events []map[string]string `json:"events"`
			} `json:"ranges"`
			Versions []string `json:"versions"`
			Database struct {
				// End is written by GitHub when no version has a correction, such as < 1.2.
				End any `json:"last_known_affected_version_range"`
			} `json:"database_specific"`
		} `json:"affected"`
	} `json:"vulns"`
	Next string `json:"next_page_token"`
}

func (o *osv) read(ctx context.Context, v *Vulnerabilities) ([]advisory, error) {
	return o.cache.get(v.Ecosystem+" "+v.Package, func() ([]advisory, error) {
		var all []advisory
		token := ""
		for range maxPages {
			query := map[string]any{"package": map[string]string{"ecosystem": v.Ecosystem, "name": v.Package}}
			if token != "" {
				query["page_token"] = token
			}
			body, err := json.Marshal(query)
			if err != nil {
				return nil, err
			}
			response, err := o.client.Post(ctx, httpclient.Request{Path: "/v1/query", ContentType: "application/json", Body: body, MaxResponse: maxAnswer})
			if err != nil {
				return nil, err
			}
			if response.StatusCode != http.StatusOK {
				return nil, fmt.Errorf("HTTP status %s", response.Status)
			}
			var answer osvAnswer
			if err := json.Unmarshal(response.Body, &answer); err != nil {
				return nil, errors.New("the answer is not the one of OSV")
			}
			all = append(all, answer.advisories(v)...)
			if token = answer.Next; token == "" {
				break
			}
		}
		if token != "" {
			return nil, errors.New("the package has too many vulnerabilities to read them all")
		}
		if len(all) == 0 { // A wrong name must not look like a safe program.
			return nil, fmt.Errorf("OSV knows nothing about %s in %s: the name may be wrong", v.Package, v.Ecosystem)
		}
		return all, nil
	})
}

func (o *osvAnswer) advisories(v *Vulnerabilities) []advisory {
	var all []advisory
	for _, one := range o.Vulns {
		if !one.Withdrawn.IsZero() {
			continue
		}
		source, _, _ := strings.Cut(one.ID, "-")
		a := advisory{source: source, id: one.ID, link: osvPage + one.ID, names: append([]string{one.ID}, one.Aliases...)}
		for _, name := range one.Aliases {
			if strings.HasPrefix(name, "CVE-") {
				a.id = name
				break
			}
		}
		if text, ok := one.Database.Severity.(string); ok {
			a.severity = severity(text)
		}
		a.summary = summary(cmp.Or(one.Summary, one.Details))
		for _, where := range one.Affected {
			if where.Package.Ecosystem != v.Ecosystem || !samePackage(v.Ecosystem, where.Package.Name, v.Package) {
				continue
			}
			for _, r := range where.Ranges {
				if r.Type != "GIT" {
					a.ranges = append(a.ranges, changes(r.Events, where.Database.End))
				}
			}
			for _, version := range where.Versions {
				if n, ok := parse(version); ok {
					a.versions = append(a.versions, n)
				}
			}
		}
		if len(a.ranges)+len(a.versions) > 0 {
			all = append(all, a)
		}
	}
	return all
}

var separators = regexp.MustCompile(`[-_.]+`)

// samePackage compares names as their ecosystem does: OSV answers django to Django.
func samePackage(ecosystem, a, b string) bool {
	switch ecosystem {
	case "PyPI":
		return strings.EqualFold(separators.ReplaceAllString(a, "-"), separators.ReplaceAllString(b, "-"))
	case "NuGet", "Packagist":
		return strings.EqualFold(a, b)
	}
	return a == b
}

// severity returns an empty text if it is not one.
func severity(text string) string {
	if text = strings.ToLower(text); text == "moderate" {
		return "medium"
	}
	if !slices.Contains(severities, text) {
		return ""
	}
	return text
}

func summary(text string) string {
	text = watch.OneLine(text)
	if letters := []rune(text); len(letters) > maxSummary {
		return string(letters[:maxSummary]) + "…"
	}
	return text
}

func changes(events []map[string]string, end any) affected {
	var all affected
	closed := false
	for _, event := range events {
		for kind, text := range event {
			// A start that cannot be read is before all the versions, and there is no end if it
			// cannot be read: it is better to tell too much.
			if n, ok := parse(text); ok || kind == "introduced" {
				all = append(all, change{at: n, kind: kind, text: watch.OneLine(text)})
				closed = closed || kind != "introduced"
			}
		}
	}
	if text, ok := end.(string); ok && !closed {
		kind := "fixed"
		text, before := strings.CutPrefix(text, "< ")
		if !before {
			kind = "last_affected"
			text, before = strings.CutPrefix(text, "<= ")
		}
		if n, ok := parse(text); ok && before {
			all = append(all, change{at: n, kind: kind, text: watch.OneLine(text)})
		}
	}
	slices.SortStableFunc(all, func(a, b change) int { return a.at.compare(b.at) })
	return all
}

// ends tells whether no version is affected after some point.
func (a *advisory) ends() bool {
	return !slices.ContainsFunc(a.ranges, func(one affected) bool { return len(one) == 0 || one[len(one)-1].kind == "introduced" })
}

// merge gathers what several sources say about the same vulnerability. The versions are those of the
// first one of them, and those of the project if it tells where they end: the versions of a module of
// Go are sometimes not those of its program. The others could tell that all the versions are affected.
func merge(all []advisory) []advisory {
	slices.SortStableFunc(all, func(a, b advisory) int { return cmp.Compare(trust(a.source), trust(b.source)) })
	var merged []advisory
	known := map[string]int{}
	for _, a := range all {
		place, exists := -1, false
		for _, name := range a.names {
			if place, exists = known[name]; exists {
				break
			}
		}
		if !exists {
			place = len(merged)
			merged = append(merged, a)
		} else {
			m := &merged[place]
			if a.source == m.source || a.source == ofProject && a.ends() || len(m.ranges)+len(m.versions) == 0 {
				m.ranges, m.versions = slices.Concat(m.ranges, a.ranges), slices.Concat(m.versions, a.versions)
			}
			m.severity, m.summary = cmp.Or(m.severity, a.severity), cmp.Or(m.summary, a.summary)
			m.names = slices.Concat(m.names, a.names) // Never in place: other services have the same ones.
		}
		for _, name := range a.names {
			known[name] = place
		}
	}
	return merged
}
