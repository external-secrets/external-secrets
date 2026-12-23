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

package passworddepot

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esmeta "github.com/external-secrets/external-secrets/apis/meta/v1"
)

func TestNewClientDoesNotShareStateBetweenStores(t *testing.T) {
	origNewAPI := newAPI
	t.Cleanup(func() { newAPI = origNewAPI })
	newAPI = func(_ context.Context, baseURL, username, password, hostPort string) (*API, error) {
		return &API{baseURL: baseURL, username: username, password: password, hostPort: hostPort}, nil
	}

	newStore := func(host, database string) *esv1.SecretStore {
		return &esv1.SecretStore{
			Spec: esv1.SecretStoreSpec{
				Provider: &esv1.SecretStoreProvider{
					PasswordDepot: &esv1.PasswordDepotProvider{
						Host:     host,
						Database: database,
						Auth: esv1.PasswordDepotAuth{
							SecretRef: esv1.PasswordDepotSecretRef{
								Credentials: esmeta.SecretKeySelector{Name: "creds"},
							},
						},
					},
				},
			},
		}
	}
	newCreds := func(namespace, username string) *corev1.Secret {
		return &corev1.Secret{
			Name:      "creds",
			Namespace: namespace,
			Data: map[string][]byte{
				"username": []byte(username),
				"password": []byte("password-" + username),
			},
		}
	}
	kube := clientfake.NewClientBuilder().WithObjects(newCreds("ns-a", "user-a"), newCreds("ns-b", "user-b")).Build()

	provider := NewProvider()
	ctx := context.Background()
	clientA, err := provider.NewClient(ctx, newStore("host-a", "db-a"), kube, "ns-a")
	if err != nil {
		t.Fatalf("NewClient for ns-a: %v", err)
	}
	clientB, err := provider.NewClient(ctx, newStore("host-b", "db-b"), kube, "ns-b")
	if err != nil {
		t.Fatalf("NewClient for ns-b: %v", err)
	}

	if any(clientA) == any(provider) || any(clientB) == any(provider) {
		t.Fatal("NewClient returned the shared provider instance")
	}
	a := clientA.(*PasswordDepot)
	if a.database != "db-a" {
		t.Errorf("client for ns-a has database %q, want %q", a.database, "db-a")
	}
	if api := a.client.(*API); api.baseURL != "host-a" || api.username != "user-a" {
		t.Errorf("client for ns-a talks to %q as %q, want %q as %q", api.baseURL, api.username, "host-a", "user-a")
	}
}
