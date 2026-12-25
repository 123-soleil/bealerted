package inventory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bealerted/bealerted/internal/watch"
)

// repositoryAdvisory is one that a project published on GitHub. OSV has it later, or never.
type repositoryAdvisory struct {
	ID        string    `json:"ghsa_id"`
	CVE       string    `json:"cve_id"`
	Link      string    `json:"html_url"`
	Summary   string    `json:"summary"`
	Severity  string    `json:"severity"`
	Withdrawn time.Time `json:"withdrawn_at"`
	Packages  []struct {
		Package struct {
			Ecosystem string `json:"ecosystem"`
			Name      string `json:"name"`
		} `json:"package"`
		// Range and Patched are written by hand, in many ways.
		Range   string `json:"vulnerable_version_range"`
		Patched string `json:"patched_versions"`
	} `json:"vulnerabilities"`
}

// gitHubEcosystems are the names of GitHub for those of OSV.
var gitHubEcosystems = map[string]string{
	"Go": "go", "npm": "npm", "PyPI": "pip", "crates.io": "rust", "RubyGems": "rubygems", "Packagist": "composer", "NuGet": "nuget", "Maven": "maven", "Hex": "erlang", "Pub": "pub",
}

var (
	nextCursor = regexp.MustCompile(`[?&]after=([^&>]+)[^>]*>;\s*rel="next"`)
	comparator = regexp.MustCompile(`^(>=|<=|>|<|=)?\s*(v?[0-9]+(?:\.[0-9]+)*(?:[.+~-][0-9A-Za-z.+~-]*)?|[A-Za-z]+\.[0-9]{4}-[0-9]{2}-[0-9]{2}[0-9TZ-]*)(?:[\s,]+(?:and\s+)?|$)`)
	through    = regexp.MustCompile(`^(v?[0-9][0-9A-Za-z.-]*?)(?:\s+-\s+|\s*through\s*)(v?[0-9][0-9A-Za-z.-]*)$`)
	either     = regexp.MustCompile(`\|\||;`)
	anyVersion = regexp.MustCompile(`[0-9]{4}-[0-9]{2}-[0-9]{2}[0-9TZ-]*|[0-9]+(?:\.[0-9]+)+(?:-?(?:rc|alpha|beta)[.-]?[0-9]*)?`)
	module     = regexp.MustCompile(`/v([0-9]{1,9})$`)
)

// advisories returns those that a project published.
func (g *gitHub) advisories(ctx context.Context, repository string) ([]repositoryAdvisory, error) {
	return g.published.get(repository, func() ([]repositoryAdvisory, error) {
		var all []repositoryAdvisory
		query := url.Values{"per_page": {strconv.Itoa(pageSize)}, "state": {"published"}}
		for range maxPages {
			response, err := g.ask(ctx, repository, "security-advisories", query)
			if err != nil {
				return nil, err
			}
			var list []repositoryAdvisory
			if err := json.Unmarshal(response.Body, &list); err != nil {
				return nil, errNotGitHub
			}
			all = append(all, list...)
			next := nextCursor.FindStringSubmatch(response.Header.Get("Link"))
			if next == nil {
				return all, nil
			}
			cursor, err := url.QueryUnescape(next[1])
			if err != nil {
				return nil, errNotGitHub
			}
			query.Set("after", cursor)
		}
		return nil, errors.New("the repository has too many vulnerabilities to read them all")
	})
}

// published returns what a project tells about the package of a service.
func (v *Vulnerabilities) published(list []repositoryAdvisory) []advisory {
	var all []advisory
	for _, one := range list {
		if !one.Withdrawn.IsZero() {
			continue
		}
		a := advisory{source: ofProject, id: cmp.Or(one.CVE, one.ID), names: []string{one.ID}, link: one.Link, severity: severity(one.Severity), summary: summary(one.Summary)}
		if one.CVE != "" {
			a.names = append(a.names, one.CVE)
		}
		for _, p := range one.Packages {
			name := strings.TrimSpace(p.Package.Name)
			// A repository may have several packages. A name that is not the one of an ecosystem tells nothing.
			if ecosystem := gitHubEcosystems[v.Ecosystem]; v.Package != "" && ecosystem != "" && strings.EqualFold(p.Package.Ecosystem, ecosystem) && !strings.EqualFold(name, v.Package) {
				continue
			}
			a.ranges = append(a.ranges, written(name, p.Range, p.Patched)...)
		}
		if len(a.ranges) > 0 {
			all = append(all, a)
		}
	}
	return all
}

// written reads the versions that a project wrote by hand. What it does not understand affects the
// versions before those that have the correction or, without any, all of them.
func written(name, text, patched string) []affected {
	ranges, understood := []affected(nil), true
	for segment := range slices.Values(either.Split(text, -1)) {
		if segment = strings.TrimSpace(segment); segment == "" {
			continue
		}
		some, ok := comparisons(through.ReplaceAllString(segment, ">= $1, <= $2"))
		understood = understood && ok
		ranges = append(ranges, some...)
	}
	if !understood || len(ranges) == 0 {
		ranges = []affected{{{kind: "introduced"}}}
	}
	for i, one := range ranges {
		if len(one) == 1 { // Without an end.
			ranges[i] = until(one[0], patched, name)
		} else if end := &one[1]; end.kind == "last_affected" {
			if after := corrections(patched, end.at); len(after) > 0 {
				end.next = after[0].text
			}
		}
	}
	return ranges
}

// comparisons reads a list such as ">= 1.0, < 1.2".
func comparisons(text string) (all []affected, ok bool) {
	type comparison struct {
		operator string
		change   change
	}
	var list []comparison
	for text != "" {
		found := comparator.FindStringSubmatch(text)
		if found == nil {
			return nil, false
		}
		n, valid := parse(found[2])
		if !valid {
			return nil, false
		}
		text = text[len(found[0]):]
		list = append(list, comparison{found[1], change{at: n, text: watch.OneLine(found[2])}})
	}
	start := func(c comparison) (change, bool) {
		c.change.kind = "introduced"
		return c.change, strings.HasPrefix(c.operator, ">") // The one of > counts too: it is better to tell too much.
	}
	end := func(c comparison) (change, bool) {
		c.change.kind = map[string]string{"<": "fixed", "<=": "last_affected"}[c.operator]
		return c.change, c.change.kind != ""
	}
	if len(list) == 2 { // In any order.
		if _, first := end(list[0]); first {
			slices.Reverse(list)
		}
	}
	for len(list) > 0 {
		one := list[0]
		if one.operator == "=" || one.operator == "" {
			from, to := one.change, one.change
			from.kind, to.kind = "introduced", "last_affected"
			all, list = append(all, affected{from, to}), list[1:]
			continue
		}
		if to, is := end(one); is {
			if len(list) > 1 || len(all) > 0 {
				return nil, false
			}
			return []affected{{{kind: "introduced"}, to}}, true
		}
		from, _ := start(one)
		if len(list) == 1 {
			return append(all, affected{from}), true
		}
		to, is := end(list[1])
		if !is {
			return nil, false
		}
		all, list = append(all, affected{from, to}), list[2:]
	}
	return all, true
}

// corrections reads the versions after another one, in their order.
func corrections(patched string, after number) []change {
	var all []change
	for _, text := range anyVersion.FindAllString(patched, -1) {
		if n, ok := parse(text); ok && n.compare(after) > 0 {
			all = append(all, change{at: n, kind: "fixed", text: text})
		}
	}
	slices.SortFunc(all, func(a, b change) int { return a.at.compare(b.at) })
	return all
}

// until ends a range with the versions that have the correction: each one is for its minor version,
// and the last one for all those that follow.
func until(start change, patched, name string) affected {
	ends := corrections(patched, start.at)
	all := affected{start}
	for i, one := range ends {
		if i > 0 {
			before := ends[i-1].at
			next, err := strconv.ParseUint("0"+part(before.parts, 1), 10, 32)
			again := number{parts: []string{part(before.parts, 0), strconv.FormatUint(next+1, 10)}}
			if err == nil && again.compare(one.at) < 0 {
				all = append(all, change{at: again, kind: "introduced"})
			}
		}
		all = append(all, one)
	}
	if found := module.FindStringSubmatch(name); found != nil && len(ends) == 0 {
		// A module of Go such as example.com/lib/v2 has only the versions 2.
		if major, err := strconv.ParseUint(found[1], 10, 32); err == nil {
			all = append(all, change{at: number{parts: []string{strconv.FormatUint(major+1, 10)}}, kind: "fixed"})
		}
	}
	return all
}
