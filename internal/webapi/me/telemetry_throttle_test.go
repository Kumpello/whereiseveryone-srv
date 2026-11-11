package me

import (
	"sync"
	"testing"
	"time"

	"whereiseveryone/pkg/id"
)

func TestTelemetryThrottleAccountIsolationAndExpiry(t *testing.T) {
	limiter := newTelemetryThrottle()
	now := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	first, second := id.NewID(), id.NewID()
	for range telemetryBatchesPerMinute {
		if retry := limiter.allow(now, first); retry != 0 {
			t.Fatalf("ordinary batch rejected: retry %v", retry)
		}
	}
	if retry := limiter.allow(now.Add(10*time.Second), first); retry != 50*time.Second {
		t.Fatalf("exhausted account retry = %v, want 50s", retry)
	}
	if retry := limiter.allow(now, second); retry != 0 {
		t.Fatalf("another account shared the exhausted quota: %v", retry)
	}
	if retry := limiter.allow(now.Add(time.Minute), first); retry != 0 {
		t.Fatalf("expired budget did not reset: %v", retry)
	}
}

func TestTelemetryThrottleBoundsMemoryWithoutEvictingActiveAccounts(t *testing.T) {
	limiter := newTelemetryThrottle()
	limiter.maxAccounts = 2
	now := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	first, second, third := id.NewID(), id.NewID(), id.NewID()
	limiter.allow(now, first)
	limiter.allow(now, second)
	if retry := limiter.allow(now, third); retry != time.Minute || len(limiter.buckets) != 2 {
		t.Fatalf("new account exceeded memory budget: retry %v, buckets %d", retry, len(limiter.buckets))
	}
	for range telemetryBatchesPerMinute - 1 {
		if retry := limiter.allow(now, first); retry != 0 {
			t.Fatal("map capacity rejected an existing account")
		}
	}
	if retry := limiter.allow(now, first); retry == 0 {
		t.Fatal("rotating accounts reset an active budget")
	}
	if retry := limiter.allow(now.Add(time.Minute), third); retry != 0 || len(limiter.buckets) != 1 {
		t.Fatalf("expired entries were not swept: retry %v, buckets %d", retry, len(limiter.buckets))
	}
}

func TestTelemetryThrottleConcurrentRequestsShareBudget(t *testing.T) {
	limiter := newTelemetryThrottle()
	now, userID := time.Now(), id.NewID()
	results := make(chan time.Duration, 20)
	var workers sync.WaitGroup
	for range 20 {
		workers.Go(func() { results <- limiter.allow(now, userID) })
	}
	workers.Wait()
	close(results)
	allowed := 0
	for retry := range results {
		if retry == 0 {
			allowed++
		}
	}
	if allowed != telemetryBatchesPerMinute {
		t.Fatalf("concurrent requests admitted %d batches, want %d", allowed, telemetryBatchesPerMinute)
	}
}
