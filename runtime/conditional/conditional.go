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

// Package conditional lets webhook-style providers revalidate an unchanged
// remote response with If-None-Match. Only SHA256 digests and the validator are
// kept in a bounded in-memory LRU; response bodies and request headers never are.
package conditional

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"hash"
	"net/http"
	"sort"
	"strings"

	lru "github.com/hashicorp/golang-lru"
)

const (
	maxEntries  = 1024
	maxETagSize = 512
)

type ctxKey struct{}

// entry is what we remember for one ExternalSecret revision: the validator and
// the digests that must still match for the validator to be reusable.
type entry struct {
	etag     string
	dataHash string
	request  [sha256.Size]byte
}

var entries = func() *lru.Cache {
	c, err := lru.New(maxEntries)
	if err != nil {
		panic(err) // unreachable: maxEntries is a positive constant
	}
	return c
}()

// State tracks one conditional fetch within a single synchronous reconcile.
// It is not safe for concurrent use, but every method is safe on a nil receiver.
type State struct {
	key      [sha256.Size]byte
	dataHash string
	request  [sha256.Size]byte
	eligible bool
	sent     bool
	matched  bool
	etag     string
}

// Begin attaches a State to ctx. key identifies the ExternalSecret UID and synced
// spec version; currentDataHash is the hash of the data already applied, or empty
// if the target is invalid and must be fetched unconditionally.
func Begin(ctx context.Context, key string, currentDataHash string) (context.Context, *State) {
	if key == "" {
		return ctx, nil
	}
	s := &State{key: sha256.Sum256([]byte(key)), dataHash: currentDataHash}
	return context.WithValue(ctx, ctxKey{}, s), s
}

// From returns the State attached by Begin, or nil.
func From(ctx context.Context) *State {
	s, _ := ctx.Value(ctxKey{}).(*State)
	return s
}

// Prepare sets If-None-Match on req when a validator is stored for the same
// applied data, store and request. It reports whether the header was set.
func (s *State) Prepare(req *http.Request, store string) bool {
	if s == nil {
		return false
	}
	s.eligible, s.sent, s.matched, s.etag = false, false, false, ""
	if !eligible(req) {
		return false
	}
	s.eligible = true
	s.request = fingerprint(req, store)
	if s.dataHash == "" {
		return false
	}
	v, ok := entries.Get(s.key)
	if !ok {
		return false
	}
	e := v.(entry)
	if e.dataHash != s.dataHash || e.request != s.request {
		return false
	}
	if req.Header == nil {
		req.Header = http.Header{}
	}
	req.Header.Set("If-None-Match", e.etag)
	s.sent = true
	return true
}

// Record notes the ETag of a 200 response. A missing or invalid tag discards any
// stored validator. The tag only becomes usable after Commit.
func (s *State) Record(etag string) {
	if s == nil || !s.eligible {
		return
	}
	if !validETag(etag) {
		s.etag = ""
		entries.Remove(s.key)
		return
	}
	s.etag = etag
}

// Commit stores the recorded validator against the data hash that was applied
// successfully. It does nothing if no valid ETag was recorded.
func (s *State) Commit(dataHash string) {
	if s == nil || s.etag == "" || dataHash == "" {
		return
	}
	entries.Add(s.key, entry{etag: s.etag, dataHash: dataHash, request: s.request})
	s.etag = ""
}

// Matched reports whether the server confirmed the conditional request with 304.
func (s *State) Matched() bool {
	return s != nil && s.matched
}

// NotModified records a 304 response; it counts only if Prepare set the header.
func (s *State) NotModified() {
	if s != nil && s.sent {
		s.matched = true
	}
}

// eligible allows only body-less GETs that carry no validators of their own.
func eligible(req *http.Request) bool {
	if req == nil || (req.Method != "" && req.Method != http.MethodGet) {
		return false
	}
	if req.Body != nil && req.Body != http.NoBody {
		return false
	}
	return len(req.Header.Values("If-None-Match")) == 0 && len(req.Header.Values("If-Modified-Since")) == 0
}

// fingerprint is a SHA256 over an unambiguous (length-prefixed) encoding of the
// store, the rendered URL and every header including credentials.
func fingerprint(req *http.Request, store string) [sha256.Size]byte {
	h := sha256.New()
	put(h, store)
	put(h, req.URL.String())
	put(h, req.Host)
	names := make([]string, 0, len(req.Header))
	for name := range req.Header {
		names = append(names, name)
	}
	sort.Strings(names)
	putLen(h, len(names))
	for _, name := range names {
		put(h, name)
		putLen(h, len(req.Header[name]))
		for _, v := range req.Header[name] {
			put(h, v)
		}
	}
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return sum
}

func putLen(h hash.Hash, n int) {
	h.Write(binary.AppendUvarint(nil, uint64(n))) //nolint:errcheck // hash.Hash.Write never fails
}

func put(h hash.Hash, s string) {
	putLen(h, len(s))
	h.Write([]byte(s)) //nolint:errcheck // hash.Hash.Write never fails
}

// validETag accepts exactly one quoted strong or weak entity tag of at most
// maxETagSize bytes (RFC 9110 section 8.8.3).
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
