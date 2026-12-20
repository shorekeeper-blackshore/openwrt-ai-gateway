package secret

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

const (
	keyName     = "master.key"
	dbName      = "vault.db"
	defaultDays = 7
	maxDays     = 3650
	maxRecords  = 8192
	maxValue    = 8192
	maxKeyID    = 256
	maxSettings = 64 * 1024
	listLimit   = 256
	tokenPrefix = "[[AGW_SECRET:"
)

var (
	recordsBucket = []byte("records")
	metaBucket    = []byte("metadata")
	verifierKey   = []byte("vault-key-v1")
	settingsKey   = []byte("settings")
	errRecord     = errors.New("invalid vault record")
)

// Vault is a local, encrypted store of downstream-key-scoped secrets.
type Vault struct {
	db   *bolt.DB
	aead cipher.AEAD
	now  func() time.Time
}

// Settings holds the gateway policy; storage and maintenance operations do not
// depend on whether the gateway is currently applying that policy.
type Settings struct {
	Enabled    bool              `json:"enabled"`
	Days       int               `json:"days"`
	Modes      map[string]string `json:"modes"`
	Prompt     string            `json:"prompt,omitempty"`
	ToolGrants []ToolGrant       `json:"tool_grants,omitempty"`
}

// Entry is the redacted administrative view of a mapping.
type Entry struct {
	Token      string    `json:"token"`
	KeyID      string    `json:"key_id"`
	Mask       string    `json:"mask"`
	LastUsedAt time.Time `json:"last_used_at"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// Open creates or opens a vault in a dedicated private directory.
func Open(dir string) (*Vault, error) {
	if dir == "" {
		return nil, errors.New("vault directory is required")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("vault directory must be private")
	}
	directory, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer directory.Close()
	dbPath := filepath.Join(dir, dbName)
	if _, err = privateFileExists(dbPath); err != nil {
		return nil, err
	}
	key, err := loadMasterKey(dir, dbPath)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	// Persist the key's directory entry before opening or creating the database.
	if err = directory.Sync(); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	db, err := bolt.Open(dbPath, 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, err
	}
	v := &Vault{db: db, aead: aead, now: time.Now}
	err = db.Update(func(tx *bolt.Tx) error {
		meta, records := tx.Bucket(metaBucket), tx.Bucket(recordsBucket)
		if meta != nil && records != nil {
			if _, err := aead.Open(nil, nil, meta.Get(verifierKey), verifierKey); err != nil {
				return errors.New("vault master key does not match database")
			}
			return nil
		}
		if meta != nil || records != nil {
			return errors.New("incomplete vault database")
		}
		meta, err := tx.CreateBucket(metaBucket)
		if err != nil {
			return err
		}
		if _, err := tx.CreateBucket(recordsBucket); err != nil {
			return err
		}
		return meta.Put(verifierKey, aead.Seal(nil, nil, nil, verifierKey))
	})
	if err == nil {
		err = directory.Sync()
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return v, nil
}

func privateFileExists(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return false, errors.New("vault files must be private regular files")
	}
	return true, nil
}

func loadMasterKey(dir, dbPath string) ([]byte, error) {
	path := filepath.Join(dir, keyName)
	exists, err := privateFileExists(path)
	if err != nil {
		return nil, err
	}
	if !exists {
		dbExists, err := privateFileExists(dbPath)
		if err != nil {
			return nil, err
		}
		if dbExists {
			// Another opener may have installed the key before creating the DB.
			exists, err = privateFileExists(path)
			if err != nil {
				return nil, err
			}
			if !exists {
				return nil, errors.New("vault database exists without its master key")
			}
		} else if err = createMasterKey(dir, path); err != nil {
			return nil, err
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	key, err := io.ReadAll(io.LimitReader(f, 33))
	if err != nil || len(key) != 32 {
		clear(key)
		return nil, errors.New("invalid vault master key")
	}
	return key, nil
}

func createMasterKey(dir, path string) error {
	var key [32]byte
	defer clear(key[:])
	if _, err := rand.Read(key[:]); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".master-key-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(key[:]); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	// Publish the fully written key atomically without replacing an existing one.
	if err = os.Link(f.Name(), path); errors.Is(err, os.ErrExist) {
		_, err = privateFileExists(path)
	}
	return err
}

// Close closes the underlying database.
func (v *Vault) Close() error { return v.db.Close() }

func readSettings(tx *bolt.Tx) (Settings, error) {
	s := Settings{Days: defaultDays, Modes: map[string]string{}}
	if data := tx.Bucket(metaBucket).Get(settingsKey); data != nil {
		if err := json.Unmarshal(data, &s); err != nil || s.Days < 1 || s.Days > maxDays {
			return Settings{}, errors.New("invalid vault settings")
		}
	}
	return s, nil
}

// Settings returns a fresh copy of the persisted gateway policy.
func (v *Vault) Settings() (Settings, error) {
	var s Settings
	err := v.db.View(func(tx *bolt.Tx) error {
		var err error
		s, err = readSettings(tx)
		return err
	})
	return s, err
}

// SetSettings stores the policy and applies a retention change atomically.
func (v *Vault) SetSettings(s Settings) error {
	if s.Days == 0 {
		s.Days = defaultDays
	}
	if s.Days < 1 || s.Days > maxDays {
		return errors.New("vault retention out of range")
	}
	if s.Modes == nil {
		s.Modes = map[string]string{}
	}
	if len(s.Modes) > maxRecords {
		return errors.New("too many vault key overrides")
	}
	for id, mode := range s.Modes {
		if !validKeyID(id) || len(mode) > 32 {
			return errors.New("invalid vault key override")
		}
	}
	if !ValidPrompt(s.Prompt) {
		return errors.New("invalid vault prompt")
	}
	if err := ValidateToolGrants(s.ToolGrants); err != nil {
		return err
	}
	data, err := json.Marshal(s)
	if err != nil || len(data) > maxSettings {
		return errors.New("vault settings too large")
	}
	return v.db.Update(func(tx *bolt.Tx) error {
		old, err := readSettings(tx)
		if err != nil {
			return err
		}
		if old.Days != s.Days {
			// A longer policy must not revive already-expired mappings.
			if err := pruneRecords(tx.Bucket(recordsBucket), v.now(), min(old.Days, s.Days), nil); err != nil {
				return err
			}
		}
		return tx.Bucket(metaBucket).Put(settingsKey, data)
	})
}

func validKeyID(id string) bool {
	return len(id) > 0 && len(id) <= maxKeyID && !strings.ContainsRune(id, 0)
}

func newToken() string {
	var id [16]byte
	rand.Read(id[:]) // crypto/rand.Read never returns an error as of Go 1.24.
	id[6] = (id[6] & 0x0f) | 0x40
	id[8] = (id[8] & 0x3f) | 0x80
	return tokenPrefix + hex.EncodeToString(id[:4]) + "-" + hex.EncodeToString(id[4:6]) + "-" +
		hex.EncodeToString(id[6:8]) + "-" + hex.EncodeToString(id[8:10]) + "-" + hex.EncodeToString(id[10:]) + "]]"
}

func recordKey(id, token string) []byte { return []byte(id + "\x00" + token) }

func expiry(last time.Time, days int) time.Time {
	return last.Add(time.Duration(days) * 24 * time.Hour)
}

func recordTime(data []byte) (time.Time, error) {
	if len(data) < 8+28 || len(data) > 8+28+maxValue {
		return time.Time{}, errRecord
	}
	return time.Unix(0, int64(binary.BigEndian.Uint64(data[:8]))).UTC(), nil
}

func (v *Vault) seal(key, value []byte, now time.Time) []byte {
	header := binary.BigEndian.AppendUint64(nil, uint64(now.UnixNano()))
	return v.aead.Seal(header, nil, value, []byte(string(key)+string(header)))
}

func (v *Vault) unseal(key, data []byte) ([]byte, error) {
	value, err := v.aead.Open(nil, nil, data[8:], []byte(string(key)+string(data[:8])))
	if err != nil {
		return nil, errRecord
	}
	return value, nil
}

// Put creates a new opaque token for value under keyID.
func (v *Vault) Put(keyID, value string) (string, error) {
	if !validKeyID(keyID) || len(value) > maxValue {
		return "", errors.New("invalid vault key ID or value length")
	}
	var token string
	err := v.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(recordsBucket)
		now := v.now()
		// Keep the live record count in the bucket sequence, transactionally.
		if count := b.Sequence(); count >= maxRecords {
			s, err := readSettings(tx)
			if err != nil {
				return err
			}
			if err := pruneRecords(b, now, s.Days, nil); err != nil {
				return err
			}
			if b.Sequence() >= maxRecords {
				return errors.New("vault capacity reached")
			}
		}
		for {
			token = newToken()
			key := recordKey(keyID, token)
			if b.Get(key) == nil {
				if err := b.Put(key, v.seal(key, []byte(value), now)); err != nil {
					return err
				}
				return b.SetSequence(b.Sequence() + 1)
			}
		}
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

func (v *Vault) access(keyID, token string, touch bool) ([]byte, bool, error) {
	if !validKeyID(keyID) || len(token) != len(tokenPrefix)+36+2 {
		return nil, false, nil
	}
	var value []byte
	var found bool
	transact := v.db.View
	if touch {
		transact = v.db.Update
	}
	err := transact(func(tx *bolt.Tx) error {
		b := tx.Bucket(recordsBucket)
		key := recordKey(keyID, token)
		data := b.Get(key)
		if data == nil {
			return nil
		}
		last, err := recordTime(data)
		if err != nil {
			return err
		}
		s, err := readSettings(tx)
		if err != nil {
			return err
		}
		now := v.now()
		if !now.Before(expiry(last, s.Days)) {
			return nil
		}
		value, err = v.unseal(key, data)
		if err != nil {
			return err
		}
		found = true
		if touch && now.After(last) {
			return b.Put(key, v.seal(key, value, now))
		}
		return nil
	})
	if err != nil {
		clear(value)
		return nil, false, err
	}
	return value, found, nil
}

// Lookup retrieves a live mapping without renewing its expiry.
func (v *Vault) Lookup(keyID, token string) (string, bool, error) {
	value, found, err := v.access(keyID, token, false)
	defer clear(value)
	return string(value), found, err
}

// Touch renews a live mapping but does not revive an expired one.
func (v *Vault) Touch(keyID, token string) (bool, error) {
	value, found, err := v.access(keyID, token, true)
	clear(value)
	return found, err
}

func maskValue(value string) string {
	runes := []rune(value)
	if len(runes) < 5 {
		return strings.Repeat("*", len(runes))
	}
	return string(runes[:2]) + strings.Repeat("*", 7) + string(runes[len(runes)-2:])
}

// List returns at most listLimit live entries in token order, with masked values only.
func (v *Vault) List(keyID string) ([]Entry, error) {
	entries := make([]Entry, 0)
	if !validKeyID(keyID) {
		return entries, nil
	}
	err := v.db.View(func(tx *bolt.Tx) error {
		s, err := readSettings(tx)
		if err != nil {
			return err
		}
		now := v.now()
		prefix := recordKey(keyID, "")
		c := tx.Bucket(recordsBucket).Cursor()
		for k, data := c.Seek(prefix); bytes.HasPrefix(k, prefix) && len(entries) < listLimit; k, data = c.Next() {
			last, err := recordTime(data)
			if err != nil {
				return err
			}
			end := expiry(last, s.Days)
			if now.Before(end) {
				key := bytes.Clone(k)
				value, err := v.unseal(key, data)
				if err != nil {
					return err
				}
				entries = append(entries, Entry{string(k[len(prefix):]), keyID, maskValue(string(value)), last, end})
				clear(value)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return entries, nil
}

// Delete removes one mapping, or all mappings under keyID if token is empty.
func (v *Vault) Delete(keyID, token string) error {
	if !validKeyID(keyID) {
		return errors.New("invalid vault key ID")
	}
	if token != "" && len(token) != len(tokenPrefix)+36+2 {
		return nil
	}
	return v.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(recordsBucket)
		if token != "" {
			key := recordKey(keyID, token)
			if b.Get(key) == nil {
				return nil
			}
			return deleteRecords(b, [][]byte{key})
		}
		prefix := recordKey(keyID, "")
		c := b.Cursor()
		var keys [][]byte
		for k, _ := c.Seek(prefix); bytes.HasPrefix(k, prefix); k, _ = c.Next() {
			keys = append(keys, bytes.Clone(k))
		}
		return deleteRecords(b, keys)
	})
}

func deleteRecords(b *bolt.Bucket, keys [][]byte) error {
	if len(keys) == 0 {
		return nil
	}
	count := b.Sequence()
	if uint64(len(keys)) > count {
		return errors.New("invalid vault record count")
	}
	for _, key := range keys {
		if err := b.Delete(key); err != nil {
			return err
		}
	}
	return b.SetSequence(count - uint64(len(keys)))
}

func pruneRecords(b *bolt.Bucket, now time.Time, days int, activeKeys map[string]bool) error {
	var keys [][]byte
	if err := b.ForEach(func(key, data []byte) error {
		id, _, scoped := bytes.Cut(key, []byte{0})
		if !scoped || (activeKeys != nil && !activeKeys[string(id)]) {
			keys = append(keys, bytes.Clone(key))
			return nil
		}
		last, err := recordTime(data)
		if err != nil || !now.Before(expiry(last, days)) {
			keys = append(keys, bytes.Clone(key))
		}
		return nil
	}); err != nil {
		return err
	}
	return deleteRecords(b, keys)
}

// Prune removes expired mappings and mappings and overrides for inactive keys.
func (v *Vault) Prune(activeKeys map[string]bool) error {
	if activeKeys == nil {
		activeKeys = map[string]bool{}
	}
	return v.db.Update(func(tx *bolt.Tx) error {
		s, err := readSettings(tx)
		if err != nil {
			return err
		}
		if err := pruneRecords(tx.Bucket(recordsBucket), v.now(), s.Days, activeKeys); err != nil {
			return err
		}
		changed := false
		for id := range s.Modes {
			if !activeKeys[id] {
				delete(s.Modes, id)
				changed = true
			}
		}
		if !changed {
			return nil
		}
		data, err := json.Marshal(s)
		if err != nil {
			return err
		}
		return tx.Bucket(metaBucket).Put(settingsKey, data)
	})
}
