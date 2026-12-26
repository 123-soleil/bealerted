package action

import (
	"fmt"
	"slices"
	"time"

	"github.com/prometheus/common/model"

	"github.com/bealerted/bealerted/internal/storage"
)

// use is a run that counts in a limit. The actions cannot tell it: one may leave the configuration.
type use struct {
	Action    string    `json:"action"`
	StartedAt time.Time `json:"startedAt"`
	// EndedAt is zero while the action runs.
	EndedAt time.Time `json:"endedAt,omitzero"`
	// DryRun only counts for the actions that are tried too.
	DryRun bool `json:"dryRun,omitempty"`
}

func readUsed(directory *storage.Directory, now time.Time) (map[string][]*use, error) {
	used := map[string][]*use{}
	if _, err := directory.Read(limitsFile, &used); err != nil {
		return nil, err
	}
	for name, uses := range used {
		used[name] = slices.DeleteFunc(uses, func(u *use) bool { return u == nil })
		for _, u := range used[name] {
			if u.EndedAt.IsZero() || u.EndedAt.After(now) { // ba-action stopped during this run, or the clock was wrong.
				u.EndedAt = now
			}
		}
	}
	return used, nil
}

// limited tells which limit holds the action. A request for an approval remains: it is only a matter
// of time. The lock must be held.
func (a *actions) limited(e *entry, now time.Time) hold {
	for _, l := range a.config.Limits {
		if !slices.Contains(e.action.Limits, l.Name) {
			continue
		}
		var running []string
		var ends []time.Time
		for _, u := range a.used[l.Name] {
			switch {
			case u.DryRun && !e.action.DryRun:
			case u.EndedAt.IsZero():
				running = append(running, u.Action)
			case u.EndedAt.Add(l.Per).After(now):
				ends = append(ends, u.EndedAt)
			}
		}
		if l.AtOnce > 0 && len(running) >= l.AtOnce {
			return hold{reason: fmt.Sprintf("the limit %s allows %s at once: %s", l.Name, runs(l.AtOnce), some(running))}
		}
		// How many must be old enough before the next one.
		if more := len(running) + len(ends) - l.Runs; l.Runs > 0 && more >= 0 {
			one := hold{reason: fmt.Sprintf("the limit %s allows %s in %s", l.Name, runs(l.Runs), model.Duration(l.Per))}
			if slices.SortFunc(ends, time.Time.Compare); more < len(ends) {
				one.until = ends[more].Add(l.Per)
			}
			return one
		}
	}
	return hold{}
}

func runs(n int) string {
	if n == 1 {
		return "1 run"
	}
	return fmt.Sprintf("%d runs", n)
}

// take counts a run in the limits of the action, once the disk knows it. The lock must be held.
func (a *actions) take(e *entry, now time.Time) ([]*use, error) {
	if len(e.action.Limits) == 0 {
		return nil, nil
	}
	uses := make([]*use, len(e.action.Limits))
	for i, name := range e.action.Limits {
		uses[i] = &use{Action: e.action.Name, StartedAt: now, DryRun: e.action.DryRun}
		if e.action.DryRun {
			uses[i].EndedAt = now
		}
		a.used[name] = append(a.used[name], uses[i])
	}
	return uses, a.trim(now)
}

// giveBack forgets a run that did not start. The disk may still count it, until the next one.
func (a *actions) giveBack(uses []*use) {
	for name, all := range a.used {
		a.used[name] = slices.DeleteFunc(all, func(u *use) bool { return slices.Contains(uses, u) })
	}
}

// trim forgets the runs that no longer count, and writes the others. The lock must be held.
func (a *actions) trim(now time.Time) error {
	if len(a.config.Limits) == 0 && len(a.used) == 0 {
		return nil
	}
	for name, all := range a.used {
		i := slices.IndexFunc(a.config.Limits, func(l Limit) bool { return l.Name == name })
		all = slices.DeleteFunc(all, func(u *use) bool {
			return !u.EndedAt.IsZero() && (i < 0 || !u.EndedAt.Add(a.config.Limits[i].Per).After(now))
		})
		if a.used[name] = all; len(all) == 0 {
			delete(a.used, name)
		}
	}
	return a.storage.Write(limitsFile, now, a.used)
}
