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
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/healthz"

	"github.com/external-secrets/external-secrets/pkg/controllers/crds"
)

func notReady(_ *http.Request) error { return errors.New("webhook config not yet ready") }

func testLivenessChecks() map[string]healthz.Checker {
	return map[string]healthz.Checker{"healthz": healthz.Ping}
}

func testReadinessChecks() map[string]healthz.Checker {
	return map[string]healthz.Checker{
		"crd-inject":                healthz.Ping,
		"validation-webhook-inject": notReady,
	}
}

func TestProbeMuxStatusCodes(t *testing.T) {
	mux := probeMux(testLivenessChecks(), testReadinessChecks())

	tests := []struct {
		path string
		want int
	}{
		// A failing readiness check answers 503 instead of 500.
		{"/readyz", http.StatusServiceUnavailable},
		{"/readyz?verbose", http.StatusServiceUnavailable},
		{"/readyz/validation-webhook-inject", http.StatusServiceUnavailable},
		// Passing checks and excluded checks stay 200.
		{"/readyz/crd-inject", http.StatusOK},
		{"/readyz?exclude=validation-webhook-inject", http.StatusOK},
		// Unknown sub-paths stay 404.
		{"/readyz/unknown", http.StatusNotFound},
		// Liveness is unchanged.
		{"/healthz", http.StatusOK},
		{"/healthz/healthz", http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tt.path, http.NoBody))
			if rec.Code != tt.want {
				t.Errorf("GET %s = %d, want %d (body %q)", tt.path, rec.Code, tt.want, rec.Body.String())
			}
		})
	}
}

// A failing liveness check keeps controller-runtime's 500.
func TestProbeMuxLivenessFailureUnchanged(t *testing.T) {
	mux := probeMux(map[string]healthz.Checker{"healthz": notReady}, testReadinessChecks())

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", http.NoBody))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("GET /healthz = %d, want 500", rec.Code)
	}
}

// The webhook's readiness check fails until its certificates are in place.
// That has to answer 503 as well.
func TestProbeMuxWebhookCertsNotReady(t *testing.T) {
	certs := crds.CertInfo{CertDir: t.TempDir(), CertName: "tls.crt", KeyName: "tls.key", CAName: "ca.crt"}
	mux := probeMux(testLivenessChecks(), map[string]healthz.Checker{
		"certs": func(_ *http.Request) error {
			return crds.CheckCerts(certs, "localhost", time.Now().Add(time.Hour))
		},
	})

	for _, path := range []string{"/readyz", "/readyz/certs"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, http.NoBody))
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("GET %s = %d, want 503 (body %q)", path, rec.Code, rec.Body.String())
		}
	}
}

// The response body must be the same as controller-runtime's, only the status
// code changes.
func TestProbeMuxKeepsResponseBody(t *testing.T) {
	ours := probeMux(testLivenessChecks(), testReadinessChecks())
	upstream := http.StripPrefix("/readyz", &healthz.Handler{Checks: testReadinessChecks()})

	for _, path := range []string{"/readyz", "/readyz?verbose", "/readyz/validation-webhook-inject"} {
		recOurs := httptest.NewRecorder()
		ours.ServeHTTP(recOurs, httptest.NewRequest(http.MethodGet, path, http.NoBody))

		recUpstream := httptest.NewRecorder()
		upstream.ServeHTTP(recUpstream, httptest.NewRequest(http.MethodGet, path, http.NoBody))

		if recUpstream.Code != http.StatusInternalServerError {
			t.Fatalf("GET %s: controller-runtime answered %d, expected 500", path, recUpstream.Code)
		}
		if recOurs.Code != http.StatusServiceUnavailable {
			t.Errorf("GET %s = %d, want 503", path, recOurs.Code)
		}
		if recOurs.Body.String() != recUpstream.Body.String() {
			t.Errorf("GET %s body = %q, want %q", path, recOurs.Body.String(), recUpstream.Body.String())
		}
	}
}

// Serve the mux over a real connection to make sure the rewritten status
// reaches the client.
func TestProbeServerOverHTTP(t *testing.T) {
	srv := httptest.NewServer(probeMux(testLivenessChecks(), testReadinessChecks()))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/readyz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("GET /readyz = %d, want 503", resp.StatusCode)
	}
}

func TestProbeServerDisabled(t *testing.T) {
	for _, addr := range []string{"", "0"} {
		srv, err := newProbeServer(addr, nil, nil)
		if err != nil {
			t.Errorf("newProbeServer(%q) = %v, want nil", addr, err)
		}
		if srv != nil {
			t.Errorf("newProbeServer(%q) returned a server, want nil", addr)
		}
	}
}

func TestProbeServerPortInUse(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	if _, err := newProbeServer(ln.Addr().String(), nil, nil); err == nil {
		t.Fatal("expected an error when the probe address is already in use")
	}
}
