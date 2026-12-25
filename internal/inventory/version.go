package inventory

import (
	"cmp"
	"regexp"
	"strings"
)

// number is a version that can be compared. Projects write them in many ways: v1.2.3, 1.2,
// 17.4-1.pgdg13, go1.27rc1, RELEASE.2026-01-31T10-00-00Z...
type number struct {
	// parts have the digits, without zeros at the start: they may be too long for an integer.
	parts []string
	// before has the parts of what comes before the final version, such as rc and 1. It is empty
	// for a final version.
	before []string
}

var (
	date = regexp.MustCompile(`^[a-zA-Z._/ -]*([0-9]{4})-([0-9]{2})-([0-9]{2})(?:[T_-]([0-9]{2})[-:]([0-9]{2})(?:[-:]([0-9]{2}))?)?`)
	// The prefix is a letter v, or a name. Another text that has a number is not a version.
	digits = regexp.MustCompile(`^[a-zA-Z._/ -]*([0-9]+(?:\.[0-9]+)*)(.*)$`)
	// patch is for the projects that write 9.9p2.
	patch = regexp.MustCompile(`^p([0-9]+)`)
	// The other suffixes are those of a build or of a package, not of an earlier version.
	early = regexp.MustCompile(`(?i)^[.~_-]?(alpha|beta|rc|pre|preview|dev|snapshot|nightly|canary|milestone|ea|a|b|m)(?:[.~_-]?([0-9]+(?:\.[0-9]+)*))?(?:[^a-z0-9]|$)`)
)

// parse returns false if the text has no version.
func parse(text string) (number, bool) {
	text = strings.TrimSpace(text)
	if found := date.FindStringSubmatch(text); found != nil {
		n := number{}
		for _, part := range found[1:] {
			n.parts = append(n.parts, plain(part))
		}
		return n, true
	}
	found := digits.FindStringSubmatch(text)
	if found == nil {
		return number{}, false
	}
	n := number{}
	for part := range strings.SplitSeq(found[1], ".") {
		n.parts = append(n.parts, plain(part))
	}
	if suffix := patch.FindStringSubmatch(found[2]); suffix != nil {
		n.parts = append(n.parts, plain(suffix[1]))
	} else if suffix := early.FindStringSubmatch(found[2]); suffix != nil {
		n.before = []string{stage(suffix[1])}
		if suffix[2] != "" {
			for part := range strings.SplitSeq(suffix[2], ".") {
				n.before = append(n.before, plain(part))
			}
		}
	}
	return n, true
}

func plain(digits string) string { return strings.TrimLeft(digits, "0") }

// stage gives an order to the words: the development, then alpha, beta and the candidates.
func stage(word string) string {
	switch word = strings.ToLower(word); word {
	case "alpha", "a":
		return "1"
	case "beta", "b", "milestone", "m", "ea":
		return "2"
	case "rc", "pre", "preview":
		return "3"
	}
	return ""
}

// compare is negative if n is older than other.
func (n number) compare(other number) int {
	if order := compareParts(n.parts, other.parts); order != 0 {
		return order
	}
	switch {
	case len(n.before) == 0 || len(other.before) == 0:
		return cmp.Compare(len(other.before), len(n.before))
	}
	return compareParts(n.before, other.before)
}

// compareParts compares numbers. The missing ones are zero: 1.2 is 1.2.0.
func compareParts(a, b []string) int {
	for i := range max(len(a), len(b)) {
		x, y := part(a, i), part(b, i)
		if order := cmp.Or(cmp.Compare(len(x), len(y)), cmp.Compare(x, y)); order != 0 {
			return order
		}
	}
	return 0
}

func part(parts []string, i int) string {
	if i < len(parts) {
		return parts[i]
	}
	return ""
}

// size tells how far a newer version is: major, minor or patch.
func (n number) size(newer number) string {
	switch {
	case part(n.parts, 0) != part(newer.parts, 0):
		return "major"
	case part(n.parts, 1) != part(newer.parts, 1):
		return "minor"
	}
	return "patch"
}
