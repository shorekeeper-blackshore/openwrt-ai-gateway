package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

var ErrInvalidIPAccess = errors.New("invalid IP access policy")

// IPAccess is the global downstream policy. Only the selected list applies.
type IPAccess struct {
	Mode      string          `json:"mode"`
	Blacklist []IPAccessEntry `json:"blacklist"`
	Whitelist []IPAccessEntry `json:"whitelist"`
}

type IPAccessEntry struct {
	Entry   string `json:"entry"`
	Enabled bool   `json:"enabled"`
	prefix  netip.Prefix
}

func loadIPAccess(raw json.RawMessage) (IPAccess, error) {
	stored := struct {
		Mode      string          `json:"mode"`
		Blacklist json.RawMessage `json:"blacklist"`
		Whitelist json.RawMessage `json:"whitelist"`
		Entries   []string        `json:"entries"`
	}{Mode: "off", Entries: []string{}}
	if err := json.Unmarshal(raw, &stored); err != nil {
		return IPAccess{}, err
	}
	p := IPAccess{Mode: stored.Mode}
	if stored.Blacklist != nil || stored.Whitelist != nil {
		err := json.Unmarshal(raw, &p)
		return p, err
	}
	if stored.Entries == nil {
		return IPAccess{}, fmt.Errorf("%w: legacy entries must be an array", ErrInvalidIPAccess)
	}
	p.Blacklist, p.Whitelist = []IPAccessEntry{}, []IPAccessEntry{}
	entries := make([]IPAccessEntry, 0, len(stored.Entries))
	for _, entry := range stored.Entries {
		entries = append(entries, IPAccessEntry{Entry: entry, Enabled: p.Mode != "off"})
	}
	if p.Mode == "whitelist" {
		p.Whitelist = entries
	} else {
		// Legacy off policies carried no list type. Keep their rules as disabled blacklist entries.
		p.Blacklist = entries
	}
	return p, nil
}

func (p IPAccess) clone() IPAccess {
	p.Blacklist = append([]IPAccessEntry{}, p.Blacklist...)
	p.Whitelist = append([]IPAccessEntry{}, p.Whitelist...)
	return p
}

func (p *IPAccess) prepare() error {
	switch p.Mode {
	case "off", "blacklist", "whitelist":
	default:
		return fmt.Errorf("%w: mode must be off, blacklist, or whitelist", ErrInvalidIPAccess)
	}
	blacklist, err := prepareIPAccessList("blacklist", p.Blacklist)
	if err != nil {
		return err
	}
	whitelist, err := prepareIPAccessList("whitelist", p.Whitelist)
	if err != nil {
		return err
	}
	p.Blacklist, p.Whitelist = blacklist, whitelist
	return nil
}

func prepareIPAccessList(name string, raw []IPAccessEntry) ([]IPAccessEntry, error) {
	if raw == nil {
		return nil, fmt.Errorf("%w: %s must be an array", ErrInvalidIPAccess, name)
	}
	entries := make([]IPAccessEntry, 0, len(raw))
	seen := make(map[netip.Prefix]bool, len(raw))
	for i, rule := range raw {
		entry, prefix, err := parseIPAccessEntry(strings.TrimSpace(rule.Entry))
		if err != nil {
			return nil, fmt.Errorf("%w: %s entry %d must be an IPv4 or IPv6 address or CIDR prefix", ErrInvalidIPAccess, name, i+1)
		}
		if enabled, duplicate := seen[prefix]; duplicate {
			if enabled != rule.Enabled {
				return nil, fmt.Errorf("%w: %s entry %d conflicts with an earlier entry", ErrInvalidIPAccess, name, i+1)
			}
			continue
		}
		seen[prefix] = rule.Enabled
		entries = append(entries, IPAccessEntry{Entry: entry, Enabled: rule.Enabled, prefix: prefix})
	}
	return entries, nil
}

func parseIPAccessEntry(entry string) (string, netip.Prefix, error) {
	if strings.Contains(entry, "/") {
		prefix, err := netip.ParsePrefix(entry)
		if err != nil {
			return "", netip.Prefix{}, err
		}
		if prefix.Addr().Is4In6() && prefix.Bits() >= 96 {
			prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
		}
		prefix = prefix.Masked()
		return prefix.String(), prefix, nil
	}
	addr, err := netip.ParseAddr(entry)
	if err != nil || addr.Zone() != "" {
		return "", netip.Prefix{}, ErrInvalidIPAccess
	}
	addr = addr.Unmap()
	return addr.String(), netip.PrefixFrom(addr, addr.BitLen()), nil
}

// Range displays the endpoints of a prepared rule. The IPv4 network address
// is omitted from the display for /0 through /30 and still matches the rule.
func (e IPAccessEntry) Range() string {
	if !strings.Contains(e.Entry, "/") {
		return e.Entry
	}
	first := e.prefix.Addr()
	lastBytes := first.As16()
	for bit := 0; bit < first.BitLen()-e.prefix.Bits(); bit++ {
		lastBytes[len(lastBytes)-1-bit/8] |= 1 << (bit % 8)
	}
	last := netip.AddrFrom16(lastBytes)
	if first.Is4() {
		last = last.Unmap()
		if e.prefix.Bits() <= 30 {
			first = first.Next()
		}
	}
	return first.String() + " - " + last.String()
}

func (p IPAccess) allows(addr netip.Addr) bool { return p.Allows(addr) }

func (p IPAccess) Allows(addr netip.Addr) bool {
	if p.Mode == "off" {
		return true
	}
	if !addr.IsValid() {
		return false
	}
	list := p.Blacklist
	whitelist := p.Mode == "whitelist"
	if whitelist {
		list = p.Whitelist
	}
	addr = addr.WithZone("").Unmap()
	for _, entry := range list {
		if entry.Enabled && entry.prefix.Contains(addr) {
			return whitelist
		}
	}
	return p.Mode == "blacklist"
}

// DownstreamSnapshot returns one consistent configuration revision and whether
// the global policy permits the peer. Authentication may select a key override.
func (s *Store) DownstreamSnapshot(peer netip.Addr) (Data, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snapshot(), s.data.IPAccess.Allows(peer)
}

func (s *Store) IPAccessPolicy() IPAccess {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.IPAccess.clone()
}

func (s *Store) SetIPAccess(policy IPAccess) (IPAccess, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.data
	next.IPAccess = policy
	if err := s.save(next); err != nil {
		return IPAccess{}, err
	}
	return s.data.IPAccess.clone(), nil
}
