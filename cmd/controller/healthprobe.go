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

// newHealthProbeServer serves /healthz and /readyz the same way as the
// controller-runtime health probe server (sub-paths, ?verbose and ?exclude),
// but a failed check answers 503 Service Unavailable instead of 500.
// A component that is still starting is not an internal error: the cert
// controller only becomes ready once the CA has been injected into the
// CRDs and webhook configuration, which can take a while after startup.
func newHealthProbeServer(addr string, livenessChecks, readinessChecks map[string]healthz.Checker) (*manager.Server, error) {
	// Listen now, as controller-runtime does for its built-in health probe
	// server, so a port in use fails at startup instead of later.
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}

	mux := http.NewServeMux()
	handle := func(path string, checks map[string]healthz.Checker) {
		h := unavailableOnFailure(http.StripPrefix(path, &healthz.Handler{Checks: checks}))
		mux.Handle(path, h)
		mux.Handle(path+"/", h)
	}
	handle("/healthz", livenessChecks)
	handle("/readyz", readinessChecks)

	return &manager.Server{
		Name:     "health probe",
		Listener: ln,
		Server: &http.Server{
			Handler:           mux,
			MaxHeaderBytes:    1 << 20,
			IdleTimeout:       90 * time.Second,
			ReadHeaderTimeout: 32 * time.Second,
		},
	}, nil
}

// unavailableOnFailure rewrites the 500 that healthz.Handler writes for a
// failed check to 503. All other status codes are passed through unchanged.
func unavailableOnFailure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(&unavailableWriter{ResponseWriter: w}, r)
	})
}

type unavailableWriter struct {
	http.ResponseWriter
}

func (w *unavailableWriter) WriteHeader(code int) {
	if code == http.StatusInternalServerError {
		code = http.StatusServiceUnavailable
	}
	w.ResponseWriter.WriteHeader(code)
}

// Unwrap returns the underlying ResponseWriter. It allows
// http.ResponseController to reach optional interfaces such as
// http.Flusher on the underlying writer.
func (w *unavailableWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}
