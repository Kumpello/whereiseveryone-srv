package me

import (
	"sync"
	"time"

	"whereiseveryone/pkg/id"
)

const (
	telemetryBatchesPerMinute = 5
	telemetryMaxAccounts      = 10_000
)

// newTelemetryThrottle follows the bounded, expiring account budgets used by auth.
func newTelemetryThrottle() *telemetryThrottle {
	return &telemetryThrottle{buckets: make(map[id.ID]telemetryBudget), maxAccounts: telemetryMaxAccounts}
}

// allow charges a fixed minute window per account in this server process.
// Active budgets are never evicted to admit new accounts when memory is full.
func (t *telemetryThrottle) allow(now time.Time, userID id.ID) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !now.Before(t.lastSweep.Add(time.Minute)) {
		for account, budget := range t.buckets {
			if !now.Before(budget.expires) {
				delete(t.buckets, account)
			}
		}
		t.lastSweep = now
	}
	budget, exists := t.buckets[userID]
	if now.Before(budget.expires) && budget.used >= telemetryBatchesPerMinute {
		return budget.expires.Sub(now)
	}
	if !exists && len(t.buckets) >= t.maxAccounts {
		return time.Minute
	}
	if !now.Before(budget.expires) {
		budget = telemetryBudget{expires: now.Add(time.Minute)}
	}
	budget.used++
	t.buckets[userID] = budget
	return 0
}

type telemetryThrottle struct {
	mu          sync.Mutex
	buckets     map[id.ID]telemetryBudget
	lastSweep   time.Time
	maxAccounts int
}

type telemetryBudget struct {
	used    int
	expires time.Time
}
