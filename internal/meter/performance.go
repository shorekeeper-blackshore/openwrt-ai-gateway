package meter

import (
	"sync"
	"time"
)

// DurationStats summarizes elapsed times in nanoseconds.
type DurationStats struct {
	Count   uint64 `json:"count"`
	TotalNS uint64 `json:"total_ns"`
	MaxNS   uint64 `json:"max_ns"`
}

func (s *DurationStats) add(elapsed time.Duration) {
	ns := uint64(elapsed.Nanoseconds())
	s.Count++
	s.TotalNS += ns
	if ns > s.MaxNS {
		s.MaxNS = ns
	}
}

// PerformanceStats summarizes timings since this ledger was opened. QuotaLockWait
// measures lock acquisition in ReserveQuota. RequestWriteTransaction measures
// BoltDB request updates, including commit or rollback but not ledger lock wait.
type PerformanceStats struct {
	QuotaLockWait           DurationStats `json:"quota_lock_wait"`
	RequestWriteTransaction DurationStats `json:"request_write_transaction"`
}

type ledgerPerformance struct {
	mu    sync.Mutex // Protects only in-memory counters; never held across database operations.
	stats PerformanceStats
}

func (p *ledgerPerformance) recordQuotaLockWait(elapsed time.Duration) {
	p.mu.Lock()
	p.stats.QuotaLockWait.add(elapsed)
	p.mu.Unlock()
}

func (p *ledgerPerformance) recordRequestWriteTransaction(elapsed time.Duration) {
	p.mu.Lock()
	p.stats.RequestWriteTransaction.add(elapsed)
	p.mu.Unlock()
}

// Performance returns a process-local snapshot without acquiring the ledger lock.
func (l *Ledger) Performance() PerformanceStats {
	l.perf.mu.Lock()
	defer l.perf.mu.Unlock()
	return l.perf.stats
}
