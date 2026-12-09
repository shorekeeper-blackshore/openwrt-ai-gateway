package main

import (
	"log"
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

func (m *metrics) record(r gateway.Record) error {
	return m.ledger.Add(meter.Entry{Time: r.Time, IP: r.IP, KeyID: r.KeyID, KeyName: r.KeyName, Model: r.Model, Protocol: r.Protocol, DownstreamReasoning: r.DownstreamReasoning, UpstreamReasoning: r.UpstreamReasoning, Status: r.Status, InputTokens: r.Input, OutputTokens: r.Output, TotalTokens: r.Total, UsageKnown: r.Known, Duration: r.Duration})
}

func (m *metrics) Usage(keyID string, from, to time.Time) []admin.UsageTotal {
	results := make(map[string]admin.UsageTotal)
	names := make(map[string]string)
	for _, key := range m.config.Snapshot().Keys {
		if keyID != "" && key.ID != keyID {
			continue
		}
		names[key.ID] = key.Name
	}
	totals, models := m.ledger.QueryUsageWithModels(from, to)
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
		r.InputTokens += total.InputTokens
		r.OutputTokens += total.OutputTokens
		r.TotalTokens += total.TotalTokens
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
		row.InputTokens += total.InputTokens
		row.OutputTokens += total.OutputTokens
		row.TotalTokens += total.TotalTokens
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

func (m *metrics) Logs(query admin.LogQuery) admin.LogPage {
	before, _ := strconv.ParseUint(query.Before, 10, 64)
	rows, err := m.ledger.QueryLogs(query.KeyID, before, query.Limit+1)
	page := admin.LogPage{Rows: []admin.LogRecord{}}
	if err != nil {
		log.Printf("query logs: %v", err)
		return page
	}
	if len(rows) > query.Limit {
		rows = rows[:query.Limit]
		page.NextBefore = strconv.FormatUint(rows[len(rows)-1].ID, 10)
	}
	for _, r := range rows {
		e := r.Entry
		page.Rows = append(page.Rows, admin.LogRecord{ID: strconv.FormatUint(r.ID, 10), Time: e.Time, IP: e.IP, KeyID: e.KeyID, KeyName: e.KeyName, Model: e.Model, Protocol: e.Protocol, DownstreamReasoning: e.DownstreamReasoning, UpstreamReasoning: e.UpstreamReasoning, Status: e.Status, InputTokens: e.InputTokens, OutputTokens: e.OutputTokens, TotalTokens: e.TotalTokens, UsageKnown: e.UsageKnown, DurationMS: e.Duration.Milliseconds()})
	}
	page.Bytes, _ = m.ledger.LogBytes()
	return page
}

func (m *metrics) DeleteLogs(before time.Time) (int, error) { return m.ledger.ClearLogs(before) }
func (m *metrics) DeleteUsage() (int, error)                { return m.ledger.ClearUsage() }
func (m *metrics) SetRetention(r config.Retention) error {
	if err := (config.Data{Retention: r}).Validate(); err != nil {
		return err
	}
	return m.ledger.SetPolicy(meter.Policy{MaxBytes: r.MaxBytes, MaxAge: time.Duration(r.MaxAgeDays) * 24 * time.Hour, ProtectRecent: time.Duration(r.ProtectMinutes) * time.Minute})
}
func (m *metrics) prune() error { return m.ledger.Prune() }
