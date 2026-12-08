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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	authv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	kclient "sigs.k8s.io/controller-runtime/pkg/client"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esmeta "github.com/external-secrets/external-secrets/apis/meta/v1"
	"github.com/external-secrets/external-secrets/runtime/esutils"
	"github.com/external-secrets/external-secrets/runtime/oidc"
)

const (
	tokenExchangeEndpointEnv   = "YANDEX_TOKEN_EXCHANGE_ENDPOINT"
	tokenExchangeServerNameEnv = "YANDEX_TOKEN_EXCHANGE_SERVER_NAME"
	defaultTokenExchangeURL    = "https://auth.yandex.cloud/oauth/token"
)

func newTokenExchangeClient() (*http.Client, error) {
	client := &http.Client{
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	serverName := os.Getenv(tokenExchangeServerNameEnv)
	if serverName == "" {
		return client, nil
	}
	transport, err := esutils.CloneDefaultHTTPTransport()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", tokenExchangeServerNameEnv, err)
	}
	client.Transport = configureTokenExchangeTransport(transport, serverName)
	return client, nil
}

// configureTokenExchangeTransport takes ownership of transport.
func configureTokenExchangeTransport(transport *http.Transport, serverName string) http.RoundTripper {
	if serverName == "" {
		return transport
	}
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	transport.TLSClientConfig.ServerName = serverName
	if transport.Proxy == nil {
		return transport
	}
	proxies := &exchangeProxyTransport{
		Transport:   transport,
		httpsProxy:  transport.Clone(),
		selectProxy: transport.Proxy,
	}
	// Select the proxy once per request, using the configured endpoint URL for NO_PROXY.
	transport.Proxy = func(req *http.Request) (*url.URL, error) {
		proxy, _ := req.Context().Value(exchangeProxyKey{}).(*url.URL)
		return proxy, nil
	}
	proxies.httpsProxy.Proxy = transport.Proxy
	proxies.httpsProxy.DialTLSContext = proxies.dialTLSProxy
	return proxies
}

type exchangeProxyKey struct{}

type exchangeProxyTransport struct {
	*http.Transport
	httpsProxy  *http.Transport
	selectProxy func(*http.Request) (*url.URL, error)
}

func (t *exchangeProxyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	proxy, err := t.selectProxy(req)
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	transport := t.Transport
	if proxy != nil && proxy.Scheme == "https" {
		transport = t.httpsProxy
	}
	return transport.RoundTrip(req.WithContext(context.WithValue(req.Context(), exchangeProxyKey{}, proxy)))
}

// Dial the outer TLS connection using the proxy's certificate name. net/http then
// sends CONNECT to the original target and handles its TLS with the IAM server name.
func (t *exchangeProxyTransport) dialTLSProxy(ctx context.Context, network, addr string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	dial := t.httpsProxy.DialContext
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	conn, err := dial(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	config := t.httpsProxy.TLSClientConfig.Clone()
	config.ServerName = host
	// net/http sends the CONNECT request using HTTP/1.1 on this connection.
	config.NextProtos = []string{"http/1.1"}
	if timeout := t.httpsProxy.TLSHandshakeTimeout; timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	secured := tls.Client(conn, config)
	if err := secured.HandshakeContext(ctx); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return secured, nil
}

func (t *exchangeProxyTransport) CloseIdleConnections() {
	t.Transport.CloseIdleConnections()
	t.httpsProxy.CloseIdleConnections()
}

func tokenExchangeEndpoint() (string, error) {
	raw := os.Getenv(tokenExchangeEndpointEnv)
	if raw == "" {
		return defaultTokenExchangeURL, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return "", fmt.Errorf("%s must be an absolute HTTPS URL without user information or a fragment", tokenExchangeEndpointEnv)
	}
	return raw, nil
}

type workloadIdentityKey struct {
	storeUID     types.UID
	storeName    string
	kubernetesSA types.NamespacedName
	cloudSA      string
	audiences    string
	endpoint     string
}

func validateWorkloadIdentity(store esv1.GenericStore, auth esv1.YandexAuth) error {
	if auth.AuthorizedKey != (esmeta.SecretKeySelector{}) {
		return errors.New("Yandex auth.jwt and authorizedKeySecretRef are mutually exclusive")
	}
	ref := auth.WorkloadIdentity.ServiceAccountRef
	if auth.WorkloadIdentity.YandexCloudServiceAccountID == "" || ref.Name == "" {
		return errors.New("Yandex auth.jwt requires yandexCloudServiceAccountID and serviceAccountRef.name")
	}
	if len(ref.Audiences) == 0 || slices.Contains(ref.Audiences, "") {
		return errors.New("Yandex auth.jwt requires non-empty serviceAccountRef.audiences")
	}
	if store.GetKind() == esv1.ClusterSecretStoreKind {
		if ref.Namespace == nil || *ref.Namespace == "" {
			return errors.New("Yandex auth.jwt requires serviceAccountRef.namespace for ClusterSecretStore")
		}
	} else if ref.Namespace != nil && *ref.Namespace != store.GetNamespace() {
		return errors.New("Yandex auth.jwt must reference a service account in the SecretStore namespace")
	}
	return nil
}

func (p *YandexCloudProvider) workloadIdentityToken(ctx context.Context, kube kclient.Client, store esv1.GenericStore, auth *esv1.YandexWorkloadIdentityAuth) (*IamToken, error) {
	if p.exchangeClientErr != nil {
		return nil, p.exchangeClientErr
	}
	endpoint, err := tokenExchangeEndpoint()
	if err != nil {
		return nil, err
	}
	serviceAccount := types.NamespacedName{
		Name:      auth.ServiceAccountRef.Name,
		Namespace: store.GetNamespace(),
	}
	if store.GetKind() == esv1.ClusterSecretStoreKind {
		serviceAccount.Namespace = *auth.ServiceAccountRef.Namespace
	}
	// Recheck Kubernetes access to this identity even when an IAM token is cached.
	subjectToken, err := requestServiceAccountToken(ctx, kube, serviceAccount, auth.ServiceAccountRef.Audiences)
	if err != nil {
		return nil, err
	}
	key := workloadIdentityKey{
		storeUID:     store.GetUID(),
		storeName:    store.GetNamespacedName(),
		kubernetesSA: serviceAccount,
		cloudSA:      auth.YandexCloudServiceAccountID,
		audiences:    fmt.Sprintf("%q", auth.ServiceAccountRef.Audiences),
		endpoint:     endpoint,
	}
	return p.cachedIAMToken(ctx, iamTokenKey{workloadIdentity: key}, func() (*IamToken, error) {
		return p.exchangeToken(ctx, endpoint, subjectToken, auth.YandexCloudServiceAccountID)
	})
}

func requestServiceAccountToken(ctx context.Context, kube kclient.Client, serviceAccount types.NamespacedName, audiences []string) (string, error) {
	sa := &corev1.ServiceAccount{Name: serviceAccount.Name, Namespace: serviceAccount.Namespace}
	req := &authv1.TokenRequest{
		Namespace: serviceAccount.Namespace,
		Spec: authv1.TokenRequestSpec{
			Audiences:         audiences,
			ExpirationSeconds: new(int64(oidc.DefaultTokenTTL)),
		},
	}
	if err := kube.SubResource("token").Create(ctx, sa, req); err != nil {
		return "", fmt.Errorf("request token for service account %s/%s: %w", serviceAccount.Namespace, serviceAccount.Name, err)
	}
	if req.Status.Token == "" {
		return "", errors.New("Kubernetes returned an empty service account token")
	}
	return req.Status.Token, nil
}

// Exchange a Kubernetes JWT as specified by https://yandex.cloud/en/docs/iam/operations/wlif/setup-wlif.
func (p *YandexCloudProvider) exchangeToken(ctx context.Context, endpoint, subjectToken, serviceAccountID string) (*IamToken, error) {
	form := url.Values{
		"grant_type":           {"urn:ietf:params:oauth:grant-type:token-exchange"},
		"subject_token_type":   {"urn:ietf:params:oauth:token-type:id_token"},
		"requested_token_type": {"urn:ietf:params:oauth:token-type:access_token"},
		"subject_token":        {subjectToken},
		"audience":             {serviceAccountID},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := p.exchangeClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Yandex IAM token exchange: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		message := fmt.Sprintf("Yandex IAM token exchange returned HTTP %d", resp.StatusCode)
		var result struct {
			Error            string `json:"error"`
			ErrorDescription string `json:"error_description"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&result); err == nil && result.Error != "" {
			message += ": " + result.Error
			if result.ErrorDescription != "" {
				message += ": " + result.ErrorDescription
			}
		}
		return nil, errors.New(message)
	}
	return p.parseTokenExchangeResponse(resp.Body)
}

func (p *YandexCloudProvider) parseTokenExchangeResponse(body io.Reader) (*IamToken, error) {
	var result struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.NewDecoder(io.LimitReader(body, 1<<20)).Decode(&result); err != nil {
		return nil, errors.New("invalid Yandex IAM token exchange response")
	}
	if result.AccessToken == "" || !strings.EqualFold(result.TokenType, "Bearer") ||
		result.ExpiresIn <= 0 || result.ExpiresIn > math.MaxInt64/int64(time.Second) {
		return nil, errors.New("invalid token or lifetime in Yandex IAM token exchange response")
	}
	return &IamToken{Token: result.AccessToken, ExpiresAt: p.clock.CurrentTime().Add(time.Duration(result.ExpiresIn) * time.Second)}, nil
}
