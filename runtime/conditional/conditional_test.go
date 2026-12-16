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

package conditional

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func newReq(t *testing.T, mut func(*http.Request)) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.test/secret", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer token")
	if mut != nil {
		mut(req)
	}
	return req
}

// store runs a 200 fetch that records etag and commits hash.
func store(t *testing.T, key, etag, hash string) {
	t.Helper()
	entries.Purge()
	_, s := Begin(t.Context(), key, "")
	if s.Prepare(newReq(t, nil), "store") {
		t.Fatal("Prepare must not send a validator before anything is stored")
	}
	s.Record(etag)
	s.Commit(hash)
}

func prepared(t *testing.T, key, hash, storeName string, mut func(*http.Request)) (*State, *http.Request, bool) {
	t.Helper()
	_, s := Begin(t.Context(), key, hash)
	req := newReq(t, mut)
	return s, req, s.Prepare(req, storeName)
}

func TestRoundTrip(t *testing.T) {
	store(t, "uid-1", `W/"v1"`, "hash")
	ctx, s := Begin(t.Context(), "uid-1", "hash")
	if From(ctx) != s {
		t.Fatal("From must return the State created by Begin")
	}
	req := newReq(t, nil)
	if !s.Prepare(req, "store") || req.Header.Get("If-None-Match") != `W/"v1"` {
		t.Fatalf("expected validator to be sent, got %q", req.Header.Get("If-None-Match"))
	}
	if s.Matched() {
		t.Fatal("Matched before NotModified")
	}
	s.NotModified()
	if !s.Matched() {
		t.Fatal("expected Matched after 304")
	}
}

func TestPrepareMismatch(t *testing.T) {
	cases := map[string]struct {
		key, hash, store string
		mut              func(*http.Request)
	}{
		"other key":       {key: "uid-2", hash: "hash", store: "store"},
		"other data hash": {key: "uid-1", hash: "other", store: "store"},
		"invalid target":  {key: "uid-1", hash: "", store: "store"},
		"other store":     {key: "uid-1", hash: "hash", store: "other"},
		"other url":       {key: "uid-1", hash: "hash", store: "store", mut: func(r *http.Request) { r.URL.Path = "/other" }},
		"other auth":      {key: "uid-1", hash: "hash", store: "store", mut: func(r *http.Request) { r.Header.Set("Authorization", "Bearer other") }},
		"extra header":    {key: "uid-1", hash: "hash", store: "store", mut: func(r *http.Request) { r.Header.Add("X-Extra", "1") }},
		"post":            {key: "uid-1", hash: "hash", store: "store", mut: func(r *http.Request) { r.Method = http.MethodPost }},
		"body":            {key: "uid-1", hash: "hash", store: "store", mut: func(r *http.Request) { r.Body = nopBody{} }},
		"if-none-match":   {key: "uid-1", hash: "hash", store: "store", mut: func(r *http.Request) { r.Header.Set("If-None-Match", `"x"`) }},
		"if-modified":     {key: "uid-1", hash: "hash", store: "store", mut: func(r *http.Request) { r.Header.Set("If-Modified-Since", "Mon, 02 Jan 2006 15:04:05 GMT") }},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			store(t, "uid-1", `"v1"`, "hash")
			s, _, ok := prepared(t, tc.key, tc.hash, tc.store, tc.mut)
			s.NotModified()
			if ok || s.Matched() {
				t.Fatalf("expected no conditional request, ok=%v matched=%v", ok, s.Matched())
			}
		})
	}
}

type nopBody struct{}

func (nopBody) Read([]byte) (int, error) { return 0, nil }
func (nopBody) Close() error             { return nil }

func TestHeaderEncodingIsUnambiguous(t *testing.T) {
	a := newReq(t, func(r *http.Request) { r.Header.Set("X-A", "b"); r.Header.Set("X-C", "d") })
	b := newReq(t, func(r *http.Request) { r.Header.Set("X-A", "bX-C"); r.Header.Set("X-C", "d") })
	if fingerprint(a, "s") == fingerprint(b, "s") {
		t.Fatal("distinct headers must have distinct fingerprints")
	}
	if fingerprint(a, "s") == fingerprint(a, "s ") {
		t.Fatal("distinct stores must have distinct fingerprints")
	}
}

func TestRecordValidation(t *testing.T) {
	valid := []string{`"a"`, `W/"a"`, `""`, `"a,b"`, `"` + strings.Repeat("a", maxETagSize-2) + `"`}
	invalid := []string{``, `a`, `W/a`, `"a`, `a"`, `"a"b"`, `"a b"`, "\"a\r\nX: y\"", `"a","b"`, `w/"a"`, `"é"`, `"` + strings.Repeat("a", maxETagSize-1) + `"`}
	for _, tag := range valid {
		store(t, "uid-1", tag, "hash")
		if _, _, ok := prepared(t, "uid-1", "hash", "store", nil); !ok {
			t.Errorf("valid tag %q was not stored", tag)
		}
	}
	for _, tag := range invalid {
		store(t, "uid-1", `"old"`, "hash")
		_, s := Begin(t.Context(), "uid-1", "hash")
		s.Prepare(newReq(t, nil), "store")
		s.Record(tag)
		s.Commit("hash")
		if _, _, ok := prepared(t, "uid-1", "hash", "store", nil); ok {
			t.Errorf("invalid tag %q must discard the stored validator", tag)
		}
	}
}

func TestCommitIsRequired(t *testing.T) {
	store(t, "uid-1", `"v1"`, "hash")
	_, s := Begin(t.Context(), "uid-1", "hash")
	s.Prepare(newReq(t, nil), "store")
	s.Record(`"v2"`) // apply failed: no Commit
	if _, req, ok := prepared(t, "uid-1", "hash", "store", nil); !ok || req.Header.Get("If-None-Match") != `"v1"` {
		t.Fatal("uncommitted tag must not replace the committed one")
	}
	s.Commit("")
	if _, req, _ := prepared(t, "uid-1", "hash", "store", nil); req.Header.Get("If-None-Match") != `"v1"` {
		t.Fatal("empty data hash must not commit")
	}
}

func TestNotModifiedWithoutHeader(t *testing.T) {
	_, s := Begin(t.Context(), "uid-1", "hash")
	s.NotModified()
	if s.Matched() {
		t.Fatal("NotModified before Prepare must not match")
	}
}

func TestNilSafe(t *testing.T) {
	var s *State
	if From(context.Background()) != nil {
		t.Fatal("From without Begin must be nil")
	}
	if _, s = Begin(context.Background(), "", "hash"); s != nil {
		t.Fatal("empty key must yield nil State")
	}
	if s.Prepare(newReq(t, nil), "store") || s.Matched() {
		t.Fatal("nil State must be inert")
	}
	s.Record(`"a"`)
	s.Commit("hash")
	s.NotModified()
}

func TestBounded(t *testing.T) {
	entries.Purge()
	for i := range 2 * maxEntries {
		_, s := Begin(t.Context(), fmt.Sprint("uid-", i), "")
		s.Prepare(newReq(t, nil), "store")
		s.Record(`"a"`)
		s.Commit("hash")
	}
	if n := entries.Len(); n != maxEntries {
		t.Fatalf("cache holds %d entries, want %d", n, maxEntries)
	}
}
