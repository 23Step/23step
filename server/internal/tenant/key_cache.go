package tenant

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
	"time"
)

const (
	apiKeyCacheTTL        = 45 * time.Second
	apiKeyCacheMaxEntries = 4096
)

type cachedKeyEntry struct {
	principal Principal
	expiresAt time.Time
	cachedAt  time.Time
}

type apiKeyCache struct {
	mu      sync.RWMutex
	ttl     time.Duration
	entries map[string]cachedKeyEntry
}

func newAPIKeyCache() *apiKeyCache {
	return &apiKeyCache{
		ttl:     apiKeyCacheTTL,
		entries: make(map[string]cachedKeyEntry, 64),
	}
}

func keyHashHex(plaintext string) string {
	sum := sha256.Sum256([]byte(plaintext))
	return hex.EncodeToString(sum[:])
}

func clonePrincipal(p Principal) Principal {
	if p.Scopes != nil {
		cp := make(map[string]bool, len(p.Scopes))
		for k, v := range p.Scopes {
			cp[k] = v
		}
		p.Scopes = cp
	}
	return p
}

func (c *apiKeyCache) get(cacheKey string, now time.Time) (Principal, bool) {
	if c == nil || cacheKey == "" {
		return Principal{}, false
	}
	c.mu.RLock()
	entry, ok := c.entries[cacheKey]
	ttl := c.ttl
	c.mu.RUnlock()
	if !ok {
		return Principal{}, false
	}
	if ttl <= 0 {
		ttl = apiKeyCacheTTL
	}
	if now.Sub(entry.cachedAt) > ttl {
		c.mu.Lock()
		if cur, exists := c.entries[cacheKey]; exists && now.Sub(cur.cachedAt) > ttl {
			delete(c.entries, cacheKey)
		}
		c.mu.Unlock()
		return Principal{}, false
	}
	if !entry.expiresAt.IsZero() && now.After(entry.expiresAt) {
		c.mu.Lock()
		delete(c.entries, cacheKey)
		c.mu.Unlock()
		return Principal{}, false
	}
	return clonePrincipal(entry.principal), true
}

func (c *apiKeyCache) put(cacheKey string, p Principal, expiresAt, now time.Time) {
	if c == nil || cacheKey == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= apiKeyCacheMaxEntries {
		// Evict expired entries first; if still full, reset to keep memory bounded.
		ttl := c.ttl
		if ttl <= 0 {
			ttl = apiKeyCacheTTL
		}
		for k, v := range c.entries {
			if now.Sub(v.cachedAt) > ttl || (!v.expiresAt.IsZero() && now.After(v.expiresAt)) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= apiKeyCacheMaxEntries {
			c.entries = make(map[string]cachedKeyEntry, 64)
		}
	}
	c.entries[cacheKey] = cachedKeyEntry{
		principal: clonePrincipal(p),
		expiresAt: expiresAt,
		cachedAt:  now,
	}
}

func (c *apiKeyCache) invalidateByKeyID(keyID string) {
	if c == nil || keyID == "" {
		return
	}
	c.mu.Lock()
	for k, v := range c.entries {
		if v.principal.KeyID == keyID {
			delete(c.entries, k)
		}
	}
	c.mu.Unlock()
}

func (c *apiKeyCache) invalidateByOrg(orgID string) {
	if c == nil || orgID == "" {
		return
	}
	c.mu.Lock()
	for k, v := range c.entries {
		if v.principal.OrgID == orgID {
			delete(c.entries, k)
		}
	}
	c.mu.Unlock()
}

func (c *apiKeyCache) invalidateByOrgEmail(orgID, email string) {
	if c == nil || orgID == "" {
		return
	}
	clean := strings.ToLower(strings.TrimSpace(email))
	if clean == "" {
		c.invalidateByOrg(orgID)
		return
	}
	c.mu.Lock()
	for k, v := range c.entries {
		if v.principal.OrgID == orgID && strings.EqualFold(v.principal.Email, clean) {
			delete(c.entries, k)
		}
	}
	c.mu.Unlock()
}
