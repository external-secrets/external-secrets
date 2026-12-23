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
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/external-secrets/external-secrets/apis/externalsecrets/v1alpha1"
	"github.com/external-secrets/external-secrets/providers/v1/webhook/pkg/webhook"
)

const etag = `"v1"`

type etagServer struct {
	*httptest.Server
	full        atomic.Int32
	notModified atomic.Int32
}

func newETagServer(t *testing.T) *etagServer {
	t.Helper()
	s := &etagServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == etag {
			s.notModified.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		s.full.Add(1)
		w.Header().Set("ETag", etag)
		_, _ = w.Write([]byte(`{"result":{"a":"x","b":"y"}}`))
	}))
	t.Cleanup(s.Close)
	return s
}

func newCachedStore(url, jsonPath string, cached bool) *esv1.ClusterSecretStore {
	store := makeClusterSecretStore(url, args{JSONPath: jsonPath})
	store.UID = "store-uid"
	store.ResourceVersion = "1"
	if cached {
		store.Spec.Provider.Webhook.Cache = &esv1.CacheConfig{}
	}
	return store
}

func mustClient(t *testing.T, p *Provider, store esv1.GenericStore, namespace string) esv1.SecretsClient {
	t.Helper()
	c, err := p.NewClient(context.Background(), store, nil, namespace)
	if err != nil {
		t.Fatalf("NewClient() error = %v", err)
	}
	return c
}

func mustGetSecret(t *testing.T, c esv1.SecretsClient, property string) string {
	t.Helper()
	got, err := c.GetSecret(context.Background(), esv1.ExternalSecretDataRemoteRef{Key: "test-key", Property: property})
	if err != nil {
		t.Fatalf("GetSecret(%q) error = %v", property, err)
	}
	return string(got)
}

func TestResponseCacheIsOptIn(t *testing.T) {
	server := newETagServer(t)
	p := &Provider{}
	store := newCachedStore(server.URL, "$.result.a", false)

	for range 2 {
		if got := mustGetSecret(t, mustClient(t, p, store, "ns"), ""); got != "x" {
			t.Fatalf("GetSecret() = %q, want x", got)
		}
	}
	if full, nm := server.full.Load(), server.notModified.Load(); full != 2 || nm != 0 {
		t.Fatalf("without cache config got %d full and %d 304 responses, want 2 and 0", full, nm)
	}
}

func TestResponseCacheSharedAcrossClients(t *testing.T) {
	server := newETagServer(t)
	p := &Provider{}
	store := newCachedStore(server.URL, "$.result.a", true)

	for range 3 {
		if got := mustGetSecret(t, mustClient(t, p, store, "ns"), ""); got != "x" {
			t.Fatalf("GetSecret() = %q, want x", got)
		}
	}
	if full := server.full.Load(); full != 1 {
		t.Fatalf("got %d full responses across clients, want 1", full)
	}
}

func TestResponseCacheSharesRawBodyAcrossPaths(t *testing.T) {
	server := newETagServer(t)
	store := newCachedStore(server.URL, "$.result.{{ .remoteRef.property }}", true)
	c := mustClient(t, &Provider{}, store, "ns")

	if got := mustGetSecret(t, c, "a"); got != "x" {
		t.Fatalf("GetSecret(a) = %q, want x", got)
	}
	if got := mustGetSecret(t, c, "b"); got != "y" {
		t.Fatalf("GetSecret(b) = %q, want y", got)
	}
	if full := server.full.Load(); full != 1 {
		t.Fatalf("got %d full responses for two jsonPaths, want 1", full)
	}
}

func TestResponseCacheServesSecretExistsAndGetSecretMapOnNotModified(t *testing.T) {
	server := newETagServer(t)
	p := &Provider{}
	store := newCachedStore(server.URL, "$.result", true)

	mapRef := esv1.ExternalSecretDataRemoteRef{Key: "test-key"}
	first, err := mustClient(t, p, store, "ns").GetSecretMap(context.Background(), mapRef)
	if err != nil {
		t.Fatalf("first GetSecretMap() error = %v", err)
	}

	second := mustClient(t, p, store, "ns")
	exists, err := second.SecretExists(context.Background(), v1alpha1.PushSecretRemoteRef{RemoteKey: "test-key"})
	if err != nil || !exists {
		t.Fatalf("SecretExists() = %v, %v, want true, nil", exists, err)
	}
	got, err := second.GetSecretMap(context.Background(), mapRef)
	if err != nil {
		t.Fatalf("second GetSecretMap() error = %v", err)
	}
	if !reflect.DeepEqual(first, got) {
		t.Fatalf("GetSecretMap() after 304 = %v, want %v", got, first)
	}
	if full, nm := server.full.Load(), server.notModified.Load(); full != 1 || nm == 0 {
		t.Fatalf("got %d full and %d 304 responses, want 1 and at least one 304", full, nm)
	}
}

func TestResponseCacheIsolation(t *testing.T) {
	tests := map[string]struct {
		mutate    func(*esv1.ClusterSecretStore)
		namespace string
	}{
		"other store name":          {mutate: func(s *esv1.ClusterSecretStore) { s.Name = "other" }, namespace: "ns"},
		"other store UID":           {mutate: func(s *esv1.ClusterSecretStore) { s.UID = "other-uid" }, namespace: "ns"},
		"updated store":             {mutate: func(s *esv1.ClusterSecretStore) { s.ResourceVersion = "2" }, namespace: "ns"},
		"other consuming namespace": {mutate: func(*esv1.ClusterSecretStore) {}, namespace: "other-ns"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			server := newETagServer(t)
			p := &Provider{}
			base := newCachedStore(server.URL, "$.result.a", true)
			mustGetSecret(t, mustClient(t, p, base, "ns"), "")

			other := base.DeepCopy()
			tt.mutate(other)
			mustGetSecret(t, mustClient(t, p, other, tt.namespace), "")

			if full := server.full.Load(); full != 2 {
				t.Fatalf("got %d full responses, want 2: the second store must not reuse the first cache", full)
			}
		})
	}
}

func TestResponseCacheConcurrentClientsShareOneCache(t *testing.T) {
	server := newETagServer(t)
	p := &Provider{}
	store := newCachedStore(server.URL, "$.result.a", true)

	const workers = 16
	caches := make([]*webhook.ResponseCache, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			c, err := p.NewClient(context.Background(), store, nil, "ns")
			if err != nil {
				errs[i] = err
				return
			}
			caches[i] = c.(*WebHook).wh.Cache
		})
	}
	wg.Wait()

	for i, c := range caches {
		if errs[i] != nil {
			t.Fatalf("NewClient() %d error = %v", i, errs[i])
		}
		if c == nil || c != caches[0] {
			t.Fatalf("client %d got cache %p, want the shared %p", i, c, caches[0])
		}
	}
}

func TestResponseCacheReleasedWhenDisabled(t *testing.T) {
	server := newETagServer(t)
	p := &Provider{}
	store := newCachedStore(server.URL, "$.result.a", true)
	cached := mustClient(t, p, store, "ns")
	mustGetSecret(t, cached, "")

	disabled := store.DeepCopy()
	disabled.ResourceVersion = "2"
	disabled.Spec.Provider.Webhook.Cache = nil
	mustClient(t, p, disabled, "ns")

	// A client created before the store opted out must not revalidate either.
	mustGetSecret(t, cached, "")
	if full, nm := server.full.Load(), server.notModified.Load(); full != 2 || nm != 0 {
		t.Fatalf("got %d full and %d 304 responses after the cache was disabled, want 2 and 0", full, nm)
	}
}
