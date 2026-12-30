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
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"
	authv1 "k8s.io/api/authentication/v1"
	kclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esmeta "github.com/external-secrets/external-secrets/apis/meta/v1"
	"github.com/external-secrets/external-secrets/providers/v1/yandex/common/clock"
	"github.com/external-secrets/external-secrets/providers/v1/yandex/common/iamtokencreator"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestWorkloadIdentityToken(t *testing.T) {
	wantEndpoint := "https://auth.yandex.cloud/oauth/token"
	store := &esv1.SecretStore{Name: "store", Namespace: "app"}
	auth := &esv1.YandexWorkloadIdentity{
		IAMServiceAccountID: "cloud-sa",
		ServiceAccountRef:   esmeta.ServiceAccountSelector{Name: "reader", Audiences: []string{"eso"}},
	}
	allowed := true
	kube := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		SubResourceCreate: func(_ context.Context, _ kclient.Client, sub string, sa, body kclient.Object, _ ...kclient.SubResourceCreateOption) error {
			require.Equal(t, "token", sub)
			require.Equal(t, auth.ServiceAccountRef.Name, sa.GetName())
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
	tokens := newIAMTokenCache(logr.Discard(), now)
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		require.Equal(t, wantEndpoint, req.URL.String())
		require.Equal(t, http.MethodPost, req.Method)
		require.Equal(t, "application/x-www-form-urlencoded", req.Header.Get("Content-Type"))
		require.NoError(t, req.ParseForm())
		require.Equal(t, "jwt+test", req.PostForm.Get("subject_token"))
		require.Equal(t, auth.IAMServiceAccountID, req.PostForm.Get("audience"))
		require.Equal(t, "urn:ietf:params:oauth:grant-type:token-exchange", req.PostForm.Get("grant_type"))
		require.Equal(t, "urn:ietf:params:oauth:token-type:id_token", req.PostForm.Get("subject_token_type"))
		require.Equal(t, "urn:ietf:params:oauth:token-type:access_token", req.PostForm.Get("requested_token_type"))
		exchanges++
		body := fmt.Sprintf(`{"access_token":"iam-%d","token_type":"Bearer","expires_in":3600}`, exchanges)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	var ca []byte
	workloadIdentityToken := func() (*IamToken, error) {
		creator, err := iamtokencreator.NewWorkloadIdentity(t.Context(), kube, store, auth, now, transport, ca)
		if err != nil {
			return nil, err
		}
		return tokens.getOrCreate(t.Context(), creator)
	}
	get := func(want string) {
		t.Helper()
		token, err := workloadIdentityToken()
		require.NoError(t, err)
		require.Equal(t, want, token.Token)
	}
	get("iam-1")
	get("iam-1")
	allowed = false
	_, err := workloadIdentityToken()
	require.ErrorContains(t, err, "forbidden")
	allowed = true
	now.AddDuration(time.Hour)
	get("iam-2")
	auth.ServiceAccountRef.Audiences = []string{"other"}
	get("iam-3")
	store.Name = "another-store"
	get("iam-3")
	auth.ServiceAccountRef.Name = "writer"
	get("iam-4")
	auth.IAMServiceAccountID = "other-cloud-sa"
	get("iam-5")
	wantEndpoint = "https://kz.auth.yandex.cloud:443/oauth/token"
	auth.TokenExchangeEndpoint = "kz.auth.yandex.cloud:443"
	get("iam-6")
	get("iam-6")
	ca = []byte("other")
	get("iam-7")
	get("iam-7")
}

func TestWorkloadIdentityValidation(t *testing.T) {
	workloadIdentity := &esv1.YandexWorkloadIdentity{
		IAMServiceAccountID: "cloud-sa",
		ServiceAccountRef:   esmeta.ServiceAccountSelector{Name: "reader", Audiences: []string{"eso"}},
	}
	namespaced := &esv1.SecretStore{Name: "store", Namespace: "app"}
	cluster := &esv1.ClusterSecretStore{}
	for _, tc := range []struct {
		name      string
		store     esv1.GenericStore
		namespace *string
		key       esmeta.SecretKeySelector
		endpoint  string
		wantErr   string
	}{
		{name: "namespaced store", store: namespaced},
		{name: "own namespace", store: namespaced, namespace: new("app")},
		{name: "cross-namespace reference", store: namespaced, namespace: new("other"), wantErr: "SecretStore namespace"},
		{name: "cluster store without namespace", store: cluster, wantErr: "requires serviceAccountRef.namespace"},
		{name: "cluster store with namespace", store: cluster, namespace: new("app")},
		{name: "conflicting authentication", store: namespaced, key: esmeta.SecretKeySelector{Name: "key"}, wantErr: "mutually exclusive"},
		{name: "exchange endpoint", store: namespaced, endpoint: "oauth.example.com:9090"},
		{name: "exchange URL instead of endpoint", store: namespaced, endpoint: "https://oauth.example.com/oauth/token", wantErr: "tokenExchangeEndpoint must be host:port"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auth := esv1.YandexAuth{WorkloadIdentity: workloadIdentity.DeepCopy(), AuthorizedKey: tc.key}
			auth.WorkloadIdentity.ServiceAccountRef.Namespace = tc.namespace
			auth.WorkloadIdentity.TokenExchangeEndpoint = tc.endpoint
			p := &YandexCloudProvider{adaptInputFunc: func(esv1.GenericStore) (*SecretsClientInput, error) {
				return &SecretsClientInput{Auth: auth}, nil
			}}
			_, err := p.ValidateStore(tc.store)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}
