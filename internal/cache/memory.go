package cache

import (
	"context"
	"strconv"
	"sync"
	"time"
)

const (
	memoryShardCount = 32
	maxWindowEvents  = 4096
)

type memItem struct {
	value    string
	expireAt time.Time
}

type memWindow struct {
	events   []time.Time
	expireAt time.Time
}

type memShard struct {
	mu      sync.Mutex
	items   map[string]memItem
	windows map[string]*memWindow
}

// Memory is a process-local fallback used when Redis is not configured. It is
// safe for concurrent use. Striped maps avoid serializing unrelated requests,
// and sliding-window state expires even when a key receives no further hits.
type Memory struct {
	shards    [memoryShardCount]memShard
	stop      chan struct{}
	closeOnce sync.Once
}

func NewMemory() *Memory {
	m := &Memory{stop: make(chan struct{})}
	for i := range m.shards {
		m.shards[i].items = make(map[string]memItem)
		m.shards[i].windows = make(map[string]*memWindow)
	}
	go m.janitor()
	return m
}

func (m *Memory) shard(key string) *memShard {
	// FNV-1a over the short cache key is allocation-free and distributes
	// unrelated rate-limit identities across the lock stripes.
	h := uint32(2166136261)
	for i := 0; i < len(key); i++ {
		h ^= uint32(key[i])
		h *= 16777619
	}
	return &m.shards[int(h%memoryShardCount)]
}

func (m *Memory) janitor() {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			now := time.Now()
			for i := range m.shards {
				s := &m.shards[i]
				s.mu.Lock()
				for k, it := range s.items {
					if !it.expireAt.IsZero() && !now.Before(it.expireAt) {
						delete(s.items, k)
					}
				}
				for k, w := range s.windows {
					if len(w.events) == 0 || (!w.expireAt.IsZero() && !now.Before(w.expireAt)) {
						delete(s.windows, k)
					}
				}
				s.mu.Unlock()
			}
		case <-m.stop:
			return
		}
	}
}

func (m *Memory) Get(_ context.Context, key string) (string, error) {
	s := m.shard(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	it, ok := s.items[key]
	if !ok {
		return "", ErrNotFound
	}
	if !it.expireAt.IsZero() && !time.Now().Before(it.expireAt) {
		delete(s.items, key)
		return "", ErrNotFound
	}
	return it.value, nil
}

func (m *Memory) Set(_ context.Context, key, value string, ttl time.Duration) error {
	s := m.shard(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	var exp time.Time
	if ttl > 0 {
		exp = time.Now().Add(ttl)
	}
	s.items[key] = memItem{value: value, expireAt: exp}
	return nil
}

func (m *Memory) SetNX(_ context.Context, key, value string, ttl time.Duration) (bool, error) {
	s := m.shard(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if it, ok := s.items[key]; ok {
		if it.expireAt.IsZero() || now.Before(it.expireAt) {
			return false, nil
		}
		delete(s.items, key)
	}
	var exp time.Time
	if ttl > 0 {
		exp = now.Add(ttl)
	}
	s.items[key] = memItem{value: value, expireAt: exp}
	return true, nil
}

func (m *Memory) Del(_ context.Context, key string) error {
	s := m.shard(key)
	s.mu.Lock()
	delete(s.items, key)
	delete(s.windows, key)
	s.mu.Unlock()
	return nil
}

func (m *Memory) Incr(_ context.Context, key string, ttl time.Duration) (int64, error) {
	s := m.shard(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	it, ok := s.items[key]
	if !ok || (!it.expireAt.IsZero() && !now.Before(it.expireAt)) {
		it = memItem{value: "0"}
	}
	n, _ := strconv.ParseInt(it.value, 10, 64)
	n++
	it.value = strconv.FormatInt(n, 10)
	if ttl > 0 && (it.expireAt.IsZero() || !now.Before(it.expireAt)) {
		it.expireAt = now.Add(ttl)
	}
	s.items[key] = it
	return n, nil
}

func (m *Memory) SlidingWindow(_ context.Context, key string, now time.Time, window time.Duration) (int64, error) {
	s := m.shard(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.windows[key]
	if w == nil {
		w = &memWindow{}
		s.windows[key] = w
	}
	cut := now.Add(-window)
	kept := w.events[:0]
	for _, eventTime := range w.events {
		if eventTime.After(cut) {
			kept = append(kept, eventTime)
		}
	}
	w.events = kept
	if len(w.events) >= maxWindowEvents {
		// Preserve the fact that the limit has been exceeded without allowing a
		// hostile identity to grow one slice indefinitely.
		w.expireAt = now.Add(window)
		return maxWindowEvents + 1, nil
	}
	w.events = append(w.events, now)
	w.expireAt = now.Add(window)
	return int64(len(w.events)), nil
}

func (m *Memory) Expire(_ context.Context, key string, ttl time.Duration) error {
	s := m.shard(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	it, ok := s.items[key]
	if !ok {
		return nil
	}
	if ttl <= 0 {
		delete(s.items, key)
		return nil
	}
	it.expireAt = time.Now().Add(ttl)
	s.items[key] = it
	return nil
}

func (m *Memory) Ping(context.Context) error { return nil }

func (m *Memory) Close() error {
	m.closeOnce.Do(func() { close(m.stop) })
	return nil
}
