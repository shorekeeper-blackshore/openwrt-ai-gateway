package gateway

import (
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"time"

	"aigateway/internal/config"
	"aigateway/internal/protocol"
)

const (
	upstreamHeadersLimit    = 90 * time.Second
	upstreamFirstFrameLimit = 90 * time.Second
	upstreamReadIdleLimit   = 60 * time.Second
)

var (
	errUpstreamHeaders    = errors.New("upstream attempt exceeded response header deadline")
	errUpstreamFirstFrame = errors.New("upstream did not deliver a usable SSE frame before deadline")
	errUpstreamReadIdle   = errors.New("upstream response body was idle")
)

func routeChannel(d config.Data, id string) (config.Channel, bool) {
	for _, c := range d.Channels {
		if c.ID == id {
			return c, true
		}
	}
	return config.Channel{}, false
}

func upstreamProtocol(c config.Channel) protocol.Protocol {
	switch c.Protocol {
	case "chat":
		return protocol.OpenAIChat
	case "responses":
		return protocol.OpenAIResponses
	case "anthropic":
		return protocol.AnthropicMessages
	case "gemini":
		return protocol.Gemini
	default:
		return ""
	}
}

func (h *Handler) fallback(d config.Data, primary config.Model, p protocol.Protocol, body []byte, required []string, stream bool, digest string) (config.Model, config.Channel, circuitAttempt, bool) {
	for _, id := range d.CircuitBreaker.FallbackModels {
		for _, m := range d.Models {
			if m.ID != id || !m.Enabled || m.ChannelID == primary.ChannelID {
				continue
			}
			if missingCapability(m, required, stream) != "" {
				break
			}
			c, ok := routeChannel(d, m.ChannelID)
			if !ok || c.Disabled {
				break
			}
			a, blocked := h.circuits.admit(c.ID, time.Now())
			if blocked != nil {
				break
			}
			scope := digest + "\x00" + c.ID + "\x00" + m.ID + "\x00" + m.UpstreamModel
			_, err := protocol.ConvertRequest(p, upstreamProtocol(c), body, protocol.RequestOptions{
				Model: m.UpstreamModel, Stream: &stream, ReasoningMappings: d.ReasoningMappings, ReasoningBudget: d.ReasoningBudget,
				GeminiSignature: func(id string) string { return h.signatures.Get(scope, id) },
			})
			if err == nil {
				return m, c, a, true
			}
			h.circuits.finish(a, c, d.CircuitBreaker, time.Now(), false, "")
			break
		}
	}
	return config.Model{}, config.Channel{}, circuitAttempt{}, false
}

func missingCapability(m config.Model, required []string, stream bool) string {
	if len(m.Capabilities) == 0 {
		return ""
	}
	for _, cap := range required {
		if !slices.Contains(m.Capabilities, cap) {
			return cap
		}
	}
	if stream && !slices.Contains(m.Capabilities, "stream") {
		return "stream"
	}
	return ""
}

// A stopped watchdog cannot cancel a later phase, even if its callback was queued.
func watchdog(limit time.Duration, expire func()) func() {
	var mu sync.Mutex
	stopped := false
	t := time.AfterFunc(limit, func() {
		mu.Lock()
		defer mu.Unlock()
		if !stopped {
			expire()
		}
	})
	return func() { mu.Lock(); defer mu.Unlock(); stopped = true; t.Stop() }
}

type idleReader struct {
	io.Reader
	cancel context.CancelCauseFunc
}

func (r idleReader) Read(p []byte) (int, error) {
	stop := watchdog(upstreamReadIdleLimit, func() { r.cancel(errUpstreamReadIdle) })
	defer stop()
	return r.Reader.Read(p)
}
