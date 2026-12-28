/*
Copyright © The ESO Authors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package webhook

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"testing"

	ntlmssp "github.com/Azure/go-ntlmssp"
)

func TestGetHTTPClientPreservesCustomCAWithNTLM(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	caBundle := pem.EncodeToMemory(&pem.Block{
		Type:  "CERTIFICATE",
		Bytes: server.Certificate().Raw,
	})
	provider := &Spec{
		CABundle: caBundle,
		Auth: &AuthorizationProtocol{
			NTLM: &NTLMProtocol{},
		},
	}

	webhook := &Webhook{}
	client, err := webhook.GetHTTPClient(context.Background(), provider)
	if err != nil {
		t.Fatalf("GetHTTPClient() error = %v", err)
	}
	if _, ok := client.Transport.(*ntlmssp.Negotiator); !ok {
		t.Fatalf("NTLM negotiator not configured: got %T", client.Transport)
	}
	response, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("custom CA was not preserved with NTLM: %v", err)
	}
	_ = response.Body.Close()
}

func TestGetHTTPClientNTLMWithoutCAAgainstHTTP2Server(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()

	webhook := &Webhook{}
	client, err := webhook.GetHTTPClient(context.Background(), &Spec{
		Auth: &AuthorizationProtocol{
			NTLM: &NTLMProtocol{},
		},
	})
	if err != nil {
		t.Fatalf("GetHTTPClient() error = %v", err)
	}
	negotiator, ok := client.Transport.(*ntlmssp.Negotiator)
	if !ok {
		t.Fatalf("NTLM negotiator not configured: got %T", client.Transport)
	}
	transport, ok := negotiator.RoundTripper.(*http.Transport)
	if !ok {
		t.Fatalf("unexpected NTLM round tripper: got %T", negotiator.RoundTripper)
	}
	defer transport.CloseIdleConnections()

	// Trust the test certificate without configuring a CA bundle.
	transport.TLSClientConfig.RootCAs = x509.NewCertPool()
	transport.TLSClientConfig.RootCAs.AddCert(server.Certificate())

	response, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("NTLM request to an HTTP/2 server failed: %v", err)
	}
	_ = response.Body.Close()
}
