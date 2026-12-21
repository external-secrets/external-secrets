/*
Copyright © The ESO Authors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    https://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package webhook

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	lru "github.com/hashicorp/golang-lru"
)

// maxETagSize bounds the validators we are willing to remember and replay.
const maxETagSize = 512

// responseKey is the digest of everything besides the store that selects a response.
type responseKey [sha256.Size]byte

type responseEntry struct {
	expires time.Time
	etag    string
	body    []byte
	timer   *time.Timer
}

// ResponseCache is a bounded, expiring LRU of raw webhook responses that carry
// an ETag. It lets a body-less GET be revalidated with If-None-Match and be
// answered from memory on 304. One cache belongs to one store: it does not
// key on the store identity. A nil *ResponseCache is valid and caches nothing.
type ResponseCache struct {
	mu      sync.Mutex
	entries *lru.Cache
	ttl     time.Duration
}

// NewResponseCache returns a cache holding at most maxSize responses, each for
// at most ttl. It returns nil, which disables caching, when either is not positive.
func NewResponseCache(maxSize int, ttl time.Duration) *ResponseCache {
	if maxSize <= 0 || ttl <= 0 {
		return nil
	}
	entries, err := lru.NewWithEvict(maxSize, func(_, value any) {
		value.(*responseEntry).timer.Stop()
	})
	if err != nil {
		panic(err)
	}
	return &ResponseCache{entries: entries, ttl: ttl}
}

// get returns the validator and a private copy of the body stored under key.
func (c *ResponseCache) get(key responseKey) (string, []byte, bool) {
	if c == nil {
		return "", nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.entries.Get(key)
	if !ok {
		return "", nil, false
	}
	e := v.(*responseEntry)
	if !time.Now().Before(e.expires) {
		c.entries.Remove(key)
		return "", nil, false
	}
	return e.etag, bytes.Clone(e.body), true
}

// Close releases cached bodies and timers when the store is evicted, including for clients still in flight.
func (c *ResponseCache) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ttl = 0
	c.entries.Purge()
}

// put stores a private copy of body under key, replacing any previous entry,
// and schedules its removal after the TTL. The timer is stopped as soon as the
// entry leaves the cache, and a timer firing for a replaced entry removes nothing.
func (c *ResponseCache) put(key responseKey, etag string, body []byte) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ttl == 0 {
		return
	}
	if old, ok := c.entries.Peek(key); ok {
		old.(*responseEntry).timer.Stop()
	}
	e := &responseEntry{etag: etag, body: bytes.Clone(body), expires: time.Now().Add(c.ttl)}
	// The timer function blocks on c.mu until put returns, so e.timer is set by then.
	e.timer = time.AfterFunc(c.ttl, func() { c.expire(key, e) })
	c.entries.Add(key, e)
}

// expire drops e when its TTL elapsed, unless a newer entry replaced it meanwhile.
func (c *ResponseCache) expire(key responseKey, e *responseEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cur, ok := c.entries.Peek(key); ok && cur == e {
		c.entries.Remove(key)
	}
}

func (c *ResponseCache) remove(key responseKey) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries.Remove(key)
}

// responseKeyFor digests the namespace and the complete request, including the
// rendered URL, host and every header (credentials included), so a response is
// never shared across namespaces or credentials. Only the digest is kept.
func responseKeyFor(namespace string, req *http.Request) (responseKey, error) {
	id, err := json.Marshal(struct {
		Namespace string
		URL       string
		Host      string
		Header    http.Header
	}{namespace, req.URL.String(), req.Host, req.Header})
	if err != nil {
		return responseKey{}, fmt.Errorf("failed to encode request identity: %w", err)
	}
	return sha256.Sum256(id), nil
}

// hasValidators reports whether the request already carries its own conditional headers.
func hasValidators(h http.Header) bool {
	return len(h.Values("If-None-Match")) > 0 || len(h.Values("If-Modified-Since")) > 0
}

// noStore reports whether the response forbids storing it.
func noStore(h http.Header) bool {
	for _, v := range h.Values("Cache-Control") {
		for directive := range strings.SplitSeq(v, ",") {
			name, _, _ := strings.Cut(strings.TrimSpace(directive), "=")
			if strings.EqualFold(name, "no-store") {
				return true
			}
		}
	}
	return false
}

// validETag accepts exactly one quoted strong or weak entity tag of at most
// maxETagSize bytes (RFC 9110 section 8.8.3). The wildcard is not a valid tag.
func validETag(tag string) bool {
	if len(tag) > maxETagSize {
		return false
	}
	opaque := strings.TrimPrefix(tag, "W/")
	if len(opaque) < 2 || opaque[0] != '"' || opaque[len(opaque)-1] != '"' {
		return false
	}
	for i := 1; i < len(opaque)-1; i++ {
		if c := opaque[i]; c == '"' || c <= 0x20 || c >= 0x7F {
			return false
		}
	}
	return true
}

// sameETag is the weak comparison of RFC 9110 section 8.8.3.2, the one
// If-None-Match uses.
func sameETag(a, b string) bool {
	return strings.TrimPrefix(a, "W/") == strings.TrimPrefix(b, "W/")
}
