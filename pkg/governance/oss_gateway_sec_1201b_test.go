package governance

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
)

type errCounterStore struct {
	*MemoryStore
}

func (e *errCounterStore) IncrementCounter(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	return 0, errors.New("store down")
}

// TestCheckUsageLimitStoreErrorRefuses: a store error is not treated as allowed.
func TestCheckUsageLimitStoreErrorRefuses(t *testing.T) {
	svc := NewService(&errCounterStore{MemoryStore: NewMemoryStore()})
	allowed, count, err := svc.CheckUsageLimit("sig-1201b", 10, 60)
	if err == nil {
		t.Fatal("expected store error")
	}
	if allowed {
		t.Fatalf("allowed=%v count=%d, want allowed false", allowed, count)
	}
}

// TestMemoryCounterHonorsTTL opens a short window on the first increment,
// counts a second hit inside that window, and starts again once the first
// TTL has passed. The later increment asks for a longer TTL and must not
// extend the window. Only IncrementCounter is used.
func TestMemoryCounterHonorsTTL(t *testing.T) {
	s := NewMemoryStore()
	ctx := context.Background()
	const ttl = 80 * time.Millisecond

	n, err := s.IncrementCounter(ctx, "k", ttl)
	if err != nil || n != 1 {
		t.Fatalf("first increment %d err %v", n, err)
	}
	// The window is stamped inside IncrementCounter, no later than now.
	windowEnd := time.Now().Add(ttl)

	n, err = s.IncrementCounter(ctx, "k", time.Second)
	if err != nil || n != 2 {
		t.Fatalf("second increment %d err %v, want 2", n, err)
	}

	// Poll until just past the first window. Do not sleep out the bound.
	giveUp := time.Now().Add(2 * time.Second)
	for !time.Now().After(windowEnd) {
		if !time.Now().Before(giveUp) {
			t.Fatal("timed out waiting for the first increment's TTL")
		}
		time.Sleep(5 * time.Millisecond)
	}

	n, err = s.IncrementCounter(ctx, "k", ttl)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("count %d, want 1", n)
	}
}

// TestRedisCounterKeepsWindow does not refresh the Redis TTL on a later increment.
func TestRedisCounterKeepsWindow(t *testing.T) {
	mr := miniredis.RunT(t)
	store, err := NewRedisStore(&RedisConfig{Addr: mr.Addr()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	n, err := store.IncrementCounter(ctx, "k", time.Hour)
	if err != nil || n != 1 {
		t.Fatalf("first increment %d err %v", n, err)
	}
	mr.FastForward(30 * time.Minute)
	n, err = store.IncrementCounter(ctx, "k", time.Hour)
	if err != nil || n != 2 {
		t.Fatalf("second increment %d err %v", n, err)
	}
	mr.FastForward(40 * time.Minute)
	if mr.Exists("satgate:counter:k") {
		t.Fatal("key remains; the second increment refreshed the window")
	}
}
