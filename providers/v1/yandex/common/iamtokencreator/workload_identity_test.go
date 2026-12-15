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

package iamtokencreator

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/external-secrets/external-secrets/providers/v1/yandex/common/clock"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func exchangeToken(ctx context.Context, transport http.RoundTripper, endpoint, subjectToken, serviceAccountID string) (*Token, error) {
	creator := &WorkloadIdentity{
		clock:        clock.NewFakeClock(),
		client:       newTokenExchangeClient(transport),
		key:          workloadIdentityKey{endpoint: endpoint, cloudSA: serviceAccountID},
		subjectToken: subjectToken,
	}
	return creator.Create(ctx)
}

func TestWorkloadIdentityTokenExchangeURL(t *testing.T) {
	for endpoint, want := range map[string]string{
		"":                       defaultTokenExchangeURL,
		"oauth.example.com:9090": "https://oauth.example.com:9090/oauth/token",
		"[2001:db8::1]:443":      "https://[2001:db8::1]:443/oauth/token",
	} {
		got, err := tokenExchangeURL(endpoint)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	for name, endpoint := range map[string]string{
		"URL":            "https://iam.example.com/oauth/token",
		"missing port":   "iam.example.com",
		"missing host":   ":443",
		"path":           "iam.example.com:443/oauth/token",
		"credentials":    "user:password@iam.example.com:443",
		"query":          "iam.example.com:443?x=1",
		"malformed port": "iam.example.com:bad",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := tokenExchangeURL(endpoint)
			require.ErrorContains(t, err, "tokenExchangeEndpoint must be host:port")
			require.NotContains(t, err.Error(), endpoint)
		})
	}
}

func TestWorkloadIdentityRejectsRedirects(t *testing.T) {
	var redirected atomic.Bool
	mux := http.NewServeMux()
	mux.Handle("/oauth/token", http.RedirectHandler("/elsewhere", http.StatusTemporaryRedirect))
	mux.HandleFunc("/elsewhere", func(w http.ResponseWriter, _ *http.Request) {
		redirected.Store(true)
		_, _ = io.WriteString(w, `{"access_token":"iam","token_type":"Bearer","expires_in":3600}`)
	})
	server := httptest.NewTLSServer(mux)
	t.Cleanup(server.Close)
	_, err := exchangeToken(t.Context(), server.Client().Transport, server.URL+"/oauth/token", "test-jwt", "cloud-sa")
	require.ErrorContains(t, err, "HTTP 307")
	require.False(t, redirected.Load())
}

func TestWorkloadIdentityExpiryUsesWallClock(t *testing.T) {
	transport := roundTripFunc(func(*http.Request) (*http.Response, error) {
		body := `{"access_token":"iam","token_type":"Bearer","expires_in":3600}`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	token, err := exchangeToken(t.Context(), transport, defaultTokenExchangeURL, "test-jwt", "cloud-sa")
	require.NoError(t, err)
	require.Equal(t, token.ExpiresAt.Round(0), token.ExpiresAt, "expiry must not carry a monotonic clock reading")
}

func TestWorkloadIdentityExchangeErrors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		wantErr string
	}{
		{
			name:    "missing federated credential",
			status:  http.StatusUnauthorized,
			body:    `{"error":"invalid_client","error_description":"No matching federated credentials for specified service account, issuer and external subject"}`,
			wantErr: "Yandex IAM token exchange returned HTTP 401: invalid_client: No matching federated credentials for specified service account, issuer and external subject",
		},
		{name: "error without description", status: http.StatusBadRequest, body: `{"error":"invalid_request"}`, wantErr: "Yandex IAM token exchange returned HTTP 400: invalid_request"},
		{name: "unknown error fields", status: http.StatusUnauthorized, body: `{"error":"invalid_client","subject_token":"sensitive-jwt","access_token":"private-token"}`, wantErr: "Yandex IAM token exchange returned HTTP 401: invalid_client"},
		{name: "empty error body", status: http.StatusUnauthorized, wantErr: "Yandex IAM token exchange returned HTTP 401"},
		{name: "malformed error body", status: http.StatusBadGateway, body: `{"error":"invalid_client","error_description":`, wantErr: "Yandex IAM token exchange returned HTTP 502"},
		{name: "missing error code", status: http.StatusBadRequest, body: `{"error_description":"description without error code","access_token":"private-token"}`, wantErr: "Yandex IAM token exchange returned HTTP 400"},
		{name: "oversized error body", status: http.StatusUnauthorized, body: `{"error":"invalid_client","error_description":"` + strings.Repeat("x", 8<<10) + `"}`, wantErr: "Yandex IAM token exchange returned HTTP 401"},
		{name: "IAM rejected JWT", status: http.StatusForbidden, body: "echo-of-sensitive-jwt", wantErr: "Yandex IAM token exchange returned HTTP 403"},
		{name: "malformed JSON", status: http.StatusOK, body: "not-json", wantErr: "invalid Yandex IAM token exchange response"},
		{name: "missing token", status: http.StatusOK, body: `{"expires_in":3600,"token_type":"Bearer"}`, wantErr: "invalid token or lifetime in Yandex IAM token exchange response"},
		{name: "expired token", status: http.StatusOK, body: `{"access_token":"private-token","token_type":"Bearer","expires_in":0}`, wantErr: "invalid token or lifetime in Yandex IAM token exchange response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.NewReader(tc.body)
			transport := roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(body)}, nil
			})
			_, err := exchangeToken(t.Context(), transport, defaultTokenExchangeURL, "sensitive-jwt", "cloud-sa")
			require.EqualError(t, err, tc.wantErr)
			require.NotContains(t, err.Error(), "sensitive-jwt")
			require.NotContains(t, err.Error(), "private-token")
			if tc.status != http.StatusOK {
				require.LessOrEqual(t, len(tc.body)-body.Len(), 4<<10, "error response read limit")
			}
		})
	}
}
