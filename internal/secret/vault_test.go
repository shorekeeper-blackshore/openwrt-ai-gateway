package secret

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

const fixture = "vault-test-plaintext-fixture-5a992197"

func testVault(t *testing.T) (*Vault, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "vault")
	v, err := Open(dir)
	must(t, err)
	t.Cleanup(func() { _ = v.Close() })
	return v, dir
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func putFixture(t *testing.T, v *Vault, key string) string {
	t.Helper()
	token, err := v.Put(key, fixture)
	must(t, err)
	return token
}

func checkLookup(t *testing.T, v *Vault, key, token string, want bool) {
	t.Helper()
	value, ok, err := v.Lookup(key, token)
	if err != nil || ok != want || (ok && value != fixture) || (!ok && value != "") {
		t.Fatalf("Lookup found %v, want %v; err=%v", ok, want, err)
	}
}

func TestVaultRestartScopeAndPrivacy(t *testing.T) {
	v, dir := testVault(t)
	s, err := v.Settings()
	must(t, err)
	if s.Enabled || s.Days != 7 || len(s.Modes) != 0 {
		t.Fatalf("unexpected defaults: %+v", s)
	}
	must(t, v.SetSettings(Settings{Enabled: true, Days: 3, Modes: map[string]string{"a": "off"}}))
	token := putFixture(t, v, "a")
	id, prefix := strings.CutPrefix(token, tokenPrefix)
	id, suffix := strings.CutSuffix(id, "]]")
	if !prefix || !suffix || !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(id) {
		t.Fatal("token is not a UUIDv4 placeholder")
	}
	checkLookup(t, v, "ab", token, false)
	if ok, err := v.Touch("ab", token); ok || err != nil {
		t.Fatalf("cross-key touch: %v, %v", ok, err)
	}
	must(t, v.Delete("ab", token))
	must(t, v.Close())
	for path, want := range map[string]os.FileMode{dir: 0700, filepath.Join(dir, keyName): 0600, filepath.Join(dir, dbName): 0600} {
		info, err := os.Stat(path)
		must(t, err)
		if got := info.Mode().Perm(); got != want {
			t.Errorf("permissions: got %o, want %o", got, want)
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, dbName))
	must(t, err)
	if bytes.Contains(raw, []byte(fixture)) {
		t.Fatal("database contained plaintext")
	}
	reopened, err := Open(dir)
	must(t, err)
	defer reopened.Close()
	checkLookup(t, reopened, "a", token, true)
	s, err = reopened.Settings()
	must(t, err)
	if !s.Enabled || s.Days != 3 || s.Modes["a"] != "off" {
		t.Fatalf("settings did not persist: %+v", s)
	}
	list, err := reopened.List("a")
	must(t, err)
	if len(list) != 1 || list[0].Token != token || list[0].Mask == "" || list[0].Mask == fixture || list[0].KeyID != "a" {
		t.Fatal("unexpected entry")
	}
	encoded, err := json.Marshal(list[0])
	must(t, err)
	var fields map[string]json.RawMessage
	must(t, json.Unmarshal(encoded, &fields))
	if len(fields) != 5 || bytes.Contains(encoded, []byte(fixture)) {
		t.Fatal("entry JSON must expose only redacted metadata")
	}
	for _, name := range []string{"token", "key_id", "mask", "last_used_at", "expires_at"} {
		if _, ok := fields[name]; !ok {
			t.Errorf("entry JSON missing %s", name)
		}
	}
}

func TestVaultRollingRetention(t *testing.T) {
	v, _ := testVault(t)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := start
	v.now = func() time.Time { return now }
	untouched := putFixture(t, v, "a")
	renewed := putFixture(t, v, "a")
	now = start.Add(6 * 24 * time.Hour)
	checkLookup(t, v, "a", untouched, true)
	if ok, err := v.Touch("a", renewed); !ok || err != nil {
		t.Fatalf("touch: %v, %v", ok, err)
	}
	now = start.Add(7 * 24 * time.Hour)
	checkLookup(t, v, "a", untouched, false)
	checkLookup(t, v, "a", renewed, true)
	if ok, err := v.Touch("a", untouched); ok || err != nil {
		t.Fatalf("expired touch: %v, %v", ok, err)
	}
	entries, err := v.List("a")
	must(t, err)
	if len(entries) != 1 || !entries[0].LastUsedAt.Equal(start.Add(6*24*time.Hour)) || !entries[0].ExpiresAt.Equal(start.Add(13*24*time.Hour)) {
		t.Fatal("unexpected renewal metadata")
	}
	must(t, v.SetSettings(Settings{Days: 1}))
	checkLookup(t, v, "a", renewed, false)
	must(t, v.SetSettings(Settings{Days: 14}))
	checkLookup(t, v, "a", renewed, false)
}

func TestVaultDeleteAndPrune(t *testing.T) {
	v, _ := testVault(t)
	now := time.Now()
	v.now = func() time.Time { return now }
	must(t, v.SetSettings(Settings{Modes: map[string]string{"a": "off", "orphan": "on"}}))
	expired := putFixture(t, v, "ab")
	now = now.Add(8 * 24 * time.Hour)
	other := putFixture(t, v, "ab")
	orphan := putFixture(t, v, "orphan")
	one, two, three := putFixture(t, v, "a"), putFixture(t, v, "a"), putFixture(t, v, "a")
	must(t, v.Delete("a", one))
	checkLookup(t, v, "a", one, false)
	checkLookup(t, v, "a", two, true)
	must(t, v.Delete("a", ""))
	checkLookup(t, v, "a", two, false)
	checkLookup(t, v, "a", three, false)
	must(t, v.Prune(map[string]bool{"a": true, "ab": true}))
	checkLookup(t, v, "orphan", orphan, false)
	checkLookup(t, v, "ab", other, true)
	must(t, v.db.View(func(tx *bolt.Tx) error {
		if tx.Bucket(recordsBucket).Get(recordKey("ab", expired)) != nil {
			t.Error("expired record was not removed")
		}
		return nil
	}))
	s, err := v.Settings()
	must(t, err)
	if len(s.Modes) != 1 || s.Modes["a"] != "off" {
		t.Fatalf("unexpected overrides after prune: %+v", s)
	}
}

func TestVaultRejectsMissingAndWrongMasterKey(t *testing.T) {
	v, dir := testVault(t)
	token := putFixture(t, v, "a")
	must(t, v.Close())
	path := filepath.Join(dir, keyName)
	key, err := os.ReadFile(path)
	must(t, err)
	must(t, os.Remove(path))
	if reopened, err := Open(dir); err == nil {
		reopened.Close()
		t.Fatal("vault opened without its master key")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("missing master key was recreated")
	}
	wrong := bytes.Clone(key)
	wrong[0] ^= 1
	must(t, os.WriteFile(path, wrong, 0600))
	if reopened, err := Open(dir); err == nil {
		reopened.Close()
		t.Fatal("vault opened with a mismatched master key")
	}
	must(t, os.WriteFile(path, key, 0600))
	reopened, err := Open(dir)
	must(t, err)
	defer reopened.Close()
	checkLookup(t, reopened, "a", token, true)
}

func TestVaultStorageAndListCaps(t *testing.T) {
	v, _ := testVault(t)
	if _, err := v.Put("a", strings.Repeat("x", maxValue+1)); err == nil {
		t.Fatal("oversized value accepted")
	}
	now := time.Now()
	v.now = func() time.Time { return now }
	for i := 0; i < listLimit+2; i++ {
		putFixture(t, v, "a")
	}
	entries, err := v.List("a")
	must(t, err)
	if len(entries) != listLimit {
		t.Fatalf("list returned %d entries", len(entries))
	}
	// Simulate the count at capacity without writing thousands of records.
	must(t, v.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(recordsBucket).SetSequence(maxRecords)
	}))
	if _, err := v.Put("a", fixture); err == nil {
		t.Fatal("capacity limit not enforced")
	}
	now = now.Add(8 * 24 * time.Hour)
	putFixture(t, v, "a")
	entries, err = v.List("a")
	must(t, err)
	if len(entries) != 1 {
		t.Fatal("expired records did not free capacity")
	}
}

func TestVaultRejectsTamperedCiphertext(t *testing.T) {
	v, _ := testVault(t)
	token := putFixture(t, v, "a")
	must(t, v.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(recordsBucket)
		key := recordKey("a", token)
		data := bytes.Clone(b.Get(key))
		data[len(data)-1] ^= 1
		return b.Put(key, data)
	}))
	if value, found, err := v.Lookup("a", token); value != "" || found || err == nil {
		t.Fatal("tampered record was not rejected")
	}
}
