package cache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	"golang.org/x/sync/singleflight"
)

const (
	ResultTTL       = 15 * time.Minute
	resultKeyPrefix = "result:v1:"
	maxResultBytes  = 64 << 10
	resultLoadLimit = 30 * time.Second
)

type resultFlight struct {
	value  any
	typeOf reflect.Type
}

var resultFlights singleflight.Group

// ResultKey creates a namespaced key without retaining raw queries, cookies, or
// credentials in Redis keys or local cache maps.
func ResultKey(namespace string, parts ...string) string {
	h := sha256.New()
	writePart := func(value string) {
		_, _ = fmt.Fprintf(h, "%d:", len(value))
		_, _ = h.Write([]byte(value))
	}
	writePart(namespace)
	for _, part := range parts {
		writePart(part)
	}
	return resultKeyPrefix + hex.EncodeToString(h.Sum(nil))
}

// CredentialFingerprint binds cached results to the credential snapshot used
// to produce them without exposing the credential in the cache key.
func CredentialFingerprint(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// QueryFingerprint produces a stable encoding of parsed query values and hashes
// them so user-provided values do not appear in Redis keys.
func QueryFingerprint(values map[string][]string) string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, key := range keys {
		for _, value := range values[key] {
			_, _ = fmt.Fprintf(&b, "%d:%s%d:%s", len(key), key, len(value), value)
		}
	}
	return CredentialFingerprint(b.String())
}

// DoJSON returns a cached JSON value or loads it once for concurrent callers.
// Cache failures and malformed entries are treated as misses. Only successful,
// explicitly cacheable results below the size limit are stored.
func DoJSON[T any](ctx context.Context, kv KV, key string, ttl time.Duration, load func(context.Context) (T, error), cacheable func(T) bool) (T, error) {
	if ttl <= 0 {
		ttl = ResultTTL
	}
	if value, ok := readJSON[T](ctx, kv, key, cacheable); ok {
		return value, nil
	}

	flightKey := fmt.Sprintf("%s:%p:%s", key, kv, reflect.TypeOf((*T)(nil)).Elem())
	resultCh := resultFlights.DoChan(flightKey, func() (any, error) {
		// Recheck after joining the flight: a previous caller may have filled KV
		// between the initial lookup and this callback starting.
		if value, ok := readJSON[T](ctx, kv, key, cacheable); ok {
			return resultFlight{value: value, typeOf: reflect.TypeOf((*T)(nil)).Elem()}, nil
		}

		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), resultLoadLimit)
		defer cancel()
		value, err := load(loadCtx)
		if err != nil {
			return resultFlight{value: value, typeOf: reflect.TypeOf((*T)(nil)).Elem()}, err
		}
		if cacheable != nil && !cacheable(value) {
			return resultFlight{value: value, typeOf: reflect.TypeOf((*T)(nil)).Elem()}, nil
		}
		body, err := json.Marshal(value)
		if err == nil && len(body) > 0 && len(body) <= maxResultBytes && kv != nil {
			setCtx, setCancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			_ = kv.Set(setCtx, key, string(body), ttl)
			setCancel()
		}
		return resultFlight{value: value, typeOf: reflect.TypeOf((*T)(nil)).Elem()}, nil
	})

	select {
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	case result := <-resultCh:
		flight, ok := result.Val.(resultFlight)
		if !ok || flight.typeOf != reflect.TypeOf((*T)(nil)).Elem() {
			var zero T
			if result.Err != nil {
				return zero, result.Err
			}
			return zero, fmt.Errorf("cache: unexpected result type")
		}
		value, ok := flight.value.(T)
		if !ok {
			// A typed nil is not representable as a non-nil interface value.
			if flight.value == nil && reflect.TypeOf((*T)(nil)).Elem().Kind() == reflect.Pointer {
				return *new(T), result.Err
			}
			var zero T
			return zero, result.Err
		}
		return value, result.Err
	}
}

func readJSON[T any](ctx context.Context, kv KV, key string, cacheable func(T) bool) (T, bool) {
	var zero T
	if kv == nil {
		return zero, false
	}
	body, err := kv.Get(ctx, key)
	if err != nil || body == "" || len(body) > maxResultBytes {
		return zero, false
	}
	var value T
	if err := json.Unmarshal([]byte(body), &value); err != nil || (cacheable != nil && !cacheable(value)) {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		_ = kv.Del(cleanupCtx, key)
		cancel()
		return zero, false
	}
	return value, true
}
