package config

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"aigateway/internal/protocol"
)

type Channel struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	BaseURL  string `json:"base_url"`
	APIKey   string `json:"api_key,omitempty"`
	ProxyURL string `json:"proxy_url,omitempty"`
	Disabled bool   `json:"disabled,omitempty"`
}

type Model struct {
	ID            string   `json:"id"`
	ChannelID     string   `json:"channel_id"`
	UpstreamModel string   `json:"upstream_model"`
	Enabled       bool     `json:"enabled"`
	Capabilities  []string `json:"capabilities"`
}

type Key struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Models     []string   `json:"models"`
	AllModels  bool       `json:"all_models,omitempty"`
	Enabled    bool       `json:"enabled"`
	Deleted    bool       `json:"deleted,omitempty"`
	Digest     string     `json:"digest,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	TokenLimit int64      `json:"token_limit,omitempty"`
	IPAccess   IPAccess   `json:"ip_access"`
}

const DefaultRequestBodyMiB = 16

func ValidateRequestBodyMiB(limit int64) error {
	if limit < 0 {
		return errors.New("请输入非负整数，0 表示不设上限")
	}
	if limit > (1<<63-1)>>20 {
		return errors.New("请求体大小上限超出可表示范围")
	}
	return nil
}

type Data struct {
	MaxRequestBodyMiB     int64                           `json:"max_request_body_mib"`
	MaxConcurrentRequests int                             `json:"max_concurrent_requests"`
	CircuitBreaker        CircuitBreakerPolicy            `json:"circuit_breaker"`
	Channels              []Channel                       `json:"channels"`
	Models                []Model                         `json:"models"`
	Keys                  []Key                           `json:"keys"`
	Retention             Retention                       `json:"retention"`
	ReasoningMappings     protocol.ReasoningMappings      `json:"reasoning_mappings,omitempty"`
	ReasoningBudget       *protocol.ReasoningBudgetPolicy `json:"reasoning_budget,omitempty"`
	IPAccess              IPAccess                        `json:"ip_access"`
}

type Store struct {
	mu        sync.RWMutex
	data      Data
	path      string
	overrides Retention
}

func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	s := &Store{path: filepath.Join(dir, "config.json"), data: Data{
		Channels: []Channel{}, Models: []Model{}, Keys: []Key{},
		CircuitBreaker:        DefaultCircuitBreakerPolicy(),
		MaxConcurrentRequests: 16,
		MaxRequestBodyMiB:     DefaultRequestBodyMiB,
		Retention:             Retention{MaxAgeDays: 7, MaxBytes: 1 << 20, UpstreamErrorLogMaxBytes: DefaultUpstreamErrorLogMaxBytes},
		IPAccess:              IPAccess{Mode: "off", Blacklist: []IPAccessEntry{}, Whitelist: []IPAccessEntry{}},
	}}
	b, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	stored := struct {
		*Data
		Retention RetentionInput  `json:"retention"`
		IPAccess  json.RawMessage `json:"ip_access"`
	}{Data: &s.data}
	if err := json.Unmarshal(b, &stored); err != nil {
		return nil, err
	}
	if stored.IPAccess != nil {
		s.data.IPAccess, err = loadIPAccess(stored.IPAccess)
		if err != nil {
			return nil, err
		}
	}
	s.data.Retention, err = stored.Retention.Parse(s.data.Retention, true)
	if err != nil {
		return nil, err
	}
	s.data.ReasoningMappings.MigrateLegacyGeminiMax()
	if err := s.data.prepare(); err != nil {
		return nil, err
	}
	return s, nil
}

func clone(d Data) Data {
	d.CircuitBreaker.FallbackModels = append([]string{}, d.CircuitBreaker.FallbackModels...)
	d.ReasoningMappings = d.ReasoningMappings.Clone()
	if d.ReasoningBudget != nil {
		policy := d.ReasoningBudget.Clone()
		d.ReasoningBudget = &policy
	}
	d.IPAccess = d.IPAccess.clone()
	d.Channels = append([]Channel{}, d.Channels...)
	d.Models = append([]Model{}, d.Models...)
	d.Keys = append([]Key{}, d.Keys...)
	for i := range d.Models {
		d.Models[i].Capabilities = append([]string{}, d.Models[i].Capabilities...)
	}
	for i := range d.Keys {
		d.Keys[i].Models = append([]string{}, d.Keys[i].Models...)
		d.Keys[i].IPAccess = d.Keys[i].IPAccess.clone()
	}
	return d
}

func (s *Store) MaxConcurrentRequests() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.MaxConcurrentRequests
}

func (s *Store) Snapshot() Data {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snapshot()
}

// snapshot returns an independent copy while the caller holds the store lock.
func (s *Store) snapshot() Data {
	d := clone(s.data)
	d.Retention = s.effectiveRetention(d.Retention)
	return d
}

func (s *Store) Update(fn func(*Data) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := clone(s.data)
	if err := fn(&next); err != nil {
		return err
	}
	return s.save(next)
}

// save persists next while the caller holds the store lock.
func (s *Store) save(next Data) error {
	if err := next.prepare(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	if err := AtomicWrite(s.path, b); err != nil {
		return err
	}
	s.data = next
	return nil
}

func AtomicWrite(path string, b []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".aigateway-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		defer d.Close()
		_ = d.Sync()
	}
	return nil
}

var idPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$`)
var upstreamModelPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_./:@-]{0,255}$`)

func (d *Data) prepare() error {
	if err := d.IPAccess.prepare(); err != nil {
		return err
	}
	return d.validate()
}

func (d Data) validate() error {
	if err := ValidateRequestBodyMiB(d.MaxRequestBodyMiB); err != nil {
		return err
	}
	if d.MaxConcurrentRequests < 0 {
		return errors.New("全局并发数不能为负数")
	}
	if err := d.CircuitBreaker.Validate(); err != nil {
		return err
	}
	if d.ReasoningMappings != nil {
		if err := d.ReasoningMappings.Validate(); err != nil {
			return err
		}
	}
	if d.ReasoningBudget != nil {
		if err := d.ReasoningBudget.Validate(); err != nil {
			return fmt.Errorf("reasoning_budget: %w", err)
		}
	}
	if len(d.Channels) > 64 || len(d.Models) > 256 || len(d.Keys) > 2048 {
		return errors.New("配置数量超过上限")
	}
	channels := make(map[string]bool)
	models := make(map[string]bool)
	keys := make(map[string]bool)
	for _, c := range d.Channels {
		if !idPattern.MatchString(c.ID) || channels[c.ID] || len(c.Name) > 100 || strings.TrimSpace(c.Name) == "" {
			return errors.New("无效或重复的渠道 ID/名称")
		}
		switch c.Protocol {
		case "chat", "responses", "anthropic", "gemini":
		default:
			return errors.New("不支持的上游协议")
		}
		if err := checkURL(c.BaseURL, false); err != nil {
			return fmt.Errorf("上游地址: %w", err)
		}
		if c.ProxyURL != "" {
			if err := checkURL(c.ProxyURL, true); err != nil {
				return fmt.Errorf("出站代理: %w", err)
			}
		}
		if len(c.APIKey) > 4096 || strings.ContainsAny(c.APIKey, "\r\n\x00") {
			return errors.New("无效的上游 Key")
		}
		channels[c.ID] = true
	}
	for _, m := range d.Models {
		if !idPattern.MatchString(m.ID) || models[m.ID] || !channels[m.ChannelID] || !upstreamModelPattern.MatchString(m.UpstreamModel) {
			return errors.New("无效或重复的模型 ID、上游模型或关联渠道")
		}
		if len(m.Capabilities) > 16 {
			return errors.New("模型能力数量超过上限")
		}
		for _, c := range m.Capabilities {
			switch c {
			case "stream", "tools", "vision", "structured_output", "reasoning", "multimodal", "native_tools":
			default:
				return errors.New("未知模型能力")
			}
		}
		models[m.ID] = true
	}
	for i := range d.Keys {
		k := &d.Keys[i]
		if k.IPAccess.Mode == "" {
			k.IPAccess = IPAccess{Mode: "off", Blacklist: []IPAccessEntry{}, Whitelist: []IPAccessEntry{}}
		}
		if err := k.IPAccess.prepare(); err != nil {
			return fmt.Errorf("key %s IP access: %w", k.ID, err)
		}
		if !idPattern.MatchString(k.ID) || keys[k.ID] || len(k.Name) > 100 || strings.TrimSpace(k.Name) == "" {
			return errors.New("无效或重复的 Key ID/名称")
		}
		if k.TokenLimit < 0 || (k.ExpiresAt != nil && k.ExpiresAt.IsZero()) {
			return errors.New("无效的 Key 有效期或 Token 额度")
		}
		if !k.Deleted && len(k.Digest) != 64 {
			return errors.New("无效的 Key 摘要")
		}
		if len(k.Models) > 256 {
			return errors.New("模型白名单数量超过上限")
		}
		for _, m := range k.Models {
			if !models[m] {
				return errors.New("Key 白名单含不存在的模型")
			}
		}
		keys[k.ID] = true
	}
	return d.Retention.Validate()
}

func checkURL(raw string, proxy bool) error {
	if len(raw) > 2048 {
		return errors.New("URL 太长")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return errors.New("请输入不含查询参数或片段的 URL")
	}
	if proxy {
		switch u.Scheme {
		case "http", "https", "socks5", "socks5h":
		default:
			return errors.New("代理协议须为 HTTP、HTTPS 或 SOCKS5")
		}
		if u.Path != "" && u.Path != "/" {
			return errors.New("代理 URL 不应包含路径")
		}
	} else if (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return errors.New("上游 URL 须使用 HTTP(S)，认证请使用独立字段")
	}
	return nil
}

func RandomToken(size int) (string, error) {
	b := make([]byte, size)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func Digest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
