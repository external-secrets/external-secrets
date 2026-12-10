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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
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
	"github.com/external-secrets/external-secrets/providers/v1/yandex/common/clock"
	"github.com/external-secrets/external-secrets/runtime/oidc"
)

const (
	tokenExchangeEndpointEnv = "YANDEX_TOKEN_EXCHANGE_ENDPOINT"
	defaultTokenExchangeURL  = "https://auth.yandex.cloud/oauth/token"
)

var _ Creator = (*WorkloadIdentity)(nil)

// WorkloadIdentity exchanges a Kubernetes service account token for an IAM token.
type WorkloadIdentity struct {
	clock        clock.Clock
	client       *http.Client
	key          workloadIdentityKey
	subjectToken string
}

type workloadIdentityKey struct {
	storeUID     types.UID
	storeName    string
	kubernetesSA types.NamespacedName
	cloudSA      string
	audiences    string
	endpoint     string
}

// NewWorkloadIdentity requests a Kubernetes service account token for the store's identity.
func NewWorkloadIdentity(
	ctx context.Context,
	kube kclient.Client,
	store esv1.GenericStore,
	auth *esv1.YandexWorkloadIdentityAuth,
	clk clock.Clock,
	transport http.RoundTripper,
) (*WorkloadIdentity, error) {
	endpoint, err := tokenExchangeEndpoint()
	if err != nil {
		return nil, err
	}
	serviceAccount, err := serviceAccountName(store, auth.ServiceAccountRef)
	if err != nil {
		return nil, err
	}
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
	return &WorkloadIdentity{clock: clk, client: newTokenExchangeClient(transport), key: key, subjectToken: subjectToken}, nil
}

// ValidateWorkloadIdentity checks the identity fields and the service account namespace for the store kind.
func ValidateWorkloadIdentity(store esv1.GenericStore, auth *esv1.YandexWorkloadIdentityAuth) error {
	ref := auth.ServiceAccountRef
	if auth.YandexCloudServiceAccountID == "" || ref.Name == "" {
		return errors.New("Yandex auth.jwt requires yandexCloudServiceAccountID and serviceAccountRef.name")
	}
	if len(ref.Audiences) == 0 || slices.Contains(ref.Audiences, "") {
		return errors.New("Yandex auth.jwt requires non-empty serviceAccountRef.audiences")
	}
	_, err := serviceAccountName(store, ref)
	return err
}

// CacheKey identifies the store, both service accounts, the audiences, and the exchange endpoint.
func (c *WorkloadIdentity) CacheKey() CacheKey {
	return c.key
}

// Create exchanges the Kubernetes JWT as specified by https://yandex.cloud/en/docs/iam/operations/wlif/setup-wlif.
func (c *WorkloadIdentity) Create(ctx context.Context) (*Token, error) {
	form := url.Values{
		"grant_type":           {"urn:ietf:params:oauth:grant-type:token-exchange"},
		"subject_token_type":   {"urn:ietf:params:oauth:token-type:id_token"},
		"requested_token_type": {"urn:ietf:params:oauth:token-type:access_token"},
		"subject_token":        {c.subjectToken},
		"audience":             {c.key.cloudSA},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.key.endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.client.Do(req)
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
	return c.parseTokenExchangeResponse(resp.Body)
}

func (c *WorkloadIdentity) parseTokenExchangeResponse(body io.Reader) (*Token, error) {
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
	return &Token{Token: result.AccessToken, ExpiresAt: c.clock.CurrentTime().Add(time.Duration(result.ExpiresIn) * time.Second)}, nil
}

func (k workloadIdentityKey) String() string {
	return fmt.Sprintf("workload identity of store %s: Kubernetes service account %s, audiences %s, Yandex Cloud service account %s",
		k.storeName, k.kubernetesSA, k.audiences, k.cloudSA)
}

func serviceAccountName(store esv1.GenericStore, ref esmeta.ServiceAccountSelector) (types.NamespacedName, error) {
	name := types.NamespacedName{Name: ref.Name, Namespace: store.GetNamespace()}
	if store.GetKind() == esv1.ClusterSecretStoreKind {
		if ref.Namespace == nil || *ref.Namespace == "" {
			return types.NamespacedName{}, errors.New("Yandex auth.jwt requires serviceAccountRef.namespace for ClusterSecretStore")
		}
		name.Namespace = *ref.Namespace
	} else if ref.Namespace != nil && *ref.Namespace != store.GetNamespace() {
		return types.NamespacedName{}, errors.New("Yandex auth.jwt must reference a service account in the SecretStore namespace")
	}
	return name, nil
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

func newTokenExchangeClient(transport http.RoundTripper) *http.Client {
	return &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
