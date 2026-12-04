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
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/healthz"
)

func TestHealthProbeServerStatusCodes(t *testing.T) {
	notReady := func(_ *http.Request) error { return errors.New("ca cert not yet ready") }

	srv, err := newHealthProbeServer("127.0.0.1:0",
		map[string]healthz.Checker{"healthz": healthz.Ping},
		map[string]healthz.Checker{
			"crd-inject":                healthz.Ping,
			"validation-webhook-inject": notReady,
		})
	if err != nil {
		t.Fatalf("newHealthProbeServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Listener.Close() })

	tests := []struct {
		path string
		want int
	}{
		{"/healthz", http.StatusOK},
		{"/healthz/healthz", http.StatusOK},
		{"/readyz", http.StatusServiceUnavailable},
		{"/readyz?verbose", http.StatusServiceUnavailable},
		{"/readyz/validation-webhook-inject", http.StatusServiceUnavailable},
		{"/readyz/crd-inject", http.StatusOK},
		{"/readyz?exclude=validation-webhook-inject", http.StatusOK},
		{"/readyz/unknown", http.StatusNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			srv.Server.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tt.path, http.NoBody))
			if rec.Code != tt.want {
				t.Errorf("GET %s = %d, want %d (body %q)", tt.path, rec.Code, tt.want, rec.Body.String())
			}
		})
	}
}

func TestHealthProbeServerPortInUse(t *testing.T) {
	first, err := newHealthProbeServer("127.0.0.1:0", nil, nil)
	if err != nil {
		t.Fatalf("newHealthProbeServer: %v", err)
	}
	t.Cleanup(func() { _ = first.Listener.Close() })

	if _, err := newHealthProbeServer(first.Listener.Addr().String(), nil, nil); err == nil {
		t.Fatal("expected an error when the address is already in use")
	}
}
