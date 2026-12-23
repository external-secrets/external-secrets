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
	"errors"
	"fmt"
	"hash"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	lru "github.com/hashicorp/golang-lru"
)

const (
	// maxETagSize bounds the validators we are willing to remember and replay.
	maxETagSize = 512
	// maxRedirects mirrors the net/http default redirect policy.
	maxRedirects = 10

	headerETag            = "ETag"
	headerIfNoneMatch     = "If-None-Match"
	headerIfModifiedSince = "If-Modified-Since"
)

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

// get returns the validator and the stored body. The body is shared with the
// cache and must not be modified; callers copy it before handing it out.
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
	return e.etag, e.body, true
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
// never shared across namespaces or credentials. Fields are hashed as raw bytes
// with length prefixes: invalid UTF-8 in two credentials must not collide.
// Only the digest is kept.
func responseKeyFor(namespace string, req *http.Request) responseKey {
	h := sha256.New()
	writeField(h, namespace)
	writeField(h, req.URL.String())
	writeField(h, req.Host)
	names := slices.Sorted(maps.Keys(req.Header))
	writeLen(h, len(names))
	for _, name := range names {
		writeField(h, name)
		writeLen(h, len(req.Header[name]))
		for _, value := range req.Header[name] {
			writeField(h, value)
		}
	}
	var key responseKey
	h.Sum(key[:0])
	return key
}

// writeField and writeLen ignore write errors: a hash.Hash never returns one.
func writeField(h hash.Hash, s string) {
	writeLen(h, len(s))
	_, _ = io.WriteString(h, s)
}

func writeLen(h hash.Hash, n int) {
	_, _ = fmt.Fprintf(h, "%d:", n)
}

// hasValidators reports whether the request already carries its own conditional headers.
func hasValidators(h http.Header) bool {
	return len(h.Values(headerIfNoneMatch)) > 0 || len(h.Values(headerIfModifiedSince)) > 0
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

// revalidation is the cache state of one eligible request.
type revalidation struct {
	key        responseKey
	etag       string
	snapshot   []byte
	redirected bool
}

// cacheable reports whether req may be revalidated: a cache is set and req is a
// body-less GET without validators or no-store of its own.
func (w *Webhook) cacheable(req *http.Request, bodyless bool) bool {
	return w.Cache != nil && bodyless && req.Method == http.MethodGet &&
		!hasValidators(req.Header) && !noStore(req.Header)
}

// revalidate adds the cached validator to req, if there is one, and returns the
// client to send req with.
func (w *Webhook) revalidate(req *http.Request) (*revalidation, *http.Client) {
	rv := &revalidation{key: responseKeyFor(w.Namespace, req)}
	if etag, snapshot, ok := w.Cache.get(rv.key); ok {
		rv.etag, rv.snapshot = etag, snapshot
		req.Header.Set(headerIfNoneMatch, etag)
	}
	return rv, noValidatorRedirects(w.HTTP, &rv.redirected)
}

// notModified answers a 304 with a copy of the cached body. The 304 is accepted
// only for a request that sent a cached validator and was not redirected.
func (w *Webhook) notModified(rv *revalidation, h http.Header) ([]byte, error) {
	if rv == nil || rv.etag == "" || rv.redirected {
		return nil, errors.New("unsupported HTTP 304 Not Modified: webhook request has no matching operator-managed ETag")
	}
	if got := h.Get(headerETag); got != "" && !sameETag(got, rv.etag) {
		w.Cache.remove(rv.key)
		return nil, errors.New("unsupported HTTP 304 Not Modified: response ETag does not match the revalidated one")
	}
	if noStore(h) {
		w.Cache.remove(rv.key)
	}
	if limit := maxResponseBodySize.Load(); int64(len(rv.snapshot)) > limit {
		return nil, fmt.Errorf("response body exceeds %d bytes", limit)
	}
	return bytes.Clone(rv.snapshot), nil
}

// remember stores a fresh response for revalidation, or drops the entry when
// the response cannot be revalidated.
func (w *Webhook) remember(rv *revalidation, resp *http.Response, body []byte) {
	if rv == nil {
		return
	}
	// A validator that came through a redirect describes the redirect target,
	// not the configured URL, so it must never be replayed against that URL.
	etag := resp.Header.Get(headerETag)
	if resp.StatusCode == http.StatusOK && !rv.redirected && validETag(etag) && !noStore(resp.Header) {
		w.Cache.put(rv.key, etag, body)
		return
	}
	w.Cache.remove(rv.key)
}

// forget drops the entry of a request whose resource no longer exists.
func (w *Webhook) forget(rv *revalidation) {
	if rv != nil {
		w.Cache.remove(rv.key)
	}
}

// noValidatorRedirects returns a client that follows redirects like base does,
// but drops conditional headers from redirected requests and reports through
// redirected that one happened.
func noValidatorRedirects(base *http.Client, redirected *bool) *http.Client {
	c := *base
	c.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		*redirected = true
		r.Header.Del(headerIfNoneMatch)
		r.Header.Del(headerIfModifiedSince)
		if base.CheckRedirect != nil {
			return base.CheckRedirect(r, via)
		}
		if len(via) >= maxRedirects {
			return fmt.Errorf("stopped after %d redirects", maxRedirects)
		}
		return nil
	}
	return &c
}
