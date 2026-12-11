package config

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

// MaxRetentionBytes keeps byte budgets exact in browser JSON clients.
const MaxRetentionBytes int64 = 1<<53 - 1

const maxRetentionDays = 365

const DefaultUpstreamErrorLogMaxBytes int64 = 8 << 20

// Retention configures separate request and upstream error log budgets.
// Zero days disables request log age pruning.
type Retention struct {
	MaxAgeDays               int   `json:"max_age_days"`
	MaxBytes                 int64 `json:"max_bytes"`
	AgeManaged               bool  `json:"age_managed,omitempty"`
	SizeManaged              bool  `json:"size_managed,omitempty"`
	UpstreamErrorLogMaxBytes int64 `json:"upstream_error_log_max_bytes"`
}

func (r Retention) Validate() error {
	if r.MaxAgeDays < 0 || r.MaxAgeDays > maxRetentionDays {
		return errors.New("日志保留天数须为 0 到 365 的整数")
	}
	if r.MaxBytes <= 0 || r.MaxBytes > MaxRetentionBytes {
		return errors.New("日志明细存储上限超出范围")
	}
	if r.UpstreamErrorLogMaxBytes <= 0 || r.UpstreamErrorLogMaxBytes > MaxRetentionBytes {
		return errors.New("上游异常日志存储上限超出范围")
	}
	return nil
}

func ParseRetentionDays(text string) (int, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0, nil
	}
	n, err := strconv.ParseUint(text, 10, 16)
	if err != nil || n > maxRetentionDays {
		return 0, errors.New("日志保留天数须为 0 到 365 的整数")
	}
	return int(n), nil
}

// ParseRetentionBytes accepts positive integer byte amounts with an optional
// case-insensitive binary K, M or G suffix.
func ParseRetentionBytes(text string) (int64, error) {
	text = strings.ToUpper(strings.TrimSpace(text))
	var multiplier uint64 = 1
	if len(text) > 0 {
		switch text[len(text)-1] {
		case 'K':
			multiplier = 1 << 10
		case 'M':
			multiplier = 1 << 20
		case 'G':
			multiplier = 1 << 30
		}
	}
	if multiplier != 1 {
		text = text[:len(text)-1]
	}
	n, err := strconv.ParseUint(text, 10, 64)
	if err != nil || n == 0 || n > uint64(MaxRetentionBytes)/multiplier {
		return 0, errors.New("日志明细存储上限须为正整数，可加 K、M 或 G 后缀")
	}
	return int64(n * multiplier), nil
}

// RetentionInput is the wire/storage shape, including the ignored legacy option.
type RetentionInput struct {
	MaxAgeDays               json.RawMessage `json:"max_age_days"`
	MaxBytes                 json.RawMessage `json:"max_bytes"`
	LegacyGuard              json.RawMessage `json:"protect_minutes"`
	UpstreamErrorLogMaxBytes json.RawMessage `json:"upstream_error_log_max_bytes"`
}

// Parse merges fields that are present into defaults. Legacy zero byte budgets
// may be converted to the corresponding effective value when loading old files.
func (in RetentionInput) Parse(defaults Retention, legacy bool) (Retention, error) {
	r := defaults
	if len(in.MaxAgeDays) != 0 {
		text, err := retentionValue(in.MaxAgeDays)
		if err != nil {
			return Retention{}, err
		}
		r.MaxAgeDays, err = ParseRetentionDays(text)
		if err != nil {
			return Retention{}, err
		}
	}
	if len(in.MaxBytes) != 0 {
		text, err := retentionValue(in.MaxBytes)
		if err != nil {
			return Retention{}, err
		}
		if legacy && string(in.MaxBytes) == "0" {
			r.MaxBytes = 8 << 20
		} else {
			r.MaxBytes, err = ParseRetentionBytes(text)
			if err != nil {
				return Retention{}, err
			}
		}
	}
	if len(in.UpstreamErrorLogMaxBytes) != 0 {
		text, err := retentionValue(in.UpstreamErrorLogMaxBytes)
		if err == nil {
			r.UpstreamErrorLogMaxBytes, err = ParseRetentionBytes(text)
		}
		if err != nil {
			return Retention{}, errors.New("上游异常日志存储上限须为正整数，可加 K、M 或 G 后缀")
		}
	}
	return r, r.Validate()
}

// SetRetentionOverrides sets the service-managed fields before starting the servers.
func (s *Store) SetRetentionOverrides(overrides Retention) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	effective := overrides.applyTo(s.data.Retention)
	if err := effective.Validate(); err != nil {
		return err
	}
	s.overrides = overrides
	return nil
}

func (s *Store) effectiveRetention(r Retention) Retention { return s.overrides.applyTo(r) }

func (r Retention) applyTo(base Retention) Retention {
	if r.AgeManaged {
		base.AgeManaged = true
		base.MaxAgeDays = r.MaxAgeDays
	}
	if r.SizeManaged {
		base.SizeManaged = true
		base.MaxBytes = r.MaxBytes
	}
	return base
}

// UpdateRetention persists the editable fields and applies the effective policy
// in the same order for concurrent updates. apply must not call back into Store.
func (s *Store) UpdateRetention(input RetentionInput, apply func(Retention) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.data
	current := s.effectiveRetention(previous.Retention)
	next, err := input.Parse(current, false)
	if err != nil {
		return err
	}
	if (current.AgeManaged && next.MaxAgeDays != current.MaxAgeDays) ||
		(current.SizeManaged && next.MaxBytes != current.MaxBytes) {
		return errors.New("请在 LuCI 或服务启动配置中修改锁定的日志设置")
	}
	data := previous
	data.Retention.UpstreamErrorLogMaxBytes = next.UpstreamErrorLogMaxBytes
	if !current.AgeManaged {
		data.Retention.MaxAgeDays = next.MaxAgeDays
	}
	if !current.SizeManaged {
		data.Retention.MaxBytes = next.MaxBytes
	}
	if err := s.save(data); err != nil {
		return err
	}
	if apply != nil {
		if err := apply(next); err != nil {
			return errors.Join(err, s.save(previous))
		}
	}
	return nil
}

func retentionValue(raw json.RawMessage) (string, error) {
	if string(raw) == "null" {
		return "", nil
	}
	if raw[0] != '"' {
		return string(raw), nil
	}
	var text string
	err := json.Unmarshal(raw, &text)
	return text, err
}
