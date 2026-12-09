package protocol

import (
	"container/list"
	"sync"
	"time"
)

// SignatureCache keeps Gemini thought signatures needed to replay tool calls
// after translating responses into another protocol. Entries are bounded and expire.
type SignatureCache struct {
	mu       sync.Mutex
	capacity int
	ttl      time.Duration
	items    map[signatureKey]*list.Element
	lru      *list.List
}

type signatureKey struct{ scope, callID string }
type signatureEntry struct {
	key     signatureKey
	value   string
	expires time.Time
}

// NewSignatureCache creates a cache with a maximum number of entries and TTL.
// Invalid limits are replaced with conservative defaults.
func NewSignatureCache(capacity int, ttl time.Duration) *SignatureCache {
	if capacity <= 0 {
		capacity = 4096
	}
	if ttl <= 0 {
		ttl = 30 * time.Minute
	}
	return &SignatureCache{capacity: capacity, ttl: ttl, items: make(map[signatureKey]*list.Element), lru: list.New()}
}

// Put associates a signature with a visible tool-call ID in one isolation scope.
func (c *SignatureCache) Put(scope, callID, signature string) {
	if c == nil || scope == "" || callID == "" || signature == "" || len(signature) > 16<<10 || len(callID) > 256 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	k := signatureKey{scope, callID}
	if el := c.items[k]; el != nil {
		entry := el.Value.(*signatureEntry)
		entry.value, entry.expires = signature, time.Now().Add(c.ttl)
		c.lru.MoveToFront(el)
		return
	}
	el := c.lru.PushFront(&signatureEntry{key: k, value: signature, expires: time.Now().Add(c.ttl)})
	c.items[k] = el
	for c.lru.Len() > c.capacity {
		c.remove(c.lru.Back())
	}
}

// Get returns a cached signature, removing it if expired.
func (c *SignatureCache) Get(scope, callID string) string {
	if c == nil || scope == "" || callID == "" {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	el := c.items[signatureKey{scope, callID}]
	if el == nil {
		return ""
	}
	entry := el.Value.(*signatureEntry)
	if time.Now().After(entry.expires) {
		c.remove(el)
		return ""
	}
	c.lru.MoveToFront(el)
	return entry.value
}

func (c *SignatureCache) remove(el *list.Element) {
	if el == nil {
		return
	}
	delete(c.items, el.Value.(*signatureEntry).key)
	c.lru.Remove(el)
}
