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

package webhook

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esmeta "github.com/external-secrets/external-secrets/apis/meta/v1"
)

func TestWebhookSecretStoreServiceAccountToken(t *testing.T) {
	const token = "header.payload.signature"
	tests := []struct {
		name              string
		storeKind         string
		storeNamespace    string
		referentNamespace string
		refNamespace      *string
		wantNamespace     string
	}{
		{
			name:              "SecretStore",
			storeKind:         esv1.SecretStoreKind,
			storeNamespace:    "target-namespace",
			referentNamespace: "target-namespace",
			wantNamespace:     "target-namespace",
		},
		{
			name:              "ClusterSecretStore uses the referent namespace",
			storeKind:         esv1.ClusterSecretStoreKind,
			referentNamespace: "target-namespace",
			wantNamespace:     "target-namespace",
		},
		{
			name:              "ClusterSecretStore uses an explicit namespace",
			storeKind:         esv1.ClusterSecretStoreKind,
			referentNamespace: "target-namespace",
			refNamespace:      new("service-account-namespace"),
			wantNamespace:     "service-account-namespace",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var requestBody string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Fatal(err)
				}
				requestBody = string(body)
				_, _ = w.Write([]byte("generated-secret"))
			}))
			defer server.Close()

			ref := esmeta.ServiceAccountSelector{
				Name:      "workload",
				Namespace: tt.refNamespace,
				Audiences: []string{"api.example.com"},
			}
			store := webhookServiceAccountStore(tt.storeKind, tt.storeNamespace, server.URL, ref)
			kube := fake.NewClientBuilder().WithObjects(&corev1.ServiceAccount{
				Name:      "workload",
				Namespace: tt.wantNamespace,
				Labels:    map[string]string{"external-secrets.io/type": "webhook"},
			}).Build()

			var gotRef esmeta.ServiceAccountSelector
			var gotNamespace string
			provider := &Provider{
				serviceAccountTokenFetchingIsEnabled: func() bool { return true },
				fetchServiceAccountToken: func(_ context.Context, ref esmeta.ServiceAccountSelector, namespace string) (string, error) {
					gotRef = ref
					gotNamespace = namespace
					return token, nil
				},
			}
			secretClient, err := provider.NewClient(context.Background(), store, kube, tt.referentNamespace)
			if err != nil {
				t.Fatal(err)
			}
			result, err := secretClient.GetSecret(context.Background(), esv1.ExternalSecretDataRemoteRef{Key: "key"})
			if err != nil {
				t.Fatal(err)
			}
			if string(result) != "generated-secret" {
				t.Fatalf("result = %q, want generated-secret", result)
			}
			if requestBody != `{"oidcToken":"header.payload.signature"}` {
				t.Fatalf("request body = %q", requestBody)
			}
			if gotRef.Name != ref.Name || len(gotRef.Audiences) != 1 || gotRef.Audiences[0] != ref.Audiences[0] {
				t.Fatalf("service account ref = %#v, want %#v", gotRef, ref)
			}
			if gotNamespace != tt.wantNamespace {
				t.Fatalf("namespace = %q, want %q", gotNamespace, tt.wantNamespace)
			}
		})
	}
}

func TestWebhookSecretStoreServiceAccountTokenValidation(t *testing.T) {
	tests := []struct {
		name      string
		storeKind string
		storeNS   string
		refNS     *string
		want      string
	}{
		{
			name:      "SecretStore rejects another namespace",
			storeKind: esv1.SecretStoreKind,
			storeNS:   "store-namespace",
			refNS:     new("other-namespace"),
			want:      "namespace should either be empty or match the namespace of the SecretStore",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := webhookServiceAccountStore(tt.storeKind, tt.storeNS, "https://example.com", esmeta.ServiceAccountSelector{Name: "workload", Namespace: tt.refNS})
			_, err := (&Provider{}).ValidateStore(store)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("ValidateStore() error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestWebhookSecretStoreServiceAccountTokenChecks(t *testing.T) {
	const namespace = "target-namespace"
	store := webhookServiceAccountStore(esv1.SecretStoreKind, namespace, "https://example.com", esmeta.ServiceAccountSelector{Name: "workload"})

	tests := []struct {
		name        string
		enabled     bool
		label       string
		fetchError  error
		want        string
		fetchCalled bool
	}{
		{
			name: "feature disabled",
			want: "serviceAccountRef requires --unsafe-allow-webhook-service-account-token-fetching",
		},
		{
			name:    "label missing",
			enabled: true,
			want:    `must have label "external-secrets.io/type=webhook"`,
		},
		{
			name:        "token request fails",
			enabled:     true,
			label:       "webhook",
			fetchError:  errors.New("token request failed"),
			want:        "failed to fetch service account token: token request failed",
			fetchCalled: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			labels := map[string]string{}
			if tt.label != "" {
				labels["external-secrets.io/type"] = tt.label
			}
			kube := fake.NewClientBuilder().WithObjects(&corev1.ServiceAccount{
				Name: "workload", Namespace: namespace, Labels: labels,
			}).Build()
			fetchCalled := false
			provider := &Provider{
				serviceAccountTokenFetchingIsEnabled: func() bool { return tt.enabled },
				fetchServiceAccountToken: func(context.Context, esmeta.ServiceAccountSelector, string) (string, error) {
					fetchCalled = true
					return "header.payload.signature", tt.fetchError
				},
			}
			_, err := provider.NewClient(context.Background(), store, kube, namespace)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("NewClient() error = %v, want %q", err, tt.want)
			}
			if fetchCalled != tt.fetchCalled {
				t.Fatalf("fetch called = %t, want %t", fetchCalled, tt.fetchCalled)
			}
		})
	}
}

func webhookServiceAccountStore(kind, namespace, url string, ref esmeta.ServiceAccountSelector) esv1.GenericStore {
	spec := esv1.SecretStoreSpec{
		Provider: &esv1.SecretStoreProvider{
			Webhook: &esv1.WebhookProvider{
				Method:            http.MethodPost,
				URL:               url,
				Body:              `{"oidcToken":"{{ .serviceAccount.token }}"}`,
				ServiceAccountRef: &ref,
			},
		},
	}
	if kind == esv1.ClusterSecretStoreKind {
		return &esv1.ClusterSecretStore{Kind: kind, Spec: spec}
	}
	return &esv1.SecretStore{Kind: kind, Namespace: namespace, Spec: spec}
}
