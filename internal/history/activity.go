package history

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"time"
)

// slot is the precision of the totals: the days of all the time zones start at a multiple of it.
const slot = 15 * time.Minute

// key is what is counted: the alerts that started in a slot, all of them or those that a
// receiver knows.
type key struct {
	slot     int64
	receiver string
}

// totals has the counts of the lines of a file before an offset.
type totals struct {
	offset int64
	counts map[key]int
}

// Activity has numbers of alerts, by the time of their start.
type Activity struct {
	// Slots has the alerts of each quarter of an hour, by the time of its beginning in seconds.
	Slots map[int64]int
	// Receivers has the alerts that each one was notified of. An alert counts once for a
	// receiver, whatever the number of its channels and of notifications.
	Receivers map[string]int
	// Oldest is the beginning of the history, or zero if it is empty.
	Oldest time.Time
}

// Activity counts the alerts that started since a time. The first call reads all the files, the
// next ones only what is new.
func (s *Store) Activity(ctx context.Context, since time.Time) (Activity, error) {
	_ = s.Flush() // As for List.
	a := Activity{Slots: map[int64]int{}, Receivers: map[string]int{}, Oldest: s.log.oldest()}
	add := func(k key, count int) {
		switch {
		case k.slot < since.Unix():
		case k.receiver == "":
			a.Slots[k.slot] += count
		default:
			a.Receivers[k.receiver] += count
		}
	}
	if err := s.log.count(ctx, add); err != nil {
		return a, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, one := range s.firing {
		start := slotOf(one.StartsAt)
		add(key{slot: start}, 1)
		for _, receiver := range one.receivers {
			add(key{start, receiver}, 1)
		}
	}
	return a, nil
}

func slotOf(at time.Time) int64 {
	const size = int64(slot / time.Second)
	seconds := at.Unix()
	return seconds - (seconds%size+size)%size
}

func (l *segments) count(ctx context.Context, add func(key, int)) error {
	l.counting.Lock()
	defer l.counting.Unlock()
	l.mu.Lock()
	list := make([]segment, len(l.list))
	for i, one := range l.list {
		list[i] = *one
	}
	l.mu.Unlock()
	for _, one := range list {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if t := one.totals; t.offset < one.size {
			lines, err := l.part(one, t.offset)
			if errors.Is(err, fs.ErrNotExist) {
				continue // It was just removed.
			}
			if err != nil {
				return fmt.Errorf("history: %w", err)
			}
			t.add(lines)
			t.offset = one.size
		}
		for k, count := range one.totals.counts {
			add(k, count)
		}
	}
	return nil
}

// part reads the end of a segment.
func (l *segments) part(one segment, from int64) ([]byte, error) {
	if l.directory == "" {
		return one.data[from:one.size], nil
	}
	f, err := os.Open(l.path(one.number))
	if err != nil {
		return nil, err
	}
	lines := make([]byte, one.size-from)
	_, err = io.ReadFull(io.NewSectionReader(f, from, one.size-from), lines)
	return lines, errors.Join(err, f.Close())
}

var startField, receiversField = []byte(`,"startsAt":"`), []byte(`,"receivers":[`)

// add counts lines. It only decodes what it needs, as there may be a million. The fields are
// searched from the end: the labels before them may have the same names, and quotes are escaped
// in the texts.
func (t *totals) add(lines []byte) {
	if t.counts == nil {
		t.counts = map[key]int{}
	}
	known := map[string][]string{} // Most of the lines have the same receivers.
	for line := range bytes.Lines(lines) {
		at := bytes.LastIndex(line, startField)
		if at < 0 {
			continue
		}
		text, _, _ := bytes.Cut(line[at+len(startField):], []byte{'"'})
		start, err := time.Parse(time.RFC3339Nano, string(text))
		if err != nil {
			continue
		}
		k := key{slot: slotOf(start)}
		t.counts[k]++
		if at := bytes.LastIndex(line, receiversField); at >= 0 {
			list := bytes.TrimSuffix(bytes.TrimSpace(line[at+len(receiversField)-1:]), []byte{'}'})
			names, seen := known[string(list)]
			if !seen {
				if json.Unmarshal(list, &names) != nil {
					names = nil
				}
				known[string(list)] = names
			}
			for _, name := range names {
				t.counts[key{k.slot, name}]++
			}
		}
	}
}
