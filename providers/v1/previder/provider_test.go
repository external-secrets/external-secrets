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
package previder

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	v1 "github.com/external-secrets/external-secrets/apis/meta/v1"
)

func TestSecretManagerCapabilities(t *testing.T) {
	previderProvider := &SecretManager{}
	if slices.Contains(previderProvider.Capabilities(nil), esv1.CapabilityPushSecret) {
		t.Errorf("Store does not return correct value for capabilities")
	}
}

func TestSecretManagerClose(t *testing.T) {
	previderProvider := &SecretManager{}
	ctx := context.Background()
	if previderProvider.Close(ctx) != nil {
		t.Errorf("Store close acts different than expected")
	}
}

func TestSecretManagerGetAllSecrets(t *testing.T) {
	previderProvider := &SecretManager{}
	ctx := context.Background()
	ref := esv1.ExternalSecretFind{}
	result, err := previderProvider.GetAllSecrets(ctx, ref)
	if result != nil || err == nil {
		t.Errorf("Store close acts different than expected")
	}
}

func TestSecretManagerGetSecret(t *testing.T) {
	previderProvider := &SecretManager{VaultClient: &PreviderVaultFakeClient{}}
	ctx := context.Background()
	ref := esv1.ExternalSecretDataRemoteRef{Key: "secret1"}
	returnedSecret, err := previderProvider.GetSecret(ctx, ref)
	if err != nil {
		t.Errorf("Secret not found")
	}
	if string(returnedSecret) != "secret1content" {
		t.Errorf("Wrong secret returned")
	}
}

func TestSecretManagerGetSecretNotExisting(t *testing.T) {
	previderProvider := &SecretManager{VaultClient: &PreviderVaultFakeClient{}}
	ctx := context.Background()
	ref := esv1.ExternalSecretDataRemoteRef{Key: "secret3"}
	_, err := previderProvider.GetSecret(ctx, ref)
	if err == nil {
		t.Errorf("Secret found while non were expected")
	}
}

func TestSecretManagerGetSecretMap(t *testing.T) {
	previderProvider := &SecretManager{VaultClient: &PreviderVaultFakeClient{}}
	ctx := context.Background()
	key := "secret1"

	ref := esv1.ExternalSecretDataRemoteRef{Key: key}
	returnedSecret, err := previderProvider.GetSecretMap(ctx, ref)
	if err != nil {
		t.Errorf("Secret not found")
	}
	if value, ok := returnedSecret[key]; !ok || string(value) != "secret1content" {
		t.Errorf("Key not found or wrong secret returned")
	}
}

func TestSecretManagerValidate(t *testing.T) {
	previderProvider := &SecretManager{VaultClient: &PreviderVaultFakeClient{}}
	validate, err := previderProvider.Validate()
	if err != nil || validate != esv1.ValidationResultReady {
		t.Errorf("Could not validate")
	}
}

func TestSecretManagerValidateStore(t *testing.T) {
	previderProvider := &SecretManager{}
	store := &esv1.SecretStore{
		Spec: esv1.SecretStoreSpec{
			Provider: &esv1.SecretStoreProvider{
				Previder: &esv1.PreviderProvider{
					Auth: esv1.PreviderAuth{
						SecretRef: &esv1.PreviderAuthSecretRef{
							AccessToken: v1.SecretKeySelector{
								Name: "token",
								Key:  "key",
							},
						},
					},
				},
			},
		},
	}

	result, err := previderProvider.ValidateStore(store)
	if result != nil || err != nil {
		t.Errorf("Store Validation acts different than expected")
	}

	store = &esv1.SecretStore{
		Spec: esv1.SecretStoreSpec{
			Provider: &esv1.SecretStoreProvider{
				Previder: &esv1.PreviderProvider{
					Auth: esv1.PreviderAuth{
						SecretRef: &esv1.PreviderAuthSecretRef{
							AccessToken: v1.SecretKeySelector{
								Name: "token",
							},
						},
					},
				},
			},
		},
	}

	result, err = previderProvider.ValidateStore(store)
	if result != nil || err == nil {
		t.Errorf("Store Validation key is not checked")
	}

	store = &esv1.SecretStore{
		Spec: esv1.SecretStoreSpec{
			Provider: &esv1.SecretStoreProvider{
				Previder: &esv1.PreviderProvider{
					Auth: esv1.PreviderAuth{
						SecretRef: &esv1.PreviderAuthSecretRef{
							AccessToken: v1.SecretKeySelector{
								Key: "token",
							},
						},
					},
				},
			},
		},
	}

	result, err = previderProvider.ValidateStore(store)
	if result != nil || err == nil {
		t.Errorf("Store Validation name is not checked")
	}
}

func TestNewClientDoesNotShareStateBetweenStores(t *testing.T) {
	newServer := func(tokenType string) *httptest.Server {
		ts := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
			rw.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(rw, `{"tokenType":%q}`, tokenType)
		}))
		t.Cleanup(ts.Close)
		return ts
	}
	newStore := func(baseURI string) *esv1.SecretStore {
		return &esv1.SecretStore{
			Spec: esv1.SecretStoreSpec{
				Provider: &esv1.SecretStoreProvider{
					Previder: &esv1.PreviderProvider{
						BaseURI: baseURI,
						Auth: esv1.PreviderAuth{
							SecretRef: &esv1.PreviderAuthSecretRef{
								AccessToken: v1.SecretKeySelector{Name: "token", Key: "token"},
							},
						},
					},
				},
			},
		}
	}
	newCreds := func(namespace string) *corev1.Secret {
		return &corev1.Secret{
			Name:      "token",
			Namespace: namespace,
			Data:      map[string][]byte{"token": []byte("token-" + namespace)},
		}
	}
	kube := clientfake.NewClientBuilder().WithObjects(newCreds("ns-a"), newCreds("ns-b")).Build()
	serverA, serverB := newServer("type-a"), newServer("type-b")

	provider := NewProvider()
	ctx := context.Background()
	clientA, err := provider.NewClient(ctx, newStore(serverA.URL), kube, "ns-a")
	if err != nil {
		t.Fatalf("NewClient for ns-a: %v", err)
	}
	clientB, err := provider.NewClient(ctx, newStore(serverB.URL), kube, "ns-b")
	if err != nil {
		t.Fatalf("NewClient for ns-b: %v", err)
	}

	if any(clientA) == any(provider) || any(clientB) == any(provider) {
		t.Fatal("NewClient returned the shared provider instance")
	}
	a, b := clientA.(*SecretManager), clientB.(*SecretManager)
	if a.TokenType != "type-a" {
		t.Errorf("client for ns-a has token type %q, want %q", a.TokenType, "type-a")
	}
	if a.VaultClient == b.VaultClient {
		t.Error("clients for ns-a and ns-b share a vault client")
	}
}
