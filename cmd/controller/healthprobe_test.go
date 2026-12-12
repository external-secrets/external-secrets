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

package controller

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
)

func TestHealthProbeServerStatusCodes(t *testing.T) {
	notReady := func(_ *http.Request) error {
		return errors.New("resource not ready: externalsecrets.external-secrets.io")
	}

	srv, err := newHealthProbeServer("127.0.0.1:0",
		map[string]healthz.Checker{"healthz": healthz.Ping},
		map[string]healthz.Checker{
			"crd-inject":                healthz.Ping,
			"validation-webhook-inject": notReady,
		})
	require.NoError(t, err)
	t.Cleanup(func() { _ = srv.Listener.Close() })

	tests := []struct {
		name string
		path string
		want int
	}{
		{name: "healthz ok", path: "/healthz", want: http.StatusOK},
		{name: "healthz subpath ok", path: "/healthz/healthz", want: http.StatusOK},
		{name: "readyz not ready is 503 not 500", path: "/readyz", want: http.StatusServiceUnavailable},
		{name: "readyz verbose not ready is 503", path: "/readyz?verbose", want: http.StatusServiceUnavailable},
		{name: "readyz failing sub-check is 503", path: "/readyz/validation-webhook-inject", want: http.StatusServiceUnavailable},
		{name: "readyz passing sub-check ok", path: "/readyz/crd-inject", want: http.StatusOK},
		{name: "readyz excluding failing check ok", path: "/readyz?exclude=validation-webhook-inject", want: http.StatusOK},
		{name: "readyz unknown check 404", path: "/readyz/unknown", want: http.StatusNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			srv.Server.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tt.path, http.NoBody))
			require.Equal(t, tt.want, rec.Code, "GET %s body %q", tt.path, rec.Body.String())
		})
	}
}

func TestHealthProbeServerReady(t *testing.T) {
	srv, err := newHealthProbeServer("127.0.0.1:0",
		map[string]healthz.Checker{"healthz": healthz.Ping},
		map[string]healthz.Checker{"crd-inject": healthz.Ping})
	require.NoError(t, err)
	t.Cleanup(func() { _ = srv.Listener.Close() })

	rec := httptest.NewRecorder()
	srv.Server.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", http.NoBody))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "ok", rec.Body.String())
}

func TestUnavailableOnFailure(t *testing.T) {
	for _, tt := range []struct {
		name string
		code int
		want int
	}{
		{name: "500 becomes 503", code: http.StatusInternalServerError, want: http.StatusServiceUnavailable},
		{name: "200 unchanged", code: http.StatusOK, want: http.StatusOK},
		{name: "404 unchanged", code: http.StatusNotFound, want: http.StatusNotFound},
		{name: "503 unchanged", code: http.StatusServiceUnavailable, want: http.StatusServiceUnavailable},
	} {
		t.Run(tt.name, func(t *testing.T) {
			handler := unavailableOnFailure(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.code)
			}))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", http.NoBody))
			require.Equal(t, tt.want, rec.Code)
		})
	}
}

func TestHealthProbeServerOverHTTP(t *testing.T) {
	notReady := func(_ *http.Request) error { return errors.New("resource not ready") }
	srv, err := newHealthProbeServer("127.0.0.1:0",
		map[string]healthz.Checker{"healthz": healthz.Ping},
		map[string]healthz.Checker{"crd-inject": notReady})
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- srv.Start(ctx) }()

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get("http://" + srv.Listener.Addr().String() + "/readyz")
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)

	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("health probe server did not shut down")
	}
}

func TestHealthProbeServerPortInUse(t *testing.T) {
	first, err := newHealthProbeServer("127.0.0.1:0", nil, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = first.Listener.Close() })

	_, err = newHealthProbeServer(first.Listener.Addr().String(), nil, nil)
	require.Error(t, err)
}
