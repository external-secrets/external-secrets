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

// Package iamtokencreator obtains Yandex Cloud IAM tokens through workload identity federation.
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
	"slices"
	"strings"
	"time"

	"github.com/yandex-cloud/go-sdk/v2/credentials"
	authv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	kclient "sigs.k8s.io/controller-runtime/pkg/client"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esmeta "github.com/external-secrets/external-secrets/apis/meta/v1"
	"github.com/external-secrets/external-secrets/runtime/oidc"
)

const defaultTokenExchangeURL = "https://auth.yandex.cloud/oauth/token"

var _ credentials.NonExchangeableCredentials = (*WorkloadIdentity)(nil)

// WorkloadIdentity exchanges a Kubernetes service account token for an IAM token.
// The SDK calls IAMToken again once the previous token expires.
type WorkloadIdentity struct {
	kube           kclient.Client
	client         *http.Client
	serviceAccount types.NamespacedName
	audiences      []string
	cloudSA        string
	endpoint       string
}

// NewWorkloadIdentity creates credentials for the store's identity.
func NewWorkloadIdentity(
	kube kclient.Client,
	store esv1.GenericStore,
	auth *esv1.YandexWorkloadIdentity,
	transport http.RoundTripper,
) (*WorkloadIdentity, error) {
	endpoint, err := tokenExchangeURL(auth.TokenExchangeEndpoint)
	if err != nil {
		return nil, err
	}
	serviceAccount, err := serviceAccountName(store, auth.ServiceAccountRef)
	if err != nil {
		return nil, err
	}
	return &WorkloadIdentity{
		kube:           kube,
		client:         newTokenExchangeClient(transport),
		serviceAccount: serviceAccount,
		audiences:      auth.ServiceAccountRef.Audiences,
		cloudSA:        auth.IAMServiceAccountID,
		endpoint:       endpoint,
	}, nil
}

// ValidateWorkloadIdentity checks the identity fields and the service account namespace for the store kind.
func ValidateWorkloadIdentity(store esv1.GenericStore, auth *esv1.YandexWorkloadIdentity) error {
	ref := auth.ServiceAccountRef
	if auth.IAMServiceAccountID == "" || ref.Name == "" {
		return errors.New("Yandex auth.workloadIdentity requires iamServiceAccountID and serviceAccountRef.name")
	}
	if len(ref.Audiences) == 0 || slices.Contains(ref.Audiences, "") {
		return errors.New("Yandex auth.workloadIdentity requires non-empty serviceAccountRef.audiences")
	}
	if _, err := tokenExchangeURL(auth.TokenExchangeEndpoint); err != nil {
		return err
	}
	_, err := serviceAccountName(store, ref)
	return err
}

// YandexCloudAPICredentials marks WorkloadIdentity as SDK credentials.
func (*WorkloadIdentity) YandexCloudAPICredentials() {}

// IAMToken requests a fresh Kubernetes service account token and exchanges it for an IAM token.
func (c *WorkloadIdentity) IAMToken(ctx context.Context) (*credentials.CredentialsToken, error) {
	subjectToken, err := requestServiceAccountToken(ctx, c.kube, c.serviceAccount, c.audiences)
	if err != nil {
		return nil, err
	}
	return c.exchange(ctx, subjectToken)
}

// exchange exchanges the Kubernetes JWT as specified by https://yandex.cloud/en/docs/iam/operations/wlif/setup-wlif.
func (c *WorkloadIdentity) exchange(ctx context.Context, subjectToken string) (*credentials.CredentialsToken, error) {
	form := url.Values{
		"grant_type":           {"urn:ietf:params:oauth:grant-type:token-exchange"},
		"subject_token_type":   {"urn:ietf:params:oauth:token-type:id_token"},
		"requested_token_type": {"urn:ietf:params:oauth:token-type:access_token"},
		"subject_token":        {subjectToken},
		"audience":             {c.cloudSA},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, strings.NewReader(form.Encode()))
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
	return parseTokenExchangeResponse(resp.Body)
}

func parseTokenExchangeResponse(body io.Reader) (*credentials.CredentialsToken, error) {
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
	return &credentials.CredentialsToken{Token: result.AccessToken, ExpiresAt: time.Now().Round(0).Add(time.Duration(result.ExpiresIn) * time.Second)}, nil
}

func serviceAccountName(store esv1.GenericStore, ref esmeta.ServiceAccountSelector) (types.NamespacedName, error) {
	name := types.NamespacedName{Name: ref.Name, Namespace: store.GetNamespace()}
	if store.GetKind() == esv1.ClusterSecretStoreKind {
		if ref.Namespace == nil || *ref.Namespace == "" {
			return types.NamespacedName{}, errors.New("Yandex auth.workloadIdentity requires serviceAccountRef.namespace for ClusterSecretStore")
		}
		name.Namespace = *ref.Namespace
	} else if ref.Namespace != nil && *ref.Namespace != store.GetNamespace() {
		return types.NamespacedName{}, errors.New("Yandex auth.workloadIdentity must reference a service account in the SecretStore namespace")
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

func tokenExchangeURL(endpoint string) (string, error) {
	if endpoint == "" {
		return defaultTokenExchangeURL, nil
	}
	u, err := url.Parse("https://" + endpoint)
	if err != nil || u.Host != endpoint || u.Hostname() == "" || u.Port() == "" {
		return "", errors.New("Yandex auth.workloadIdentity.tokenExchangeEndpoint must be host:port")
	}
	u.Path = "/oauth/token"
	return u.String(), nil
}

func newTokenExchangeClient(transport http.RoundTripper) *http.Client {
	return &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
