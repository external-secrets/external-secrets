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

package ydxcommon

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/http/httpproxy"
	authv1 "k8s.io/api/authentication/v1"
	certutil "k8s.io/client-go/util/cert"
	kclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esmeta "github.com/external-secrets/external-secrets/apis/meta/v1"
	"github.com/external-secrets/external-secrets/providers/v1/yandex/common/clock"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestWorkloadIdentityToken(t *testing.T) {
	t.Setenv(tokenExchangeEndpointEnv, "")
	wantEndpoint := "https://auth.yandex.cloud/oauth/token"
	store := &esv1.SecretStore{Name: "store", Namespace: "app"}
	auth := &esv1.YandexWorkloadIdentityAuth{
		YandexCloudServiceAccountID: "cloud-sa",
		ServiceAccountRef:           esmeta.ServiceAccountSelector{Name: "reader", Audiences: []string{"eso"}},
	}
	allowed := true
	kube := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		SubResourceCreate: func(_ context.Context, _ kclient.Client, sub string, sa, body kclient.Object, _ ...kclient.SubResourceCreateOption) error {
			require.Equal(t, "token", sub)
			require.Equal(t, "reader", sa.GetName())
			require.Equal(t, "app", sa.GetNamespace())
			req := body.(*authv1.TokenRequest)
			require.Equal(t, sa.GetNamespace(), req.Namespace)
			require.Equal(t, auth.ServiceAccountRef.Audiences, req.Spec.Audiences)
			if !allowed {
				return errors.New("forbidden")
			}
			req.Status.Token = "jwt+test"
			return nil
		},
	}).Build()
	now := clock.NewFakeClock()
	exchanges := 0
	p := &YandexCloudProvider{clock: now, iamTokenMap: make(map[iamTokenKey]*IamToken)}
	p.exchangeClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		require.Equal(t, wantEndpoint, req.URL.String())
		require.Equal(t, http.MethodPost, req.Method)
		require.Equal(t, "application/x-www-form-urlencoded", req.Header.Get("Content-Type"))
		require.NoError(t, req.ParseForm())
		require.Equal(t, "jwt+test", req.PostForm.Get("subject_token"))
		require.Equal(t, auth.YandexCloudServiceAccountID, req.PostForm.Get("audience"))
		require.Equal(t, "urn:ietf:params:oauth:grant-type:token-exchange", req.PostForm.Get("grant_type"))
		require.Equal(t, "urn:ietf:params:oauth:token-type:id_token", req.PostForm.Get("subject_token_type"))
		require.Equal(t, "urn:ietf:params:oauth:token-type:access_token", req.PostForm.Get("requested_token_type"))
		exchanges++
		body := fmt.Sprintf(`{"access_token":"iam-%d","token_type":"Bearer","expires_in":3600}`, exchanges)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	get := func(want string) {
		t.Helper()
		token, err := p.workloadIdentityToken(t.Context(), kube, store, auth)
		require.NoError(t, err)
		require.Equal(t, want, token.Token)
	}
	get("iam-1")
	get("iam-1")
	allowed = false
	_, err := p.workloadIdentityToken(t.Context(), kube, store, auth)
	require.ErrorContains(t, err, "forbidden")
	allowed = true
	now.AddDuration(time.Hour)
	get("iam-2")
	auth.ServiceAccountRef.Audiences = []string{"other"}
	get("iam-3")
	store.Name = "another-store"
	get("iam-4")
	auth.YandexCloudServiceAccountID = "other-cloud-sa"
	get("iam-5")
	wantEndpoint = "https://kz.auth.yandex.cloud/oauth/token"
	t.Setenv(tokenExchangeEndpointEnv, wantEndpoint)
	get("iam-6")
	get("iam-6")
}

func TestWorkloadIdentityInvalidEndpoint(t *testing.T) {
	for name, endpoint := range map[string]string{
		"http":           "http://iam.example.com/oauth/token",
		"relative URL":   "/oauth/token",
		"missing host":   "https:///oauth/token",
		"credentials":    "https://user:password@iam.example.com/oauth/token",
		"fragment":       "https://iam.example.com/oauth/token#fragment",
		"malformed port": "https://iam.example.com:bad/oauth/token",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(tokenExchangeEndpointEnv, endpoint)
			_, err := tokenExchangeEndpoint()
			require.ErrorContains(t, err, tokenExchangeEndpointEnv)
			require.NotContains(t, err.Error(), endpoint)
		})
	}
}

func TestTokenExchangeClient(t *testing.T) {
	t.Setenv(tokenExchangeServerNameEnv, "")
	client, err := newTokenExchangeClient()
	require.NoError(t, err)
	require.Nil(t, client.Transport)
	require.Equal(t, 10*time.Second, client.Timeout)

	var receivedName atomic.Value
	server := httptest.NewUnstartedServer(http.NotFoundHandler())
	server.TLS = &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			receivedName.Store(hello.ServerName)
			return nil, errors.New("stop after observing the TLS client hello")
		},
	}
	server.StartTLS()
	t.Cleanup(server.Close)

	const serverName = "iam.example.test"
	t.Setenv(tokenExchangeServerNameEnv, serverName)
	client, err = newTokenExchangeClient()
	require.NoError(t, err)
	t.Cleanup(client.CloseIdleConnections)
	provider := &YandexCloudProvider{exchangeClient: client}
	_, err = provider.exchangeToken(t.Context(), server.URL, "test-jwt", "cloud-sa")
	require.Error(t, err)
	require.Equal(t, serverName, receivedName.Load())
}

func TestTokenExchangeTLSServerName(t *testing.T) {
	t.Setenv(tokenExchangeServerNameEnv, "")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS.ServerName != "example.com" || !strings.HasPrefix(r.Host, "localhost:") {
			http.Error(w, "unexpected TLS server name or HTTP Host", http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"access_token":"iam-token","token_type":"Bearer","expires_in":3600}`)
	}))
	t.Cleanup(server.Close)

	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)
	endpoint.Host = net.JoinHostPort("localhost", endpoint.Port())
	endpoint.Path = "/oauth/token"

	// httptest's certificate covers example.com and the loopback IP, but not localhost.
	base := server.Client().Transport.(*http.Transport)
	for _, tc := range []struct {
		name, serverName, mismatch string
	}{
		{name: "verify endpoint hostname", mismatch: "localhost"},
		{name: "verify configured name", serverName: "example.com"},
		{name: "reject wrong name", serverName: "wrong.example.invalid", mismatch: "wrong.example.invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, err := newTokenExchangeClient()
			require.NoError(t, err)
			client.Transport = configureTokenExchangeTransport(base.Clone(), tc.serverName)
			t.Cleanup(client.CloseIdleConnections)
			provider := &YandexCloudProvider{clock: clock.NewFakeClock(), exchangeClient: client}
			token, err := provider.exchangeToken(t.Context(), endpoint.String(), "test-jwt", "cloud-sa")
			if tc.mismatch != "" {
				var mismatch x509.HostnameError
				require.ErrorAs(t, err, &mismatch)
				require.Equal(t, tc.mismatch, mismatch.Host)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "iam-token", token.Token)
		})
	}
}

func TestTokenExchangeHTTPSProxy(t *testing.T) {
	t.Setenv(tokenExchangeServerNameEnv, "")
	const (
		endpointHost = "endpoint.invalid:9443"
		proxyName    = "proxy.example.test"
	)
	endpoint := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != endpointHost || r.TLS.ServerName != "example.com" || r.Header.Get("Proxy-Authorization") != "" {
			http.Error(w, "unexpected tunneled request", http.StatusBadRequest)
			return
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/oauth/token", http.StatusTemporaryRedirect)
			return
		}
		_, _ = io.WriteString(w, `{"access_token":"test-iam","token_type":"Bearer","expires_in":3600}`)
	}))
	t.Cleanup(endpoint.Close)

	var connectRequests atomic.Int32
	proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connectRequests.Add(1)
		if r.Method != http.MethodConnect || r.Host != endpointHost || r.TLS.ServerName != proxyName ||
			r.Header.Get("Proxy-Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte("user:pass")) {
			http.Error(w, "unexpected proxy request", http.StatusBadRequest)
			return
		}
		upstream, err := net.Dial("tcp", endpoint.Listener.Addr().String())
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = upstream.Close() }()
		downstream, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = downstream.Close() }()
		if _, err = io.WriteString(downstream, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			t.Error(err)
			return
		}
		go func() {
			_, _ = io.Copy(upstream, downstream)
			_ = upstream.Close()
		}()
		_, _ = io.Copy(downstream, upstream)
	}))
	certPEM, keyPEM, err := certutil.GenerateSelfSignedCertKey(proxyName, nil, nil)
	require.NoError(t, err)
	keyPair, err := tls.X509KeyPair(certPEM, keyPEM)
	require.NoError(t, err)
	proxy.TLS = &tls.Config{Certificates: []tls.Certificate{keyPair}, MinVersion: tls.VersionTLS12}
	proxy.StartTLS()
	t.Cleanup(proxy.Close)

	for _, tc := range []struct {
		name, proxyHost, iamName, noProxy, mismatch string
		wantCONNECT, redirect                       bool
	}{
		{name: "independent certificates", proxyHost: proxyName, iamName: "example.com", wantCONNECT: true},
		{name: "proxy hostname verified", proxyHost: "wrong-proxy.invalid", iamName: "example.com", mismatch: "wrong-proxy.invalid"},
		{name: "IAM hostname verified", proxyHost: proxyName, iamName: "wrong-iam.invalid", mismatch: "wrong-iam.invalid", wantCONNECT: true},
		{name: "NO_PROXY uses endpoint hostname", proxyHost: proxyName, iamName: "example.com", noProxy: "endpoint.invalid"},
		{name: "redirect is not followed", proxyHost: proxyName, iamName: "example.com", wantCONNECT: true, redirect: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := endpoint.Client().Transport.(*http.Transport).Clone()
			base.TLSClientConfig.RootCAs = base.TLSClientConfig.RootCAs.Clone()
			require.True(t, base.TLSClientConfig.RootCAs.AppendCertsFromPEM(certPEM))
			proxyAddr := net.JoinHostPort(tc.proxyHost, "8443")
			// ProxyFromEnvironment caches its first configuration process-wide.
			t.Setenv("HTTPS_PROXY", "https://user:pass@"+proxyAddr)
			t.Setenv("NO_PROXY", tc.noProxy)
			t.Setenv("no_proxy", "")
			proxyFor := httpproxy.FromEnvironment().ProxyFunc()
			base.Proxy = func(r *http.Request) (*url.URL, error) { return proxyFor(r.URL) }
			base.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
				switch address {
				case proxyAddr:
					address = proxy.Listener.Addr().String()
				case endpointHost:
					address = endpoint.Listener.Addr().String()
				default:
					return nil, fmt.Errorf("unexpected dial address %s", address)
				}
				return (&net.Dialer{}).DialContext(ctx, network, address)
			}
			client, err := newTokenExchangeClient()
			require.NoError(t, err)
			client.Transport = configureTokenExchangeTransport(base, tc.iamName)
			t.Cleanup(client.CloseIdleConnections)
			before := connectRequests.Load()
			provider := &YandexCloudProvider{clock: clock.NewFakeClock(), exchangeClient: client}
			path := "/oauth/token"
			if tc.redirect {
				path = "/redirect"
			}
			token, err := provider.exchangeToken(t.Context(), "https://"+endpointHost+path, "test-jwt", "cloud-sa")
			switch {
			case tc.redirect:
				require.ErrorContains(t, err, "HTTP 307")
			case tc.mismatch != "":
				var mismatch x509.HostnameError
				require.ErrorAs(t, err, &mismatch)
				require.Equal(t, tc.mismatch, mismatch.Host)
			default:
				require.NoError(t, err)
				require.Equal(t, "test-iam", token.Token)
			}
			require.Equal(t, tc.wantCONNECT, connectRequests.Load() > before)
		})
	}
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
			p := &YandexCloudProvider{exchangeClient: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(body)}, nil
			})}}
			_, err := p.exchangeToken(t.Context(), defaultTokenExchangeURL, "sensitive-jwt", "cloud-sa")
			require.EqualError(t, err, tc.wantErr)
			require.NotContains(t, err.Error(), "sensitive-jwt")
			require.NotContains(t, err.Error(), "private-token")
			if tc.status != http.StatusOK {
				require.LessOrEqual(t, len(tc.body)-body.Len(), 4<<10, "error response read limit")
			}
		})
	}
}

func TestWorkloadIdentityValidation(t *testing.T) {
	workloadIdentity := &esv1.YandexWorkloadIdentityAuth{
		YandexCloudServiceAccountID: "cloud-sa",
		ServiceAccountRef:           esmeta.ServiceAccountSelector{Name: "reader", Audiences: []string{"eso"}},
	}
	namespaced := &esv1.SecretStore{Name: "store", Namespace: "app"}
	cluster := &esv1.ClusterSecretStore{}
	for _, tc := range []struct {
		name      string
		store     esv1.GenericStore
		namespace *string
		key       esmeta.SecretKeySelector
		wantErr   string
	}{
		{name: "namespaced store", store: namespaced},
		{name: "own namespace", store: namespaced, namespace: new("app")},
		{name: "cross-namespace reference", store: namespaced, namespace: new("other"), wantErr: "SecretStore namespace"},
		{name: "cluster store without namespace", store: cluster, wantErr: "requires serviceAccountRef.namespace"},
		{name: "cluster store with namespace", store: cluster, namespace: new("app")},
		{name: "conflicting authentication", store: namespaced, key: esmeta.SecretKeySelector{Name: "key"}, wantErr: "mutually exclusive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auth := esv1.YandexAuth{WorkloadIdentity: workloadIdentity.DeepCopy(), AuthorizedKey: tc.key}
			auth.WorkloadIdentity.ServiceAccountRef.Namespace = tc.namespace
			err := validateWorkloadIdentity(tc.store, auth)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}
