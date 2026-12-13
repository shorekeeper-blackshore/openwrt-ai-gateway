package main

import (
	"context"
	"strconv"

	"aigateway/internal/admin"
	"aigateway/internal/meter"
)

func (m *metrics) UpstreamErrors(ctx context.Context, query admin.UpstreamErrorQuery) (admin.UpstreamErrorPage, error) {
	before, _ := strconv.ParseUint(query.Before, 10, 64)
	results, err := m.ledger.QueryUpstreamErrors(ctx, meter.UpstreamErrorQuery{
		KeyID: query.KeyID, Model: query.Model, Channel: query.Channel, Stage: query.Stage, Direction: query.Direction,
		Status: query.Status, Before: before, Limit: query.Limit, IncludeFilters: query.IncludeFilters,
	})
	if err != nil {
		return admin.UpstreamErrorPage{}, err
	}
	page := admin.UpstreamErrorPage{
		Rows: make([]admin.UpstreamErrorRecord, 0, len(results.Rows)), Bytes: results.Bytes,
		Models: results.Models, Channels: results.Channels, Stages: results.Stages, Statuses: results.Statuses,
	}
	if results.NextBefore != 0 {
		page.NextBefore = strconv.FormatUint(results.NextBefore, 10)
	}
	for _, row := range results.Rows {
		page.Rows = append(page.Rows, admin.UpstreamErrorRecord{
			LogRecord:            toLogRecord(meter.LogEntry{ID: row.ID, Entry: row.Entry}),
			UpstreamErrorDetails: toUpstreamErrorDetails(row.Failure),
		})
	}
	return page, nil
}

func (m *metrics) ExportUpstreamErrors(ctx context.Context, direction string, write func(string, []admin.ExportUpstreamErrorRecord) error) error {
	return m.ledger.ExportUpstreamErrors(ctx, func(source string, entries []meter.UpstreamErrorEntry) error {
		rows := make([]admin.ExportUpstreamErrorRecord, 0, len(entries))
		for _, row := range entries {
			if direction != "" && row.Failure.Direction != direction {
				continue
			}
			rows = append(rows, admin.ExportUpstreamErrorRecord{
				ExportLogRecord:      toExportLogRecord(meter.LogEntry{ID: row.ID, Entry: row.Entry}),
				UpstreamErrorDetails: toUpstreamErrorDetails(row.Failure),
			})
		}
		return write(source, rows)
	})
}

func toUpstreamErrorDetails(f meter.UpstreamFailure) admin.UpstreamErrorDetails {
	return admin.UpstreamErrorDetails{
		Direction: f.Direction, Stage: f.Stage, Summary: f.Summary, Detail: f.Detail, Body: f.Body, BodyTruncated: f.BodyTruncated,
		UpstreamRequestID: f.RequestID, ContentType: f.ContentType, UpstreamProtocol: f.Protocol,
		UpstreamModel: f.Model, Host: f.Host, Stream: f.Stream,
	}
}
