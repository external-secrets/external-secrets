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

package pushsecret

import (
	"context"
	"fmt"

	v1 "k8s.io/api/core/v1"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esapi "github.com/external-secrets/external-secrets/apis/externalsecrets/v1alpha1"
	"github.com/external-secrets/external-secrets/pkg/controllers/secretstore"
)

// PushPayload is what one source Secret sends to the providers: the PushSecret, the source
// Secret with what the templates wrote, and the entries of each store. It holds its own
// copies and hands out copies, so that nothing a writer or a provider does changes it.
type PushPayload struct {
	pushSecret *esapi.PushSecret
	secret     *v1.Secret
	stores     []StoreEntries
}

// StoreEntries is what one store receives.
type StoreEntries struct {
	Name    string
	Kind    string
	Entries []esapi.PushSecretData
	// Bundles holds the keys of each entry that a dataTo with remoteKey produced, so that
	// the entry pushes those keys and no other. Its key is the remote reference of the entry.
	Bundles map[string]map[string][]byte
}

// NewPushPayload copies the PushSecret and the templated source Secret.
func NewPushPayload(ps *esapi.PushSecret, secret *v1.Secret, stores []StoreEntries) *PushPayload {
	return &PushPayload{pushSecret: ps.DeepCopy(), secret: secret.DeepCopy(), stores: stores}
}

// PushSecret returns a copy of the PushSecret.
func (p *PushPayload) PushSecret() *esapi.PushSecret { return p.pushSecret.DeepCopy() }

// Secret returns a copy of the source Secret with what the templates wrote.
func (p *PushPayload) Secret() *v1.Secret { return p.secret.DeepCopy() }

// Stores lists the entries to push to each store.
func (p *PushPayload) Stores() []StoreEntries { return p.stores }

// PushResult is what a writer pushed, store by store. After a failure it holds what the
// writer pushed before it failed.
type PushResult = esapi.SyncedPushSecretsMap

// ProviderWriter pushes a payload. It does the provider-side work alone: it applies the
// update policy, calls the provider of each store and records what it pushed.
type ProviderWriter struct {
	Clients *secretstore.Manager // builds and keeps the provider client of each store
}

// Write pushes every entry of the payload, store by store, and stops at the first failure.
func (w ProviderWriter) Write(ctx context.Context, payload *PushPayload) (PushResult, error) {
	ps := payload.PushSecret()
	out := make(esapi.SyncedPushSecretsMap)
	for _, store := range payload.Stores() {
		storeKey := fmt.Sprintf("%v/%v", store.Kind, store.Name)
		out[storeKey] = make(map[string]esapi.PushSecretData)
		secretClient, err := w.Clients.Get(ctx, esv1.SecretStoreRef{Name: store.Name, Kind: store.Kind}, ps.GetNamespace(), nil)
		if err != nil {
			return out, fmt.Errorf("could not get secrets client for store %v: %w", store.Name, err)
		}

		storeSecret := payload.Secret()
		for _, data := range store.Entries {
			params := pushEntryParams{
				data:         data,
				updatePolicy: ps.Spec.UpdatePolicy,
				originalData: storeSecret.Data,
				dataOverride: store.Bundles[statusRef(data)],
				storeName:    store.Name,
			}
			if err := pushSecretEntry(ctx, secretClient, storeSecret, params); err != nil {
				return out, err
			}
			out[storeKey][statusRef(data)] = data
		}
	}
	return out, nil
}
