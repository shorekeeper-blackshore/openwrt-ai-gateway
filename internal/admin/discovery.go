package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"aigateway/internal/config"
	"aigateway/internal/gateway"
)

var (
	errImportChannelMissing = errors.New("channel not found")
	errImportNoChanges      = errors.New("no new models to import")
)

func (s *Server) channelDiscovery(w http.ResponseWriter, r *http.Request, p string) bool {
	id, action, ok := strings.Cut(strings.TrimPrefix(p, "/channels/"), "/")
	if !ok || id == "" {
		return false
	}
	method := ""
	switch action {
	case "scan":
		method = http.MethodGet
	case "import":
		method = http.MethodPost
	default:
		return false
	}
	if r.Method != method {
		w.Header().Set("Allow", method)
		s.fail(w, http.StatusMethodNotAllowed, "method not allowed")
		return true
	}
	if action == "scan" {
		s.scanChannel(w, r, id)
	} else {
		s.importChannelModels(w, r, id)
	}
	return true
}

func (s *Server) scanChannel(w http.ResponseWriter, r *http.Request, id string) {
	channel, ok := findChannel(s.store.Snapshot(), id)
	if !ok {
		s.fail(w, http.StatusNotFound, "channel not found")
		return
	}
	models, err := s.modelScanner.ScanModels(r.Context(), channel)
	switch {
	case err == nil:
		s.json(w, http.StatusOK, struct {
			Models []gateway.DiscoveredModel `json:"models"`
		}{Models: models})
	case errors.Is(err, context.DeadlineExceeded):
		s.fail(w, http.StatusGatewayTimeout, "Upstream model scan timed out")
	case errors.Is(err, gateway.ErrModelScanBusy):
		s.fail(w, http.StatusTooManyRequests, err.Error())
	default:
		s.fail(w, http.StatusBadGateway, err.Error())
	}
}

func (s *Server) importChannelModels(w http.ResponseWriter, r *http.Request, id string) {
	var in struct {
		Models []struct {
			ID            string `json:"id"`
			UpstreamModel string `json:"upstream_model"`
		} `json:"models"`
		DeleteIDs []string `json:"delete_ids"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Models == nil {
		s.fail(w, http.StatusBadRequest, "models array required")
		return
	}
	inserted, skipped := 0, 0
	err := s.store.Update(func(data *config.Data) error {
		channel, ok := findChannel(*data, id)
		if !ok {
			return errImportChannelMissing
		}
		ids := make(map[string]bool, len(data.Models))
		upstreamModels := make(map[string]bool)
		for _, model := range data.Models {
			ids[model.ID] = true
			if model.ChannelID == id {
				upstreamModels[discoveryUpstreamID(channel.Protocol, model.UpstreamModel)] = true
			}
		}
		for _, row := range in.Models {
			upstreamID := discoveryUpstreamID(channel.Protocol, row.UpstreamModel)
			if ids[row.ID] || upstreamModels[upstreamID] {
				if in.DeleteIDs != nil {
					return fmt.Errorf("模型 ID 已存在或上游模型已配置：%s / %s", row.ID, row.UpstreamModel)
				}
				skipped++
				continue
			}
			if channel.Protocol == "gemini" && (upstreamID == "" || strings.ContainsAny(upstreamID, "/:")) {
				return errors.New("invalid Gemini upstream model ID")
			}
			data.Models = append(data.Models, config.Model{
				ID: row.ID, ChannelID: id, UpstreamModel: row.UpstreamModel, Enabled: true, Capabilities: []string{},
			})
			ids[row.ID] = true
			upstreamModels[upstreamID] = true
			inserted++
		}
		if len(in.DeleteIDs) > 0 {
			return removeModelRoutes(data, in.DeleteIDs, id)
		}
		if inserted == 0 {
			return errImportNoChanges
		}
		return nil
	})
	var pathErr *os.PathError
	switch {
	case err == nil || errors.Is(err, errImportNoChanges):
		s.json(w, http.StatusOK, map[string]int{"inserted": inserted, "skipped": skipped})
	case errors.Is(err, errImportChannelMissing):
		s.fail(w, http.StatusNotFound, err.Error())
	case errors.As(err, &pathErr):
		s.fail(w, http.StatusInternalServerError, "Could not save imported models")
	default:
		s.fail(w, http.StatusBadRequest, err.Error())
	}
}

func findChannel(data config.Data, id string) (config.Channel, bool) {
	for _, channel := range data.Channels {
		if channel.ID == id {
			return channel, true
		}
	}
	return config.Channel{}, false
}

func discoveryUpstreamID(protocol, id string) string {
	if protocol == "gemini" {
		return strings.TrimPrefix(id, "models/")
	}
	return id
}
