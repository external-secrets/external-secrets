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

package httpclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	btwcutil "github.com/external-secrets/external-secrets/providers/v1/beyondtrustworkloadcredentials/util"
)

func TestSetHeadersServiceName(t *testing.T) {
	tests := []struct {
		name            string
		serviceName     string
		wantServiceName string
		wantPresent     bool
	}{
		{name: "api key auth sends no service name", serviceName: ""},
		{name: "oidc auth sends the service name", serviceName: "eso-cluster", wantServiceName: "eso-cluster", wantPresent: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got http.Header
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r.Header.Clone()
				w.WriteHeader(http.StatusOK)
			}))
			defer srv.Close()

			c, err := NewClient(srv.URL, btwcutil.StaticToken("the-token"), tt.serviceName)
			if err != nil {
				t.Fatalf("NewClient() unexpected error: %v", err)
			}
			if err := c.CheckSession(context.Background()); err != nil {
				t.Fatalf("CheckSession() unexpected error: %v", err)
			}

			if auth := got.Get("Authorization"); auth != "Bearer the-token" {
				t.Errorf("Authorization = %q, want %q", auth, "Bearer the-token")
			}
			_, present := got[http.CanonicalHeaderKey(serviceNameHeader)]
			if present != tt.wantPresent {
				t.Errorf("%s present = %v, want %v", serviceNameHeader, present, tt.wantPresent)
			}
			if v := got.Get(serviceNameHeader); v != tt.wantServiceName {
				t.Errorf("%s = %q, want %q", serviceNameHeader, v, tt.wantServiceName)
			}
		})
	}
}

// countingTokens returns a new token on every call, or err when set.
type countingTokens struct {
	calls int
	err   error
}

func (c *countingTokens) Token(context.Context) (string, error) {
	if c.err != nil {
		return "", c.err
	}
	c.calls++
	return fmt.Sprintf("token-%d", c.calls), nil
}

func TestTokenIsFetchedPerRequest(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	tokens := &countingTokens{}
	c, err := NewClient(srv.URL, tokens, "eso-cluster")
	if err != nil {
		t.Fatalf("NewClient() unexpected error: %v", err)
	}
	for range 2 {
		if err := c.CheckSession(context.Background()); err != nil {
			t.Fatalf("CheckSession() unexpected error: %v", err)
		}
	}

	want := []string{"Bearer token-1", "Bearer token-2"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("Authorization headers = %q, want %q", got, want)
	}
}

func TestTokenErrorFailsRequestWithoutSendingIt(t *testing.T) {
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	tokenErr := errors.New("forbidden")
	c, err := NewClient(srv.URL, &countingTokens{err: tokenErr}, "eso-cluster")
	if err != nil {
		t.Fatalf("NewClient() unexpected error: %v", err)
	}
	if err := c.CheckSession(context.Background()); !errors.Is(err, tokenErr) {
		t.Errorf("CheckSession() error = %v, want %v", err, tokenErr)
	}
	if _, err := c.GetSecret(context.Background(), "name", nil); !errors.Is(err, tokenErr) {
		t.Errorf("GetSecret() error = %v, want %v", err, tokenErr)
	}
	if requests != 0 {
		t.Errorf("server received %d requests, want 0", requests)
	}
}
