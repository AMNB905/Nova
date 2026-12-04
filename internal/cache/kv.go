package cache

import (
	"context"
	"errors"
	"time"
)

var ErrNotFound = errors.New("cache: not found")

// KV is the small key/value surface the backend needs. Implementations must be
// safe for concurrent use.
type KV interface {
	Get(ctx context.Context, key string) (string, error)
	Set(ctx context.Context, key, value string, ttl time.Duration) error
	SetNX(ctx context.Context, key, value string, ttl time.Duration) (bool, error)
	Del(ctx context.Context, key string) error
	Incr(ctx context.Context, key string, ttl time.Duration) (int64, error)
	// SlidingWindow records "now" under key and returns how many events fall in
	// the trailing window.
	SlidingWindow(ctx context.Context, key string, now time.Time, window time.Duration) (int64, error)
	// Expire applies a TTL to an existing key (best effort).
	Expire(ctx context.Context, key string, ttl time.Duration) error
	Ping(ctx context.Context) error
	Close() error
}
