package inventory

import (
	"sync"
	"time"
)

// cache keeps what the servers answered for a while: several services may be the same program.
type cache[T any] struct {
	keep time.Duration
	mu   sync.Mutex
	all  map[string]*kept[T]
}

type kept[T any] struct {
	mu    sync.Mutex
	value T
	at    time.Time
}

func newCache[T any](keep time.Duration) *cache[T] {
	return &cache[T]{keep: keep, all: map[string]*kept[T]{}}
}

// get returns the value of a name, and reads it only once at the same time.
func (c *cache[T]) get(name string, read func() (T, error)) (T, error) {
	c.mu.Lock()
	one := c.all[name]
	if one == nil {
		one = &kept[T]{}
		c.all[name] = one
	}
	c.mu.Unlock()
	one.mu.Lock()
	defer one.mu.Unlock()
	if !one.at.IsZero() && time.Since(one.at) < c.keep {
		return one.value, nil
	}
	value, err := read()
	if err == nil {
		one.value, one.at = value, time.Now()
	}
	return value, err
}
