package lookup

import (
	"context"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

type timed[T any] struct {
	value   T
	expires time.Time
}

// A small per-process cache. No questions, registry data or addresses are logged to disk.
type memo[T any] struct {
	mu       sync.Mutex
	entries  map[string]timed[T]
	inflight singleflight.Group
	now      func() time.Time
	capacity int
}

func newMemo[T any](n int) *memo[T] {
	return &memo[T]{capacity: n, now: time.Now, entries: make(map[string]timed[T])}
}

func (m *memo[T]) get(ctx context.Context, key string, load func() (T, time.Duration, error)) (T, bool, error) {
	var empty T
	if err := ctx.Err(); err != nil {
		return empty, false, err
	}
	type result struct {
		v   T
		hit bool
	}
	pending := m.inflight.DoChan(key, func() (any, error) {
		m.mu.Lock()
		item, ok := m.entries[key]
		m.mu.Unlock()
		if ok && m.now().Before(item.expires) {
			return result{item.value, true}, nil
		}
		v, ttl, err := load()
		if err != nil {
			return nil, err
		}
		if ttl > 0 {
			m.mu.Lock()
			if len(m.entries) >= m.capacity {
				var earliest time.Time
				var victim string
				for k, x := range m.entries {
					if earliest.IsZero() || x.expires.Before(earliest) {
						earliest = x.expires
						victim = k
					}
				}
				delete(m.entries, victim)
			}
			m.entries[key] = timed[T]{v, m.now().Add(ttl)}
			m.mu.Unlock()
		}
		return result{v, false}, nil
	})
	select {
	case <-ctx.Done():
		return empty, false, ctx.Err()
	case got := <-pending:
		if got.Err != nil {
			return empty, false, got.Err
		}
		r := got.Val.(result)
		return r.v, r.hit, nil
	}
}
