package cache

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestMemorySlidingWindowExpiresOldEvents(t *testing.T) {
	m := NewMemory()
	defer m.Close()
	ctx := context.Background()
	start := time.Now()

	if n, err := m.SlidingWindow(ctx, "rate:key", start, time.Second); err != nil || n != 1 {
		t.Fatalf("first hit = %d, %v; want 1, nil", n, err)
	}
	if n, err := m.SlidingWindow(ctx, "rate:key", start.Add(500*time.Millisecond), time.Second); err != nil || n != 2 {
		t.Fatalf("second hit = %d, %v; want 2, nil", n, err)
	}
	if n, err := m.SlidingWindow(ctx, "rate:key", start.Add(2*time.Second), time.Second); err != nil || n != 1 {
		t.Fatalf("expired window hit = %d, %v; want 1, nil", n, err)
	}
}

func TestMemoryIncrIsAtomicAcrossGoroutines(t *testing.T) {
	m := NewMemory()
	defer m.Close()
	const workers, perWorker = 32, 250
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			for j := 0; j < perWorker; j++ {
				if _, err := m.Incr(context.Background(), "shared", time.Minute); err != nil {
					t.Errorf("Incr: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
	got, err := m.Get(context.Background(), "shared")
	if err != nil || got != "8000" {
		t.Fatalf("final value = %q, %v; want 8000, nil", got, err)
	}
}

func TestMemorySetNXAllowsOnlyOneWinner(t *testing.T) {
	m := NewMemory()
	defer m.Close()
	const workers = 32
	var wg sync.WaitGroup
	var winners int
	var winnersMu sync.Mutex
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			ok, err := m.SetNX(context.Background(), "once", "1", time.Minute)
			if err != nil {
				t.Errorf("SetNX: %v", err)
				return
			}
			if ok {
				winnersMu.Lock()
				winners++
				winnersMu.Unlock()
			}
		}()
	}
	wg.Wait()
	if winners != 1 {
		t.Fatalf("SetNX winners = %d; want 1", winners)
	}
}
