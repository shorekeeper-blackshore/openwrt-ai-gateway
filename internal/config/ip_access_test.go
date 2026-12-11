package config

import (
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIPAccessPolicyKeepsPreviousRulesOnSaveError(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	policy := IPAccess{Mode: "blacklist", Blacklist: []IPAccessEntry{{Entry: "192.0.2.10", Enabled: true}}, Whitelist: []IPAccessEntry{}}
	saved, err := store.SetIPAccess(policy)
	if err != nil {
		t.Fatal(err)
	}
	// Neither the input nor the returned entries can mutate the stored policy.
	policy.Blacklist[0].Entry = "203.0.113.10"
	saved.Blacklist[0].Entry = "203.0.113.10"

	oldPath := filepath.Join(dir, "config.json")
	backupPath := filepath.Join(dir, "config.backup")
	if err := os.Rename(oldPath, backupPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(oldPath, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetIPAccess(IPAccess{Mode: "off", Blacklist: []IPAccessEntry{}, Whitelist: []IPAccessEntry{}}); err == nil {
		t.Fatal("expected an error replacing the configuration directory")
	}
	got := store.IPAccessPolicy()
	if got.Mode != "blacklist" || len(got.Blacklist) != 1 || got.Blacklist[0].Entry != "192.0.2.10" {
		t.Fatalf("policy after failed save = %+v", got)
	}
	if _, allowed := store.DownstreamSnapshot(netip.MustParseAddr("192.0.2.10")); allowed {
		t.Fatal("previous deny rule was lost on failed save")
	}
	if _, allowed := store.DownstreamSnapshot(netip.MustParseAddr("203.0.113.10")); !allowed {
		t.Fatal("mutating caller entries changed the stored rule")
	}
}

func TestIPAccessCIDRAddressFamilies(t *testing.T) {
	policy := IPAccess{Mode: "whitelist", Blacklist: []IPAccessEntry{}, Whitelist: []IPAccessEntry{{Entry: "::/0", Enabled: true}}}
	if err := policy.prepare(); err != nil {
		t.Fatal(err)
	}
	if !policy.allows(netip.MustParseAddr("2001:db8::1")) {
		t.Fatal("IPv6 default route should include IPv6 peers")
	}
	for _, address := range []string{"192.0.2.10", "::ffff:192.0.2.10"} {
		if policy.allows(netip.MustParseAddr(address)) {
			t.Fatalf("IPv6 default route should exclude IPv4 peer %s", address)
		}
	}
}

func TestIPAccessEntryRanges(t *testing.T) {
	for _, tc := range []struct{ input, entry, display string }{
		{" 192.168.0.123/24 ", "192.168.0.0/24", "192.168.0.1 - 192.168.0.255"},
		{"192.168.0.78/0", "0.0.0.0/0", "0.0.0.1 - 255.255.255.255"},
		{"192.168.0.254/30", "192.168.0.252/30", "192.168.0.253 - 192.168.0.255"},
		{"192.168.0.255/31", "192.168.0.254/31", "192.168.0.254 - 192.168.0.255"},
		{"192.168.0.255/32", "192.168.0.255/32", "192.168.0.255 - 192.168.0.255"},
		{"192.168.0.255", "192.168.0.255", "192.168.0.255"},
		{"::FFFF:192.168.0.255/120", "192.168.0.0/24", "192.168.0.1 - 192.168.0.255"},
		{"2001:0DB8:eFFF::1/33", "2001:db8:8000::/33", "2001:db8:8000:: - 2001:db8:ffff:ffff:ffff:ffff:ffff:ffff"},
		{"2001:db8::f/128", "2001:db8::f/128", "2001:db8::f - 2001:db8::f"},
		{"2001:0DB8::f", "2001:db8::f", "2001:db8::f"},
		{"::/0", "::/0", ":: - ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff"},
	} {
		t.Run(tc.input, func(t *testing.T) {
			entries, err := prepareIPAccessList("blacklist", []IPAccessEntry{{Entry: tc.input, Enabled: true}})
			if err != nil {
				t.Fatal(err)
			}
			if got := entries[0]; got.Entry != tc.entry || got.Range() != tc.display {
				t.Fatalf("normalized entry and range = %q, %q, want %q, %q", got.Entry, got.Range(), tc.entry, tc.display)
			}
		})
	}
}

func TestIPAccessLegacyDefaults(t *testing.T) {
	for _, tc := range []struct {
		stored, mode string
		allow        bool
	}{
		{`null`, "off", true},
		{`{}`, "off", true},
		{`{"entries":["192.0.2.10"]}`, "off", true},
		{`{"mode":"whitelist"}`, "whitelist", false},
	} {
		t.Run(tc.stored, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"ip_access":`+tc.stored+`}`), 0600); err != nil {
				t.Fatal(err)
			}
			store, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			if policy := store.IPAccessPolicy(); policy.Mode != tc.mode {
				t.Fatalf("mode = %q, want %q", policy.Mode, tc.mode)
			}
			if _, allowed := store.DownstreamSnapshot(netip.MustParseAddr("192.0.2.10")); allowed != tc.allow {
				t.Fatalf("allowed = %v, want %v", allowed, tc.allow)
			}
		})
	}
}

func TestLegacyKeysDefaultToIndependentOffPolicies(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	legacy := `{"keys":[{"id":"legacy","name":"Legacy","digest":"` + strings.Repeat("a", 64) + `","enabled":true}]}`
	if err := os.WriteFile(path, []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	policy := store.Snapshot().Keys[0].IPAccess
	if policy.Mode != "off" || policy.Blacklist == nil || policy.Whitelist == nil {
		t.Fatalf("legacy key policy = %+v", policy)
	}
	if err := store.Update(func(d *Data) error {
		d.Keys[0].IPAccess = IPAccess{Mode: "whitelist", Blacklist: []IPAccessEntry{{Entry: "198.51.100.0/24", Enabled: false}}, Whitelist: []IPAccessEntry{{Entry: "192.0.2.0/24", Enabled: true}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := reopened.Snapshot().Keys[0].IPAccess
	if got.Mode != "whitelist" || len(got.Blacklist) != 1 || len(got.Whitelist) != 1 || got.Blacklist[0].Entry != "198.51.100.0/24" || got.Whitelist[0].Entry != "192.0.2.0/24" {
		t.Fatalf("persisted key policy lists = %+v", got)
	}
}

func TestIPAccessMigratesLegacyPolicies(t *testing.T) {
	for _, tc := range []struct {
		mode                     string
		matching, outside, badIP bool
		wantJSON                 string
	}{
		{"blacklist", false, true, false, `{"mode":"blacklist","blacklist":[{"entry":"192.0.2.0/24","enabled":true}],"whitelist":[]}`},
		{"whitelist", true, false, false, `{"mode":"whitelist","blacklist":[],"whitelist":[{"entry":"192.0.2.0/24","enabled":true}]}`},
		{"off", true, true, true, `{"mode":"off","blacklist":[{"entry":"192.0.2.0/24","enabled":false}],"whitelist":[]}`},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.json")
			legacy := `{"ip_access":{"mode":"` + tc.mode + `","entries":["192.0.2.10/24","192.0.2.0/24"]}}`
			if err := os.WriteFile(path, []byte(legacy), 0600); err != nil {
				t.Fatal(err)
			}
			store, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, peer := range []struct {
				address netip.Addr
				allowed bool
			}{
				{netip.MustParseAddr("192.0.2.0"), tc.matching},
				{netip.MustParseAddr("203.0.113.10"), tc.outside},
				{netip.Addr{}, tc.badIP},
			} {
				if _, allowed := store.DownstreamSnapshot(peer.address); allowed != peer.allowed {
					t.Errorf("allowed(%s) = %v, want %v", peer.address, allowed, peer.allowed)
				}
			}
			if got, err := json.Marshal(store.IPAccessPolicy()); err != nil || string(got) != tc.wantJSON {
				t.Fatalf("migrated policy = %s (%v), want %s", got, err, tc.wantJSON)
			}
			if err := store.Update(func(*Data) error { return nil }); err != nil {
				t.Fatal(err)
			}
			saved, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var document map[string]json.RawMessage
			if err := json.Unmarshal(saved, &document); err != nil {
				t.Fatal(err)
			}
			if got, err := json.Marshal(document["ip_access"]); err != nil || string(got) != tc.wantJSON {
				t.Fatalf("persisted policy = %s (%v), want %s", got, err, tc.wantJSON)
			}
		})
	}
}
