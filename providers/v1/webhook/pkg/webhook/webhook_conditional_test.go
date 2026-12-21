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
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/external-secrets/external-secrets/runtime/conditional"
)

const (
	testETag    = `"v1"`
	testEntry   = "default/es/data[0]"
	testDataSum = "data-hash"
)

// requestLog records the If-None-Match header of every request, per path.
type requestLog struct {
	mu      sync.Mutex
	entries []string
}

func (l *requestLog) add(r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, r.Method+" "+r.URL.Path+" INM="+r.Header.Get("If-None-Match"))
}

func (l *requestLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.entries...)
}

// etagServer answers 200 with testETag, or 304 when the client revalidates it.
func etagServer(log *requestLog) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.add(r)
		if r.Header.Get("If-None-Match") == testETag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", testETag)
		_, _ = w.Write([]byte("body"))
	}))
}

// fetch performs one reconcile-like read and commits the state on success.
func fetch(t *testing.T, wh *Webhook, spec *Spec, url, method string) (*conditional.State, []byte, error) {
	t.Helper()
	ctx, state := conditional.Begin(context.Background(), testEntry, testDataSum)
	body, err := wh.executeRequest(ctx, spec, nil, url, method, nil)
	if err == nil {
		state.Commit(testDataSum)
	}
	return state, body, err
}

func mustFetch(t *testing.T, wh *Webhook, spec *Spec, url string) {
	t.Helper()
	if _, _, err := fetch(t, wh, spec, url, http.MethodGet); err != nil {
		t.Fatalf("executeRequest() error = %v", err)
	}
}

func wantRequests(t *testing.T, log *requestLog, want ...string) {
	t.Helper()
	got := log.all()
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("requests = %q, want %q", got, want)
	}
}

func TestExecuteRequestRevalidatesWithETag(t *testing.T) {
	log := &requestLog{}
	server := etagServer(log)
	defer server.Close()
	wh := &Webhook{HTTP: server.Client(), StoreIdentity: "uid/1"}
	spec := &Spec{}

	state, body, err := fetch(t, wh, spec, server.URL, http.MethodGet)
	if err != nil || string(body) != "body" {
		t.Fatalf("first fetch = %q, %v", body, err)
	}
	if state.Matched() {
		t.Fatal("first fetch must not be a match")
	}

	state, _, err = fetch(t, wh, spec, server.URL, http.MethodGet)
	if !errors.Is(err, esv1.NotModifiedErr) {
		t.Fatalf("second fetch error = %v, want NotModifiedError", err)
	}
	if !state.Matched() {
		t.Fatal("304 to a conditional request must be recorded as a match")
	}
	wantRequests(t, log, "GET / INM=", "GET / INM="+testETag)
}

func TestExecuteRequestDoesNotRevalidateAcrossIdentities(t *testing.T) {
	tests := map[string]struct {
		changeWebhook func(*Webhook)
		changeSpec    func(*Spec)
	}{
		"store generation": {changeWebhook: func(w *Webhook) { w.StoreIdentity = "uid/2" }},
		"store uid":        {changeWebhook: func(w *Webhook) { w.StoreIdentity = "other/1" }},
		"result jsonPath":  {changeSpec: func(s *Spec) { s.Result.JSONPath = "$.other" }},
		"namespace":        {changeWebhook: func(w *Webhook) { w.Namespace = "other" }},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			log := &requestLog{}
			server := etagServer(log)
			defer server.Close()
			wh := &Webhook{HTTP: server.Client(), StoreIdentity: "uid/1"}
			spec := &Spec{}
			mustFetch(t, wh, spec, server.URL)

			if tt.changeWebhook != nil {
				tt.changeWebhook(wh)
			}
			if tt.changeSpec != nil {
				tt.changeSpec(spec)
			}
			if _, body, err := fetch(t, wh, spec, server.URL, http.MethodGet); err != nil || string(body) != "body" {
				t.Fatalf("fetch after change = %q, %v; want a full 200", body, err)
			}
			wantRequests(t, log, "GET / INM=", "GET / INM=")
		})
	}
}

func TestExecuteRequestStoreKeyHoldsNoRawInput(t *testing.T) {
	wh := &Webhook{StoreIdentity: "uid-123/7", Namespace: "ns"}
	key, err := wh.conditionalStoreKey(&Spec{URL: "http://x", Result: Result{JSONPath: "$.a"}}, []byte("super-secret-body"))
	if err != nil {
		t.Fatalf("conditionalStoreKey() error = %v", err)
	}
	if !strings.HasPrefix(key, "uid-123/7/") {
		t.Fatalf("key %q must start with the store UID and generation", key)
	}
	for _, raw := range []string{"super-secret-body", "http://x", "$.a"} {
		if strings.Contains(key, raw) {
			t.Fatalf("key %q leaks %q", key, raw)
		}
	}
}

func TestExecuteRequestOnlyConditionalForContextGets(t *testing.T) {
	t.Run("no context state", func(t *testing.T) {
		log := &requestLog{}
		server := etagServer(log)
		defer server.Close()
		wh := &Webhook{HTTP: server.Client()}
		for range 2 {
			if _, err := wh.executeRequest(context.Background(), &Spec{}, nil, server.URL, http.MethodGet, nil); err != nil {
				t.Fatalf("executeRequest() error = %v", err)
			}
		}
		wantRequests(t, log, "GET / INM=", "GET / INM=")
	})

	t.Run("non-GET method", func(t *testing.T) {
		log := &requestLog{}
		server := etagServer(log)
		defer server.Close()
		wh := &Webhook{HTTP: server.Client(), StoreIdentity: "uid/1"}
		mustFetch(t, wh, &Spec{}, server.URL)
		if _, _, err := fetch(t, wh, &Spec{}, server.URL, http.MethodPost); err != nil {
			t.Fatalf("POST error = %v", err)
		}
		wantRequests(t, log, "GET / INM=", "POST / INM=")
	})

	t.Run("304 without state", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotModified)
		}))
		defer server.Close()
		wh := &Webhook{HTTP: server.Client()}
		_, err := wh.executeRequest(context.Background(), &Spec{}, nil, server.URL, http.MethodGet, nil)
		if err == nil || errors.Is(err, esv1.NotModifiedErr) || !strings.Contains(err.Error(), "unsupported HTTP 304") {
			t.Fatalf("error = %v, want unsupported HTTP 304", err)
		}
	})

	t.Run("304 from a manual validator", func(t *testing.T) {
		log := &requestLog{}
		server := etagServer(log)
		defer server.Close()
		wh := &Webhook{HTTP: server.Client(), StoreIdentity: "uid/1"}
		spec := &Spec{Headers: map[string]string{"If-None-Match": testETag}}
		state, _, err := fetch(t, wh, spec, server.URL, http.MethodGet)
		wantRequests(t, log, "GET / INM="+testETag)
		if state.Matched() || err == nil || errors.Is(err, esv1.NotModifiedErr) || !strings.Contains(err.Error(), "unsupported HTTP 304") {
			t.Fatalf("matched = %t, error = %v, want unsupported HTTP 304", state.Matched(), err)
		}
	})
}

func TestExecuteRequestIgnoresValidatorsFromRedirects(t *testing.T) {
	t.Run("validator of a redirect target is not recorded", func(t *testing.T) {
		log := &requestLog{}
		mux := http.NewServeMux()
		mux.HandleFunc("/start", func(w http.ResponseWriter, r *http.Request) {
			log.add(r)
			http.Redirect(w, r, "/final", http.StatusFound)
		})
		mux.HandleFunc("/final", func(w http.ResponseWriter, r *http.Request) {
			log.add(r)
			w.Header().Set("ETag", testETag)
			_, _ = w.Write([]byte("body"))
		})
		server := httptest.NewServer(mux)
		defer server.Close()
		wh := &Webhook{HTTP: server.Client(), StoreIdentity: "uid/1"}

		mustFetch(t, wh, &Spec{}, server.URL+"/start")
		mustFetch(t, wh, &Spec{}, server.URL+"/start")
		wantRequests(t, log,
			"GET /start INM=", "GET /final INM=",
			"GET /start INM=", "GET /final INM=")
	})

	t.Run("conditional header is not forwarded and the redirected response is not a match", func(t *testing.T) {
		log := &requestLog{}
		mux := http.NewServeMux()
		mux.HandleFunc("/start", func(w http.ResponseWriter, r *http.Request) {
			log.add(r)
			if r.Header.Get("If-None-Match") == "" {
				w.Header().Set("ETag", testETag)
				_, _ = w.Write([]byte("body"))
				return
			}
			http.Redirect(w, r, "/final", http.StatusFound)
		})
		mux.HandleFunc("/final", func(w http.ResponseWriter, r *http.Request) {
			log.add(r)
			if r.Header.Get("If-None-Match") != "" {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"final"`)
			_, _ = w.Write([]byte("moved"))
		})
		server := httptest.NewServer(mux)
		defer server.Close()
		wh := &Webhook{HTTP: server.Client(), StoreIdentity: "uid/1"}

		mustFetch(t, wh, &Spec{}, server.URL+"/start")
		state, body, err := fetch(t, wh, &Spec{}, server.URL+"/start", http.MethodGet)
		if err != nil || string(body) != "moved" {
			t.Fatalf("fetch through redirect = %q, %v; want the unconditional 200", body, err)
		}
		if state.Matched() {
			t.Fatal("a redirected response must not count as a match")
		}
		wantRequests(t, log,
			"GET /start INM=",
			"GET /start INM="+testETag, "GET /final INM=")
	})
}
