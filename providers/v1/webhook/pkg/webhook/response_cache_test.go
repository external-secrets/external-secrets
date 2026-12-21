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
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
)

const (
	testETag = `"v1"`
	testBody = "body"
	testTTL  = time.Hour
)

// backend is a webhook endpoint with a mutable resource that honors If-None-Match.
type backend struct {
	mu     sync.Mutex
	etag   string
	body   string
	status int
	header http.Header
	log    []string
}

func newBackend(etag, body string) *backend {
	return &backend{etag: etag, body: body, header: http.Header{}}
}

func (b *backend) update(f func(*backend)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	f(b)
}

func (b *backend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.log = append(b.log, r.Method+" "+r.URL.Path+" INM="+r.Header.Get("If-None-Match"))
	if b.etag != "" {
		w.Header().Set("ETag", b.etag)
	}
	maps.Copy(w.Header(), b.header)
	switch {
	case b.status != 0:
		w.WriteHeader(b.status)
	case b.etag != "" && r.Header.Get("If-None-Match") == b.etag:
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write([]byte(b.body))
}

func (b *backend) requests() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.log...)
}

func startServer(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	return server
}

func newCachedWebhook(server *httptest.Server) *Webhook {
	return &Webhook{HTTP: server.Client(), Cache: NewResponseCache(16, testTTL)}
}

func get(wh *Webhook, spec *Spec, url string) ([]byte, error) {
	return wh.executeRequest(context.Background(), spec, nil, url, http.MethodGet, nil)
}

func mustGet(t *testing.T, wh *Webhook, spec *Spec, url string) string {
	t.Helper()
	body, err := get(wh, spec, url)
	if err != nil {
		t.Fatalf("executeRequest() error = %v", err)
	}
	return string(body)
}

func wantRequests(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("requests = %q, want %q", got, want)
	}
}

func wantUnsupported304(t *testing.T, err error) {
	t.Helper()
	if err == nil || errors.Is(err, esv1.NotModifiedErr) || !strings.Contains(err.Error(), "unsupported HTTP 304") {
		t.Fatalf("error = %v, want unsupported HTTP 304", err)
	}
}

func TestExecuteRequestRevalidatesWithETag(t *testing.T) {
	for _, etag := range []string{testETag, `W/"v1"`} {
		t.Run(etag, func(t *testing.T) {
			b := newBackend(etag, testBody)
			server := startServer(t, b)
			wh := newCachedWebhook(server)

			for range 3 {
				if got := mustGet(t, wh, &Spec{}, server.URL); got != testBody {
					t.Fatalf("body = %q, want %q", got, testBody)
				}
			}
			wantRequests(t, b.requests(), "GET / INM=", "GET / INM="+etag, "GET / INM="+etag)
		})
	}
}

func TestExecuteRequestServesRotatedResponse(t *testing.T) {
	b := newBackend(testETag, "old")
	server := startServer(t, b)
	wh := newCachedWebhook(server)
	mustGet(t, wh, &Spec{}, server.URL)

	b.update(func(b *backend) { b.etag, b.body = `"v2"`, "new" })
	for range 2 {
		if got := mustGet(t, wh, &Spec{}, server.URL); got != "new" {
			t.Fatalf("body after rotation = %q, want new", got)
		}
	}
	wantRequests(t, b.requests(), "GET / INM=", "GET / INM="+testETag, `GET / INM="v2"`)
}

func TestExecuteRequestDoesNotShareResponses(t *testing.T) {
	tests := map[string]func(*Webhook, *Spec, *string){
		"namespace":     func(w *Webhook, _ *Spec, _ *string) { w.Namespace = "other" },
		"auth header":   func(_ *Webhook, s *Spec, _ *string) { s.Headers["Authorization"] = "Bearer b" },
		"custom header": func(_ *Webhook, s *Spec, _ *string) { s.Headers["X-Tenant"] = "b" },
		"query":         func(_ *Webhook, _ *Spec, u *string) { *u += "?k=other" },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			b := newBackend(testETag, testBody)
			server := startServer(t, b)
			wh := newCachedWebhook(server)
			spec := &Spec{Headers: map[string]string{"Authorization": "Bearer a", "X-Tenant": "a"}}
			url := server.URL
			mustGet(t, wh, spec, url)

			change(wh, spec, &url)
			mustGet(t, wh, spec, url)
			wantRequests(t, b.requests(), "GET / INM=", "GET / INM=")
		})
	}
}

func TestResponseKeyPreservesHeaderBytes(t *testing.T) {
	keyFor := func(auth string) responseKey {
		req := httptest.NewRequest(http.MethodGet, "http://webhook.example/secret", http.NoBody)
		req.Header.Set("Authorization", auth)
		return responseKeyFor("ns", req)
	}
	if keyFor("Bearer \x80") == keyFor("Bearer \x81") {
		t.Fatal("credentials that differ only in invalid UTF-8 bytes share a cache key")
	}
}

func TestExecuteRequestBypassesCache(t *testing.T) {
	t.Run("no cache", func(t *testing.T) {
		b := newBackend(testETag, testBody)
		server := startServer(t, b)
		wh := &Webhook{HTTP: server.Client()}
		mustGet(t, wh, &Spec{}, server.URL)
		mustGet(t, wh, &Spec{}, server.URL)
		wantRequests(t, b.requests(), "GET / INM=", "GET / INM=")
	})

	t.Run("non-GET", func(t *testing.T) {
		b := newBackend(testETag, testBody)
		server := startServer(t, b)
		wh := newCachedWebhook(server)
		mustGet(t, wh, &Spec{}, server.URL)
		if _, err := wh.executeRequest(context.Background(), &Spec{}, nil, server.URL, http.MethodPost, nil); err != nil {
			t.Fatalf("POST error = %v", err)
		}
		wantRequests(t, b.requests(), "GET / INM=", "POST / INM=")
	})

	t.Run("GET with body", func(t *testing.T) {
		b := newBackend(testETag, testBody)
		server := startServer(t, b)
		wh := newCachedWebhook(server)
		for range 2 {
			if _, err := wh.executeRequest(context.Background(), &Spec{}, []byte("payload"), server.URL, http.MethodGet, nil); err != nil {
				t.Fatalf("GET error = %v", err)
			}
		}
		wantRequests(t, b.requests(), "GET / INM=", "GET / INM=")
	})

	t.Run("manual conditional header", func(t *testing.T) {
		b := newBackend(testETag, testBody)
		server := startServer(t, b)
		wh := newCachedWebhook(server)
		mustGet(t, wh, &Spec{}, server.URL)
		spec := &Spec{Headers: map[string]string{"If-None-Match": testETag}}
		_, err := get(wh, spec, server.URL)
		wantRequests(t, b.requests(), "GET / INM=", "GET / INM="+testETag)
		wantUnsupported304(t, err)
	})
}

func TestExecuteRequestDoesNotCacheIneligibleResponses(t *testing.T) {
	tests := map[string]func(*backend){
		"no etag":        func(b *backend) { b.etag = "" },
		"wildcard etag":  func(b *backend) { b.etag = "*" },
		"unquoted etag":  func(b *backend) { b.etag = "v1" },
		"oversized etag": func(b *backend) { b.etag = `"` + strings.Repeat("a", maxETagSize) + `"` },
		"no-store":       func(b *backend) { b.header.Set("Cache-Control", "max-age=0, No-Store") },
		"not a 200":      func(b *backend) { b.status = http.StatusAccepted },
	}
	for name, setup := range tests {
		t.Run(name, func(t *testing.T) {
			b := newBackend(testETag, testBody)
			b.update(setup)
			server := startServer(t, b)
			wh := newCachedWebhook(server)
			for range 2 {
				mustGet(t, wh, &Spec{}, server.URL)
			}
			wantRequests(t, b.requests(), "GET / INM=", "GET / INM=")
		})
	}
}

func TestExecuteRequestForgetsEntryWhenResponseStopsQualifying(t *testing.T) {
	tests := map[string]func(*backend){
		"etag dropped": func(b *backend) { b.etag = "" },
		"invalid etag": func(b *backend) { b.etag = "*" },
		"no-store":     func(b *backend) { b.etag = `"v2"`; b.header.Set("Cache-Control", "no-store") },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			b := newBackend(testETag, testBody)
			server := startServer(t, b)
			wh := newCachedWebhook(server)
			mustGet(t, wh, &Spec{}, server.URL)

			b.update(change)
			mustGet(t, wh, &Spec{}, server.URL)
			mustGet(t, wh, &Spec{}, server.URL)
			wantRequests(t, b.requests(), "GET / INM=", "GET / INM="+testETag, "GET / INM=")
		})
	}
}

func TestExecuteRequestNeverServesStaleOnErrors(t *testing.T) {
	b := newBackend(testETag, testBody)
	server := startServer(t, b)
	wh := newCachedWebhook(server)
	mustGet(t, wh, &Spec{}, server.URL)

	b.update(func(b *backend) { b.status = http.StatusInternalServerError })
	if body, err := get(wh, &Spec{}, server.URL); err == nil || body != nil {
		t.Fatalf("500 = %q, %v; want an error and no body", body, err)
	}

	server.Close()
	if body, err := get(wh, &Spec{}, server.URL); err == nil || body != nil {
		t.Fatalf("transport failure = %q, %v; want an error and no body", body, err)
	}
}

func TestExecuteRequestEvictsOnNotFound(t *testing.T) {
	b := newBackend(testETag, testBody)
	server := startServer(t, b)
	wh := newCachedWebhook(server)
	mustGet(t, wh, &Spec{}, server.URL)

	b.update(func(b *backend) { b.status = http.StatusNotFound })
	if _, err := get(wh, &Spec{}, server.URL); !errors.As(err, &esv1.NoSecretError{}) {
		t.Fatalf("error = %v, want NoSecretError", err)
	}
	b.update(func(b *backend) { b.status = 0 })
	mustGet(t, wh, &Spec{}, server.URL)
	wantRequests(t, b.requests(), "GET / INM=", "GET / INM="+testETag, "GET / INM=")
}

func TestExecuteRequestRejectsUnexpected304(t *testing.T) {
	notModified := func(b *backend) { b.status = http.StatusNotModified }

	t.Run("nothing was revalidated", func(t *testing.T) {
		b := newBackend("", testBody)
		b.update(notModified)
		server := startServer(t, b)
		_, err := get(newCachedWebhook(server), &Spec{}, server.URL)
		wantUnsupported304(t, err)
	})

	t.Run("mismatching etag", func(t *testing.T) {
		b := newBackend(testETag, testBody)
		server := startServer(t, b)
		wh := newCachedWebhook(server)
		mustGet(t, wh, &Spec{}, server.URL)

		b.update(func(b *backend) { notModified(b); b.etag = `"other"` })
		_, err := get(wh, &Spec{}, server.URL)
		wantUnsupported304(t, err)

		// The suspicious entry is gone, so the next request is unconditional.
		_, err = get(wh, &Spec{}, server.URL)
		wantUnsupported304(t, err)
		wantRequests(t, b.requests(), "GET / INM=", "GET / INM="+testETag, "GET / INM=")
	})

	t.Run("weakly matching etag is accepted", func(t *testing.T) {
		b := newBackend(testETag, testBody)
		server := startServer(t, b)
		wh := newCachedWebhook(server)
		mustGet(t, wh, &Spec{}, server.URL)

		b.update(func(b *backend) { notModified(b); b.etag = "W/" + testETag })
		if got := mustGet(t, wh, &Spec{}, server.URL); got != testBody {
			t.Fatalf("body = %q, want %q", got, testBody)
		}
	})
}

// redirector serves /start, which either answers 200 with an ETag or redirects
// to /final, and logs every request. /final answers with final.
type redirector struct {
	backend
	redirect atomic.Bool
	final    http.HandlerFunc
}

func (r *redirector) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	switch req.URL.Path {
	case "/final":
		r.record(req)
		r.final(w, req)
	case "/start":
		r.record(req)
		if r.redirect.Load() {
			http.Redirect(w, req, "/final", http.StatusFound)
			return
		}
		w.Header().Set("ETag", testETag)
		_, _ = w.Write([]byte(testBody))
	}
}

func (r *redirector) record(req *http.Request) {
	r.update(func(b *backend) {
		b.log = append(b.log, req.Method+" "+req.URL.Path+" INM="+req.Header.Get("If-None-Match"))
	})
}

func TestExecuteRequestHandlesRedirects(t *testing.T) {
	t.Run("redirected response is never cached", func(t *testing.T) {
		r := &redirector{final: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("ETag", testETag)
			_, _ = w.Write([]byte(testBody))
		}}
		r.redirect.Store(true)
		server := startServer(t, r)
		wh := newCachedWebhook(server)

		mustGet(t, wh, &Spec{}, server.URL+"/start")
		mustGet(t, wh, &Spec{}, server.URL+"/start")
		wantRequests(t, r.requests(),
			"GET /start INM=", "GET /final INM=",
			"GET /start INM=", "GET /final INM=")
	})

	t.Run("validator is not forwarded and the redirect drops the entry", func(t *testing.T) {
		r := &redirector{final: func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("moved")) }}
		server := startServer(t, r)
		wh := newCachedWebhook(server)
		mustGet(t, wh, &Spec{}, server.URL+"/start")

		r.redirect.Store(true)
		if got := mustGet(t, wh, &Spec{}, server.URL+"/start"); got != "moved" {
			t.Fatalf("body = %q, want the redirect target", got)
		}
		mustGet(t, wh, &Spec{}, server.URL+"/start")
		wantRequests(t, r.requests(),
			"GET /start INM=",
			"GET /start INM="+testETag, "GET /final INM=",
			"GET /start INM=", "GET /final INM=")
	})

	t.Run("304 behind a redirect is unsupported", func(t *testing.T) {
		r := &redirector{final: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotModified) }}
		server := startServer(t, r)
		wh := newCachedWebhook(server)
		mustGet(t, wh, &Spec{}, server.URL+"/start")

		r.redirect.Store(true)
		_, err := get(wh, &Spec{}, server.URL+"/start")
		wantUnsupported304(t, err)
	})
}

func TestExecuteRequestReturnsPrivateCopies(t *testing.T) {
	server := startServer(t, newBackend(testETag, testBody))
	wh := newCachedWebhook(server)

	first, err := get(wh, &Spec{}, server.URL)
	if err != nil {
		t.Fatalf("first fetch error = %v", err)
	}
	copy(first, "XXXX")

	second, err := get(wh, &Spec{}, server.URL)
	if err != nil || string(second) != testBody {
		t.Fatalf("revalidated body = %q, %v; want %q", second, err, testBody)
	}
	copy(second, "YYYY")

	if third := mustGet(t, wh, &Spec{}, server.URL); third != testBody {
		t.Fatalf("body after caller mutation = %q, want %q", third, testBody)
	}
}

func TestExecuteRequestEnforcesBodyLimitOnCachedResponse(t *testing.T) {
	restoreResponseBodySize(t)
	server := startServer(t, newBackend(testETag, testBody))
	wh := newCachedWebhook(server)
	mustGet(t, wh, &Spec{}, server.URL)

	if err := setMaxResponseBodySize(int64(len(testBody) - 1)); err != nil {
		t.Fatalf("setMaxResponseBodySize() error = %v", err)
	}
	if _, err := get(wh, &Spec{}, server.URL); err == nil || !strings.Contains(err.Error(), "response body exceeds") {
		t.Fatalf("error = %v, want response size error", err)
	}
}

func TestResponseCacheClose(t *testing.T) {
	c := NewResponseCache(1, testTTL)
	key := responseKey{1}
	c.put(key, testETag, []byte(testBody))
	c.Close()
	if _, _, ok := c.get(key); ok {
		t.Fatal("evicted store retained a cached response")
	}
	c.put(key, testETag, []byte(testBody))
	if _, _, ok := c.get(key); ok {
		t.Fatal("in-flight client repopulated an evicted store")
	}
}

func TestRevalidationNoStore(t *testing.T) {
	b := newBackend(testETag, testBody)
	server := startServer(t, b)
	wh := newCachedWebhook(server)
	mustGet(t, wh, &Spec{}, server.URL)
	b.update(func(b *backend) { b.header.Set("Cache-Control", "no-store") })
	mustGet(t, wh, &Spec{}, server.URL)
	mustGet(t, wh, &Spec{}, server.URL)
	wantRequests(t, b.requests(), "GET / INM=", "GET / INM="+testETag, "GET / INM=")
}

func TestResponseCacheExpiresIdleEntries(t *testing.T) {
	c := NewResponseCache(4, 20*time.Millisecond)
	key := responseKey{1}
	c.put(key, testETag, []byte(testBody))

	deadline := time.Now().Add(5 * time.Second)
	for {
		c.mu.Lock()
		n := c.entries.Len()
		c.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("entry was not expired without any cache access")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, _, ok := c.get(key); ok {
		t.Fatal("expired entry is still served")
	}
}

func TestResponseCacheEvictionStopsTimer(t *testing.T) {
	c := NewResponseCache(1, testTTL)
	first, second := responseKey{1}, responseKey{2}
	c.put(first, testETag, []byte("a"))
	v, _ := c.entries.Peek(first)
	evicted := v.(*responseEntry)

	c.put(second, testETag, []byte("b"))
	if _, _, ok := c.get(first); ok {
		t.Fatal("least recently used entry survived eviction")
	}
	if evicted.timer.Stop() {
		t.Fatal("eviction left the expiry timer running")
	}

	v, _ = c.entries.Peek(second)
	removed := v.(*responseEntry)
	c.remove(second)
	if c.entries.Len() != 0 || removed.timer.Stop() {
		t.Fatal("remove left the entry or its expiry timer behind")
	}
}

func TestResponseCacheReplacementSurvivesStaleTimer(t *testing.T) {
	c := NewResponseCache(4, testTTL)
	key := responseKey{1}
	c.put(key, `"v1"`, []byte("old"))
	v, _ := c.entries.Peek(key)
	replaced := v.(*responseEntry)

	c.put(key, `"v2"`, []byte("new"))
	if replaced.timer.Stop() {
		t.Fatal("replacement left the old expiry timer running")
	}
	c.expire(key, replaced)
	etag, body, ok := c.get(key)
	if !ok || etag != `"v2"` || !bytes.Equal(body, []byte("new")) {
		t.Fatalf("get() = %q, %q, %t; want the replacement", etag, body, ok)
	}

	v, _ = c.entries.Peek(key)
	c.expire(key, v.(*responseEntry))
	if _, _, ok := c.get(key); ok {
		t.Fatal("expire() did not remove the current entry")
	}
}

func TestResponseCacheDisabled(t *testing.T) {
	for name, c := range map[string]*ResponseCache{
		"zero size": NewResponseCache(0, testTTL),
		"zero ttl":  NewResponseCache(1, 0),
	} {
		t.Run(name, func(t *testing.T) {
			if c != nil {
				t.Fatal("invalid configuration must return a nil cache")
			}
			c.put(responseKey{1}, testETag, []byte(testBody))
			c.remove(responseKey{1})
			if _, _, ok := c.get(responseKey{1}); ok {
				t.Fatal("a nil cache must not store anything")
			}
		})
	}
}
