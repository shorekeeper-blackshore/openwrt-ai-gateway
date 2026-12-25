package main

import (
	"context"
	"log"
	"math"
	"slices"
	"sort"
	"strconv"
	"time"

	"aigateway/internal/admin"
	"aigateway/internal/config"
	"aigateway/internal/gateway"
	"aigateway/internal/meter"
)

type metrics struct {
	ledger *meter.Ledger
	config *config.Store
}

func newMetrics(ledger *meter.Ledger, config *config.Store) *metrics { return &metrics{ledger, config} }

func (m *metrics) Performance() meter.PerformanceStats { return m.ledger.Performance() }

func (m *metrics) KeyQuotaTotals(keyIDs []string) map[string]int64 {
	return m.ledger.KeyQuotaTotals(keyIDs)
}

func (m *metrics) ResetKeyQuota(keyID string) error {
	return m.ledger.ResetKeyQuota(keyID)
}

func (m *metrics) record(r gateway.Record) error {
	return m.ledger.AddWithUpstreamError(toMeterEntry(r), toMeterFailure(r.UpstreamFailure))
}

func (m *metrics) reserveQuota(keyID string, limit, estimate int64) (func(gateway.Record) error, error) {
	settle, err := m.ledger.ReserveQuota(keyID, limit, estimate)
	if settle == nil || err != nil {
		return nil, err
	}
	return func(r gateway.Record) error {
		return settle(toMeterEntry(r), toMeterFailure(r.UpstreamFailure))
	}, nil
}

func (m *metrics) recordRejectedRequest(r gateway.Record) error {
	return m.ledger.AddRejectedRequest(toMeterEntry(r), *toMeterFailure(r.UpstreamFailure))
}

func toMeterEntry(r gateway.Record) meter.Entry {
	return meter.Entry{
		Time: r.Time, IP: r.IP, KeyID: r.KeyID, KeyName: r.KeyName, Model: r.Model, Channel: r.Channel,
		Protocol: r.Protocol, DownstreamReasoning: r.DownstreamReasoning, UpstreamReasoning: r.UpstreamReasoning,
		ReasoningBudget: r.ReasoningBudget.Budget, ReasoningRatio: r.ReasoningBudget.Ratio,
		ReasoningMapped: r.ReasoningBudget.Mapped, ReasoningAuto: r.ReasoningBudget.Auto,
		Status: r.Status, InputTokens: r.Input, CachedInputTokens: r.CachedInputTokens,
		OutputTokens: r.Output, TotalTokens: r.Total, UsageKnown: r.Known, Duration: r.Duration,
		UpstreamStatus: r.UpstreamStatus, RequestID: r.RequestID,
	}
}

func toMeterFailure(f *gateway.UpstreamFailure) *meter.UpstreamFailure {
	if f == nil {
		return nil
	}
	return &meter.UpstreamFailure{
		Direction: f.Direction, Stage: f.Stage, Summary: f.Summary, Detail: f.Detail, Body: f.Body, BodyTruncated: f.BodyTruncated,
		RequestID: f.RequestID, ContentType: f.ContentType, Protocol: f.Protocol, Model: f.Model, Host: f.Host, Stream: f.Stream,
	}
}

func (m *metrics) Usage(keyID string, from, to time.Time) []admin.UsageTotal {
	totals, models := m.ledger.QueryUsageWithModels(from, to)
	return usageTotals(keyID, m.usageKeyNames(), totals, models)
}

func (m *metrics) UsageWithTimeline(keyID string, from, to time.Time) ([]admin.UsageTotal, admin.UsageTimeline) {
	totals, models, timeline := m.ledger.QueryUsageWithTimeline(from, to)
	names := m.usageKeyNames()
	out := admin.UsageTimeline{
		Granularity: timeline.Granularity, Buckets: timeline.Buckets,
		UnavailableBuckets: timeline.UnavailableBuckets, Rows: []admin.UsageTimelineRow{},
	}
	for _, row := range timeline.Rows {
		if keyID != "" && row.KeyID != keyID {
			continue
		}
		name := names[row.KeyID]
		if name == "" {
			name = row.KeyName
		}
		if name == "" {
			name = row.KeyID
		}
		out.Rows = append(out.Rows, admin.UsageTimelineRow{
			Time: row.Date, KeyID: row.KeyID, KeyName: name, Model: row.Model,
			TotalTokens: strconv.FormatInt(row.TotalTokens, 10),
		})
	}
	return usageTotals(keyID, names, totals, models), out
}

func (m *metrics) usageKeyNames() map[string]string {
	names := make(map[string]string)
	for _, key := range m.config.Snapshot().Keys {
		names[key.ID] = key.Name
	}
	return names
}

func usageTotals(keyID string, names map[string]string, totals, models []meter.Aggregate) []admin.UsageTotal {
	results := make(map[string]admin.UsageTotal)
	for _, total := range totals {
		if keyID != "" && total.KeyID != keyID {
			continue
		}
		r := results[total.KeyID]
		r.KeyID = total.KeyID
		if total.KeyName != "" {
			r.KeyName = total.KeyName
		}
		r.Requests += int64(total.Requests)
		r.UnknownRequests += int64(total.UnknownUsage)
		r.InputTokens = tokenSum(r.InputTokens, total.InputTokens)
		r.OutputTokens = tokenSum(r.OutputTokens, total.OutputTokens)
		r.TotalTokens = tokenSum(r.TotalTokens, total.TotalTokens)
		addCacheUsage(&r.CacheUsage, total)
		results[r.KeyID] = r
	}
	byKey := make(map[string]map[string]admin.ModelUsage)
	for _, total := range models {
		if _, ok := results[total.KeyID]; !ok {
			continue
		}
		if byKey[total.KeyID] == nil {
			byKey[total.KeyID] = make(map[string]admin.ModelUsage)
		}
		row := byKey[total.KeyID][total.Model]
		row.Model = total.Model
		row.Requests += int64(total.Requests)
		row.UnknownRequests += int64(total.UnknownUsage)
		row.InputTokens = tokenSum(row.InputTokens, total.InputTokens)
		row.OutputTokens = tokenSum(row.OutputTokens, total.OutputTokens)
		row.TotalTokens = tokenSum(row.TotalTokens, total.TotalTokens)
		addCacheUsage(&row.CacheUsage, total)
		byKey[total.KeyID][total.Model] = row
	}
	out := make([]admin.UsageTotal, 0, len(results))
	for id, r := range results {
		if names[id] != "" {
			r.KeyName = names[id]
		}
		if r.KeyName == "" {
			r.KeyName = id
		}
		for _, row := range byKey[id] {
			r.Models = append(r.Models, row)
		}
		sort.Slice(r.Models, func(i, j int) bool {
			if (r.Models[i].Model == "") != (r.Models[j].Model == "") {
				return r.Models[i].Model != ""
			}
			if r.Models[i].TotalTokens != r.Models[j].TotalTokens {
				return r.Models[i].TotalTokens > r.Models[j].TotalTokens
			}
			return r.Models[i].Model < r.Models[j].Model
		})
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TotalTokens != out[j].TotalTokens {
			return out[i].TotalTokens > out[j].TotalTokens
		}
		return out[i].KeyID < out[j].KeyID
	})
	return out
}

func addCacheUsage(dst *admin.CacheUsage, src meter.Aggregate) {
	if src.CachedInputTokens == nil || src.CacheEligibleInputTokens == nil {
		return
	}
	merge := func(current *int64, next int64) *int64 {
		if current != nil {
			next = tokenSum(*current, next)
		}
		return &next
	}
	dst.CachedInputTokens = merge(dst.CachedInputTokens, *src.CachedInputTokens)
	dst.CacheEligibleInputTokens = merge(dst.CacheEligibleInputTokens, *src.CacheEligibleInputTokens)
}

func tokenSum(a, b int64) int64 {
	if a < 0 || b < 0 || a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

func (m *metrics) Logs(ctx context.Context, query admin.LogQuery) admin.LogPage {
	before, _ := strconv.ParseUint(query.Before, 10, 64)
	rows, err := m.ledger.QueryFilteredLogs(ctx, query.KeyID, query.Model, query.Channel, before, query.Limit+1)
	page := admin.LogPage{Rows: []admin.LogRecord{}}
	if err != nil {
		log.Printf("query logs: %v", err)
		return page
	}
	if len(rows) > query.Limit {
		rows = rows[:query.Limit]
		page.NextBefore = strconv.FormatUint(rows[len(rows)-1].ID, 10)
	}
	for _, row := range rows {
		page.Rows = append(page.Rows, toLogRecord(row))
	}
	page.Bytes, _ = m.ledger.LogBytes()
	if query.IncludeFilters {
		models, channels := map[string]struct{}{}, map[string]struct{}{}
		err := m.ledger.ExportLogs(ctx, func(_ string, rows []meter.LogEntry) error {
			for _, row := range rows {
				if model := row.Entry.Model; model != "" {
					models[model] = struct{}{}
				}
				if channel := row.Entry.Channel; channel != "" {
					channels[channel] = struct{}{}
				}
			}
			return nil
		})
		if err != nil {
			log.Printf("query log filter options: %v", err)
		}
		for model := range models {
			page.Models = append(page.Models, model)
		}
		for channel := range channels {
			page.Channels = append(page.Channels, channel)
		}
		slices.Sort(page.Models)
		slices.Sort(page.Channels)
	}
	return page
}

func (m *metrics) DeleteLogs(before time.Time) (int, error) { return m.ledger.ClearLogs(before) }
func (m *metrics) DeleteUsage() (int, error)                { return m.ledger.ClearUsage() }
func (m *metrics) SetRetention(r config.Retention) error {
	if err := r.Validate(); err != nil {
		return err
	}
	return m.ledger.SetPolicy(meter.Policy{MaxBytes: r.MaxBytes, MaxAge: time.Duration(r.MaxAgeDays) * 24 * time.Hour, UpstreamErrorMaxBytes: r.UpstreamErrorLogMaxBytes})
}
func (m *metrics) prune() error { return m.ledger.Prune() }
