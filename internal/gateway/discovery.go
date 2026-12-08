package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"aigateway/internal/config"
)

const (
	modelScanTimeout   = 10 * time.Second
	maxModelScanPages  = 10
	maxModelScanModels = 1024
	maxModelScanBody   = 1 << 20
)

var ErrModelScanBusy = errors.New("Too many concurrent model scans")

type DiscoveredModel struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	ReasoningLevels []string `json:"reasoning_levels,omitempty"`
}

type upstreamModel struct {
	ID                        string   `json:"id"`
	Name                      string   `json:"name"`
	DisplayName               string   `json:"display_name"`
	GeminiDisplayName         string   `json:"displayName"`
	GenerationMethods         []string `json:"supportedGenerationMethods"`
	ReasoningLevels           []string `json:"reasoning_levels"`
	GeminiReasoningLevels     []string `json:"reasoningLevels"`
	SupportedReasoningLevels  []string `json:"supported_reasoning_levels"`
	SupportedReasoningEfforts []string `json:"supported_reasoning_efforts"`
}

type upstreamModelPage struct {
	Data          []upstreamModel `json:"data"`
	Models        []upstreamModel `json:"models"`
	HasMore       bool            `json:"has_more"`
	LastID        string          `json:"last_id"`
	NextPageToken string          `json:"nextPageToken"`
}

// ScanModels lists the models advertised by a saved channel using the gateway transport.
func (h *Handler) ScanModels(ctx context.Context, channel config.Channel) ([]DiscoveredModel, error) {
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		return nil, ErrModelScanBusy
	}

	target, err := modelListURL(channel)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, modelScanTimeout)
	defer cancel()
	client := h.client(channel.ProxyURL)

	models := []DiscoveredModel{}
	seenModels := make(map[string]bool)
	seenCursors := make(map[string]bool)
	cursor := ""
	for range maxModelScanPages {
		page, err := fetchModelPage(ctx, client, target, channel, cursor)
		if err != nil {
			return nil, err
		}
		rows := page.Data
		if channel.Protocol == "gemini" {
			rows = page.Models
		}
		if rows == nil {
			return nil, errors.New("Upstream returned an invalid model list")
		}
		for _, row := range rows {
			model := row.discovered(channel.Protocol == "gemini")
			if model.ID == "" || seenModels[model.ID] {
				continue
			}
			if len(models) == maxModelScanModels {
				return nil, errors.New("Upstream model list exceeds the scan size limit")
			}
			models = append(models, model)
			seenModels[model.ID] = true
		}
		if channel.Protocol == "gemini" {
			cursor = page.NextPageToken
			if cursor == "" {
				return models, nil
			}
		} else {
			if !page.HasMore {
				return models, nil
			}
			cursor = page.LastID
			if cursor == "" && len(rows) > 0 {
				cursor = rows[len(rows)-1].ID
			}
		}
		if cursor == "" || len(cursor) > 4096 || seenCursors[cursor] {
			return nil, errors.New("Upstream returned an invalid model list cursor")
		}
		seenCursors[cursor] = true
	}
	return nil, errors.New("Upstream model list exceeds the scan page limit")
}

func modelListURL(channel config.Channel) (*url.URL, error) {
	const geminiSuffix = "/models/discovery:generateContent"
	suffix, ok := map[string]string{
		"chat":      "/chat/completions",
		"responses": "/responses",
		"anthropic": "/messages",
		"gemini":    geminiSuffix,
	}[channel.Protocol]
	if !ok {
		return nil, errors.New("Unsupported upstream protocol")
	}
	generationURL, err := endpoint(channel, "discovery", false)
	if err != nil {
		return nil, errors.New("Invalid upstream endpoint")
	}
	target, err := url.Parse(generationURL)
	if err != nil || target.Host == "" || (target.Scheme != "http" && target.Scheme != "https") {
		return nil, errors.New("Invalid upstream endpoint")
	}
	target.Path, target.RawPath = strings.TrimSuffix(target.Path, suffix)+"/models", ""
	return target, nil
}

func fetchModelPage(ctx context.Context, client *http.Client, target *url.URL, channel config.Channel, cursor string) (upstreamModelPage, error) {
	u := *target
	query := u.Query()
	if cursor != "" {
		param := "after"
		switch channel.Protocol {
		case "anthropic":
			param = "after_id"
		case "gemini":
			param = "pageToken"
		}
		query.Set(param, cursor)
	}
	u.RawQuery = query.Encode()
	var page upstreamModelPage
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return page, errors.New("Invalid upstream request")
	}
	req.Header.Set("Accept", "application/json")
	switch channel.Protocol {
	case "anthropic":
		req.Header.Set("anthropic-version", "2023-06-01")
		if channel.APIKey != "" {
			req.Header.Set("x-api-key", channel.APIKey)
		}
	case "gemini":
		if channel.APIKey != "" {
			req.Header.Set("x-goog-api-key", channel.APIKey)
		}
	default:
		if channel.APIKey != "" {
			req.Header.Set("Authorization", "Bearer "+channel.APIKey)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return page, ctx.Err()
		}
		return page, errors.New("Upstream connection failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return page, fmt.Errorf("Upstream returned HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxModelScanBody+1))
	if ctx.Err() != nil {
		return page, ctx.Err()
	}
	if err != nil || len(raw) > maxModelScanBody {
		return page, errors.New("Upstream model list response exceeded the size limit or was interrupted")
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		return page, errors.New("Upstream returned an invalid model list")
	}
	return page, nil
}

func (m upstreamModel) discovered(gemini bool) DiscoveredModel {
	id, name := m.ID, m.DisplayName
	if gemini {
		if m.GenerationMethods != nil && !slices.Contains(m.GenerationMethods, "generateContent") {
			return DiscoveredModel{}
		}
		id, name = strings.TrimPrefix(m.Name, "models/"), m.GeminiDisplayName
		if strings.ContainsAny(id, "/:") {
			return DiscoveredModel{}
		}
	}
	if name == "" && !gemini {
		name = m.Name
	}
	if name == "" || len(name) > 256 {
		name = id
	}
	if len(id) > 256 {
		return DiscoveredModel{}
	}
	var levels []string
	for _, values := range [][]string{m.ReasoningLevels, m.GeminiReasoningLevels, m.SupportedReasoningLevels, m.SupportedReasoningEfforts} {
		for _, value := range values {
			value = strings.ToLower(value)
			switch value {
			case "minimal", "low", "medium", "high", "xhigh":
				if !slices.Contains(levels, value) {
					levels = append(levels, value)
				}
			}
		}
	}
	return DiscoveredModel{ID: id, Name: name, ReasoningLevels: levels}
}
