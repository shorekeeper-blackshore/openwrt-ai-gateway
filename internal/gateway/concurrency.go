package gateway

import "time"

const concurrencyDetailsPerSecond = 4

type concurrencyRejections struct {
	windowStart time.Time
	details     int
	rejected    uint64
	suppressed  uint64
}

// sample counts every rejection and bounds detailed request and exception logs
// to a single process-wide budget, independent of the number of keys.
func (c *concurrencyRejections) sample(now time.Time) bool {
	c.rejected++
	if c.windowStart.IsZero() || now.Sub(c.windowStart) >= time.Second {
		c.windowStart = now
		c.details = 0
	}
	if c.details >= concurrencyDetailsPerSecond {
		c.suppressed++
		return false
	}
	c.details++
	return true
}

// ConcurrencyStats contains the live slot count and process-lifetime rejection counters.
type ConcurrencyStats struct {
	InFlight         int    `json:"in_flight"`
	RejectedTotal    uint64 `json:"rejected_total"`
	SuppressedDetail uint64 `json:"suppressed_details_total"`
}

func (h *Handler) ConcurrencyStats() ConcurrencyStats {
	h.slotMu.Lock()
	defer h.slotMu.Unlock()
	return ConcurrencyStats{
		InFlight:         h.inFlight,
		RejectedTotal:    h.concurrencyRejections.rejected,
		SuppressedDetail: h.concurrencyRejections.suppressed,
	}
}
