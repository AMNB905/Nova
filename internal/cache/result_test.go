package cache

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestResultCacheHitExpiryAndKeyIsolation(t *testing.T) {
	kv := NewMemory()
	defer kv.Close()
	ctx := context.Background()
	key := ResultKey("qq:search", "cookie-a", "hello", "30")
	var calls atomic.Int32
	load := func(context.Context) ([]string, error) {
		calls.Add(1)
		return []string{"song"}, nil
	}
	first, err := DoJSON(ctx, kv, key, 30*time.Millisecond, load, nil)
	if err != nil || len(first) != 1 {
		t.Fatalf("first load = %v, %v", first, err)
	}
	_, err = DoJSON(ctx, kv, key, time.Minute, load, nil)
	if err != nil || calls.Load() != 1 {
		t.Fatalf("cache hit calls=%d err=%v", calls.Load(), err)
	}
	otherKey := ResultKey("qq:search", "cookie-b", "hello", "30")
	_, err = DoJSON(ctx, kv, otherKey, time.Minute, load, nil)
	if err != nil || calls.Load() != 2 {
		t.Fatalf("isolated cache calls=%d err=%v", calls.Load(), err)
	}
	time.Sleep(40 * time.Millisecond)
	_, err = DoJSON(ctx, kv, key, time.Minute, load, nil)
	if err != nil || calls.Load() != 3 {
		t.Fatalf("expired cache calls=%d err=%v", calls.Load(), err)
	}
}

func TestResultCacheCoalescesConcurrentMisses(t *testing.T) {
	kv := NewMemory()
	defer kv.Close()
	key := ResultKey("qq:song", "mid")
	var calls atomic.Int32
	start := make(chan struct{})
	load := func(context.Context) (string, error) {
		calls.Add(1)
		<-start
		return "song", nil
	}
	const workers = 16
	var wg sync.WaitGroup
	wg.Add(workers)
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			value, err := DoJSON(context.Background(), kv, key, time.Minute, load, nil)
			if err == nil && value != "song" {
				err = errors.New("wrong value")
			}
			errs <- err
		}()
	}
	deadline := time.Now().Add(time.Second)
	for calls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("loader calls=%d; want 1", got)
	}
}

func TestResultCacheDoesNotCacheFailuresOrRejectedValues(t *testing.T) {
	kv := NewMemory()
	defer kv.Close()
	ctx := context.Background()
	key := ResultKey("qq:search", "failure")
	var calls int
	fail := func(context.Context) (string, error) { calls++; return "", errors.New("upstream") }
	for i := 0; i < 2; i++ {
		if _, err := DoJSON(ctx, kv, key, time.Minute, fail, nil); err == nil {
			t.Fatal("expected upstream error")
		}
	}
	if calls != 2 {
		t.Fatalf("failed result was cached: calls=%d", calls)
	}
	key = ResultKey("qq:search", "rejected")
	reject := func(context.Context) (string, error) { calls++; return "dynamic", nil }
	for i := 0; i < 2; i++ {
		_, err := DoJSON(ctx, kv, key, time.Minute, reject, func(string) bool { return false })
		if err != nil {
			t.Fatal(err)
		}
	}
	if calls != 4 {
		t.Fatalf("rejected result was cached: calls=%d", calls)
	}
}

func TestResultCacheHandlesKVFailuresAndCorruptValues(t *testing.T) {
	kv := &faultKV{KV: NewMemory(), failGet: true, failSet: true}
	defer kv.KV.Close()
	ctx := context.Background()
	key := ResultKey("qq:search", "kv-failure")
	var calls atomic.Int32
	load := func(context.Context) (int, error) { calls.Add(1); return 7, nil }
	for i := 0; i < 2; i++ {
		value, err := DoJSON(ctx, kv, key, time.Minute, load, nil)
		if err != nil || value != 7 {
			t.Fatalf("KV error blocked fallback: value=%d err=%v", value, err)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("failed writes should miss next time: calls=%d", calls.Load())
	}

	good := NewMemory()
	defer good.Close()
	_ = good.Set(ctx, key, "{broken", time.Minute)
	value, err := DoJSON(ctx, good, key, time.Minute, load, nil)
	if err != nil || value != 7 {
		t.Fatalf("corrupt value fallback: value=%d err=%v", value, err)
	}
}

type faultKV struct {
	KV
	failGet bool
	failSet bool
}

func (f *faultKV) Get(ctx context.Context, key string) (string, error) {
	if f.failGet {
		return "", errors.New("get unavailable")
	}
	return f.KV.Get(ctx, key)
}

func (f *faultKV) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	if f.failSet {
		return errors.New("set unavailable")
	}
	return f.KV.Set(ctx, key, value, ttl)
}
