package main

import (
	"context"
	"strconv"

	"aigateway/internal/admin"
	"aigateway/internal/meter"
)

func (m *metrics) ExportLogs(ctx context.Context, write func(string, []admin.ExportLogRecord) error) error {
	return m.ledger.ExportLogs(ctx, func(source string, entries []meter.LogEntry) error {
		rows := make([]admin.ExportLogRecord, 0, len(entries))
		for _, row := range entries {
			rows = append(rows, toExportLogRecord(row))
		}
		return write(source, rows)
	})
}

func toLogRecord(row meter.LogEntry) admin.LogRecord {
	e := row.Entry
	return admin.LogRecord{
		ID: strconv.FormatUint(row.ID, 10), Time: e.Time, IP: e.IP, RequestID: e.RequestID,
		KeyID: e.KeyID, KeyName: e.KeyName, Model: e.Model, Protocol: e.Protocol,
		Channel: e.Channel, CachedInputTokens: e.CachedInputTokens,
		DownstreamReasoning: e.DownstreamReasoning, UpstreamReasoning: e.UpstreamReasoning,
		ReasoningBudget: e.ReasoningBudget, ReasoningRatio: e.ReasoningRatio,
		ReasoningMapped: e.ReasoningMapped, ReasoningAuto: e.ReasoningAuto,
		Status: e.Status, UpstreamStatus: e.UpstreamStatus,
		InputTokens: e.InputTokens, OutputTokens: e.OutputTokens,
		TotalTokens: e.TotalTokens, UsageKnown: e.UsageKnown, DurationMS: e.Duration.Milliseconds(),
	}
}

func toExportLogRecord(row meter.LogEntry) admin.ExportLogRecord {
	return admin.ExportLogRecord{
		LogRecord:   toLogRecord(row),
		InputTokens: row.Entry.InputTokens, OutputTokens: row.Entry.OutputTokens,
		TotalTokens: row.Entry.TotalTokens, CachedInputTokens: row.Entry.CachedInputTokens,
	}
}
