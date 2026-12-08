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
	"net"
	"net/http"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

// addProbeServer serves the /healthz and /readyz endpoints on addr.
// controller-runtime answers a failed check with 500 Internal Server Error and
// has no option to change that, so the manager's own probe server is turned
// off (HealthProbeBindAddress "0") and this one serves the same endpoints with
// controller-runtime's healthz.Handler. The only difference is that a failed
// readiness check answers 503 Service Unavailable: a component that is not
// ready yet, for example because its certificates or CA are not in place, is
// not a server error. Liveness keeps answering 500 when it fails.
//
// An empty addr or "0" disables the probe endpoints, as in controller-runtime.
func addProbeServer(mgr manager.Manager, addr string, livenessChecks, readinessChecks map[string]healthz.Checker) error {
	srv, err := newProbeServer(addr, livenessChecks, readinessChecks)
	if err != nil || srv == nil {
		return err
	}
	if err := mgr.Add(srv); err != nil {
		_ = srv.Listener.Close()
		return err
	}
	return nil
}

// newProbeServer builds the probe server and binds addr. It returns nil when
// the probe endpoints are disabled.
func newProbeServer(addr string, livenessChecks, readinessChecks map[string]healthz.Checker) (*manager.Server, error) {
	if addr == "" || addr == "0" {
		return nil, nil
	}

	// Listen now, as controller-runtime does, so a port in use fails at startup.
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}

	return &manager.Server{
		Name:     "health probe",
		Listener: ln,
		Server: &http.Server{
			Handler: probeMux(livenessChecks, readinessChecks),
			// Same timeouts as controller-runtime's own probe server.
			IdleTimeout:       90 * time.Second,
			ReadHeaderTimeout: 32 * time.Second,
		},
	}, nil
}

// probeMux routes /healthz and /readyz, including sub-paths, the same way
// controller-runtime's probe server does.
func probeMux(livenessChecks, readinessChecks map[string]healthz.Checker) *http.ServeMux {
	mux := http.NewServeMux()
	liveness := http.StripPrefix("/healthz", &healthz.Handler{Checks: livenessChecks})
	readiness := serviceUnavailableOnFailure(http.StripPrefix("/readyz", &healthz.Handler{Checks: readinessChecks}))
	mux.Handle("/healthz", liveness)
	mux.Handle("/healthz/", liveness)
	mux.Handle("/readyz", readiness)
	mux.Handle("/readyz/", readiness)
	return mux
}

// serviceUnavailableOnFailure rewrites the 500 that healthz.Handler writes for
// a failed check to 503.
func serviceUnavailableOnFailure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(&serviceUnavailableWriter{ResponseWriter: w}, r)
	})
}

type serviceUnavailableWriter struct {
	http.ResponseWriter
}

func (w *serviceUnavailableWriter) WriteHeader(code int) {
	if code == http.StatusInternalServerError {
		code = http.StatusServiceUnavailable
	}
	w.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *serviceUnavailableWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}
