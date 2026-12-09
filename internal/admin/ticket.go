package admin

import (
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"aigateway/internal/config"
)

const luciTicketLifetime = 90 * time.Second

// IssueLuCITicket creates a short-lived, one-use bridge ticket for an authenticated rpcd caller.
func IssueLuCITicket(dir string) (string, error) {
	if dir == "" {
		return "", errors.New("ticket directory is required")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return "", err
	}
	now := time.Now()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		value, readErr := os.ReadFile(path)
		expires, parseErr := strconv.ParseInt(strings.TrimSpace(string(value)), 10, 64)
		if readErr != nil || parseErr != nil || now.Unix() >= expires {
			_ = os.Remove(path)
		}
	}
	ticket, err := config.RandomToken(32)
	if err != nil {
		return "", err
	}
	decoded, err := base64.RawURLEncoding.DecodeString(ticket)
	if err != nil || len(decoded) != 32 {
		return "", errors.New("failed to generate authorization ticket")
	}
	path := filepath.Join(dir, ticket)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	_, writeErr := file.WriteString(strconv.FormatInt(now.Add(luciTicketLifetime).Unix(), 10) + "\n")
	if writeErr == nil {
		writeErr = file.Sync()
	}
	closeErr := file.Close()
	if writeErr != nil {
		_ = os.Remove(path)
		return "", writeErr
	}
	if closeErr != nil {
		_ = os.Remove(path)
		return "", closeErr
	}
	return ticket, nil
}
