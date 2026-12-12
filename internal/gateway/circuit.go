package gateway

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"sync"
	"time"

	"aigateway/internal/config"
)

const circuitHistoryLimit = 128

type CircuitEvent struct {
	ChannelID    string            `json:"channel_id"`
	Channel      string            `json:"channel"`
	OpenedAt     time.Time         `json:"opened_at"`
	OpenUntil    time.Time         `json:"open_until"`
	ClosedAt     *time.Time        `json:"closed_at,omitempty"`
	Trigger      string            `json:"trigger"`
	Requests     uint64            `json:"requests"`
	Blocked      uint64            `json:"blocked"`
	RoutedModels map[string]uint64 `json:"routed_models"`
}

type channelCircuit struct {
	generation uint64
	failures   int
	probe      bool
	event      *CircuitEvent
}
type circuitAttempt struct {
	state      *channelCircuit
	generation uint64
	probe      bool
}
type circuitBook struct {
	mu, writeMu sync.Mutex
	channels    map[string]*channelCircuit
	history     []*CircuitEvent
	dirty       bool
}

// admit allows a single live request to probe after cooldown.
func (b *circuitBook) admit(id string, now time.Time) (circuitAttempt, *CircuitEvent) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.channels == nil {
		b.channels = make(map[string]*channelCircuit)
	}
	s := b.channels[id]
	if s == nil {
		s = &channelCircuit{}
		b.channels[id] = s
	}
	if s.event != nil && (now.Before(s.event.OpenUntil) || s.probe) {
		return circuitAttempt{}, s.event
	}
	s.probe = s.event != nil
	return circuitAttempt{s, s.generation, s.probe}, nil
}

func (b *circuitBook) track(e *CircuitEvent, model string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e.Requests++
	if model == "" {
		e.Blocked++
	} else {
		if e.RoutedModels == nil {
			e.RoutedModels = make(map[string]uint64)
		}
		e.RoutedModels[model]++
	}
	b.dirty = true
}

// Empty failure and false success is neutral, e.g. downstream cancellation.
func (b *circuitBook) finish(a circuitAttempt, c config.Channel, p config.CircuitBreakerPolicy, now time.Time, success bool, failure string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := a.state
	if s == nil || a.generation != s.generation {
		return
	}
	if a.probe {
		s.probe = false
	}
	if success {
		s.failures = 0
		if s.event != nil {
			s.event.ClosedAt = &now
			s.event = nil
			s.generation++
			b.dirty = true
		}
		return
	}
	if failure == "" {
		return
	}
	s.failures++
	if !a.probe && s.failures < p.FailureThreshold {
		return
	}
	if s.event != nil {
		s.event.ClosedAt = &now
	}
	s.generation++
	s.event = &CircuitEvent{ChannelID: c.ID, Channel: c.Name, OpenedAt: now, OpenUntil: now.Add(time.Duration(p.CooldownSeconds) * time.Second), Trigger: failure, RoutedModels: map[string]uint64{}}
	b.history = append(b.history, s.event)
	if len(b.history) > circuitHistoryLimit {
		for i, e := range b.history {
			if e.ClosedAt != nil {
				b.history = append(b.history[:i], b.history[i+1:]...)
				break
			}
		}
		if len(b.history) > circuitHistoryLimit {
			b.history = b.history[1:]
		}
	}
	b.dirty = true
}

func (h *Handler) CircuitHistory() []CircuitEvent {
	b := &h.circuits
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.snapshot()
}

func (b *circuitBook) snapshot() []CircuitEvent {
	rows := make([]CircuitEvent, len(b.history))
	for i, e := range b.history {
		row := *e
		row.RoutedModels = maps.Clone(e.RoutedModels)
		if e.ClosedAt != nil {
			t := *e.ClosedAt
			row.ClosedAt = &t
		}
		rows[len(rows)-1-i] = row
	}
	return rows
}

// LoadCircuitHistory is called before serving requests.
func (h *Handler) LoadCircuitHistory(path string) error {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var rows []CircuitEvent
	if err := json.Unmarshal(raw, &rows); err != nil {
		return err
	}
	b := &h.circuits
	b.channels = make(map[string]*channelCircuit)
	for i := min(len(rows), circuitHistoryLimit) - 1; i >= 0; i-- {
		e := &rows[i]
		b.history = append(b.history, e)
		if e.ClosedAt == nil {
			b.channels[e.ChannelID] = &channelCircuit{event: e}
		}
	}
	return nil
}

func (h *Handler) SaveCircuitHistory(path string) error {
	b := &h.circuits
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	b.mu.Lock()
	if !b.dirty {
		b.mu.Unlock()
		return nil
	}
	rows := b.snapshot()
	b.dirty = false
	b.mu.Unlock()
	raw, err := json.Marshal(rows)
	if err == nil {
		err = config.AtomicWrite(path, raw)
	}
	if err != nil {
		b.mu.Lock()
		b.dirty = true
		b.mu.Unlock()
	}
	return err
}
