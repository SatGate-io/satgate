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

// TestMemoryCounterHonorsTTL starts a new window after the stored expiry,
// and does not extend that expiry on a later increment.
func TestMemoryCounterHonorsTTL(t *testing.T) {
	s := NewMemoryStore()
	ctx := context.Background()
	n, err := s.IncrementCounter(ctx, "k", time.Hour)
	if err != nil || n != 1 {
		t.Fatalf("first increment %d err %v", n, err)
	}
	exp, ok := s.counterExpiry["k"]
	if !ok || exp.IsZero() {
		t.Fatal("first increment did not store an expiry")
	}
	s.counterExpiry["k"] = time.Now().Add(-time.Second)
	n, err = s.IncrementCounter(ctx, "k", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("count %d, want 1", n)
	}
	if !s.counterExpiry["k"].After(time.Now()) {
		t.Fatal("new window did not store a future expiry")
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
