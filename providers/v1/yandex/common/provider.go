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

// Package ydxcommon contains shared functionality for Yandex.Cloud providers.
package ydxcommon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/go-logr/logr"
	"github.com/yandex-cloud/go-sdk/v2/pkg/iamkey"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esmeta "github.com/external-secrets/external-secrets/apis/meta/v1"
	"github.com/external-secrets/external-secrets/providers/v1/yandex/common/iamtokencreator"
	"github.com/external-secrets/external-secrets/runtime/cache"
	"github.com/external-secrets/external-secrets/runtime/esutils"
	"github.com/external-secrets/external-secrets/runtime/esutils/resolvers"
)

const secretGetterCacheSize = 100

// https://github.com/external-secrets/external-secrets/issues/644
var _ esv1.Provider = &YandexCloudProvider{}

// YandexCloudProvider implements the Provider interface for Yandex.Cloud services.
type YandexCloudProvider struct {
	logger              logr.Logger
	adaptInputFunc      AdaptInputFunc
	newSecretGetterFunc NewSecretGetterFunc

	secretGetterCache *cache.Cache[*sharedGetter]
	secretGetterMutex sync.Mutex
}

// InitYandexCloudProvider creates and initializes a new YandexCloudProvider instance.
func InitYandexCloudProvider(
	logger logr.Logger,
	adaptInputFunc AdaptInputFunc,
	newSecretGetterFunc NewSecretGetterFunc,
) *YandexCloudProvider {
	return &YandexCloudProvider{
		logger:              logger,
		adaptInputFunc:      adaptInputFunc,
		newSecretGetterFunc: newSecretGetterFunc,
		secretGetterCache:   cache.Must(secretGetterCacheSize, (*sharedGetter).release),
	}
}

// NewSecretSetterFunc defines a function type to create a new secret setter.
type NewSecretSetterFunc func()

// AdaptInputFunc defines a function type to adapt generic store to client input.
type AdaptInputFunc func(store esv1.GenericStore) (*SecretsClientInput, error)

// NewSecretGetterFunc defines a function type to create a new secret getter.
type NewSecretGetterFunc func(ctx context.Context, apiEndpoint string, creds Credentials, caCertificate []byte) (SecretGetter, error)

// SecretsClientInput contains the input parameters for creating a Yandex Cloud secrets client.
type SecretsClientInput struct {
	APIEndpoint     string
	Auth            esv1.YandexAuth
	CACertificate   *esmeta.SecretKeySelector
	ResourceKeyType ResourceKeyType
	FolderID        string
}

// ResourceKeyType defines how the resource key should be interpreted.
type ResourceKeyType int

const (
	// ResourceKeyTypeID indicates the resource key is an ID.
	ResourceKeyTypeID ResourceKeyType = iota
	// ResourceKeyTypeName indicates the resource key is a name.
	ResourceKeyTypeName ResourceKeyType = iota
)

// Capabilities returns the SecretsClient methods this provider implements.
func (p *YandexCloudProvider) Capabilities(_ esv1.GenericStore) esv1.SecretStoreFineCapabilities {
	return esv1.SecretStoreFineCapabilities{
		esv1.CapabilityGetSecret,
		esv1.CapabilityGetSecretMap,
	}
}

// NewClient constructs a Yandex.Cloud Provider.
func (p *YandexCloudProvider) NewClient(ctx context.Context, store esv1.GenericStore, kube kclient.Client, namespace string) (esv1.SecretsClient, error) {
	input, err := p.validatedInput(store)
	if err != nil {
		return nil, err
	}

	var caCertificateData []byte
	if input.CACertificate != nil {
		caCert, err := resolvers.SecretKeyRef(
			ctx,
			kube,
			store.GetKind(),
			namespace,
			input.CACertificate,
		)
		if err != nil {
			return nil, err
		}
		caCertificateData = []byte(caCert)
	}
	tlsConf, err := tlsConfig(caCertificateData)
	if err != nil {
		return nil, fmt.Errorf("failed to create Yandex.Cloud client: %w", err)
	}

	var creds Credentials
	var authorizedKeyData []byte
	switch {
	case input.Auth.WorkloadIdentity != nil:
		transport, err := esutils.CloneDefaultHTTPTransport()
		if err != nil {
			return nil, err
		}
		transport.TLSClientConfig = tlsConf
		creds.WorkloadIdentity, err = iamtokencreator.NewWorkloadIdentity(kube, store, input.Auth.WorkloadIdentity, transport)
		if err != nil {
			return nil, err
		}
	case input.Auth.AuthorizedKey.Name != "":
		key, err := resolvers.SecretKeyRef(
			ctx,
			kube,
			store.GetKind(),
			namespace,
			&input.Auth.AuthorizedKey,
		)
		if err != nil {
			return nil, err
		}

		authorizedKeyData = []byte(key)
		creds.AuthorizedKey = &iamkey.Key{}
		err = json.Unmarshal(authorizedKeyData, creds.AuthorizedKey)
		if err != nil {
			return nil, fmt.Errorf("unable to unmarshal authorized key: %w", err)
		}
	}

	// A ClusterSecretStore needs a per-consumer-namespace SDK only when its credentials are referent.
	keyNamespace := store.GetObjectMeta().Namespace
	if store.GetKind() == esv1.ClusterSecretStoreKind && isReferentSpec(input) {
		keyNamespace = namespace
	}

	secretGetter, err := p.getOrCreateSecretGetter(ctx, store, keyNamespace, input.APIEndpoint, creds, authorizedKeyData, caCertificateData)
	if err != nil {
		return nil, fmt.Errorf("failed to create Yandex.Cloud client: %w", err)
	}

	return &yandexCloudSecretsClient{secretGetter: secretGetter, resourceKeyType: input.ResourceKeyType, folderID: input.FolderID}, nil
}

func (p *YandexCloudProvider) getOrCreateSecretGetter(
	ctx context.Context,
	store esv1.GenericStore,
	namespace, apiEndpoint string,
	creds Credentials,
	authorizedKeyData, caCertificate []byte,
) (*sharedGetter, error) {
	cacheKey := cache.Key{
		Name:      store.GetObjectMeta().Name,
		Namespace: namespace,
		Kind:      store.GetKind(),
	}
	version := cacheVersion(store.GetObjectMeta(), authorizedKeyData, caCertificate)

	if getter, ok := p.acquireCachedGetter(version, cacheKey); ok {
		return getter, nil
	}

	// Build without the lock: endpoint discovery and the first IAM token take seconds,
	// and other stores must keep reaching the cache meanwhile.
	p.logger.Info("creating SecretGetter", "name", cacheKey.Name, "namespace", cacheKey.Namespace, "kind", cacheKey.Kind)
	created, err := p.newSecretGetterFunc(ctx, apiEndpoint, creds, caCertificate)
	if err != nil {
		return nil, err
	}

	p.secretGetterMutex.Lock()
	defer p.secretGetterMutex.Unlock()
	if getter, ok := p.secretGetterCache.Get(version, cacheKey); ok {
		// A concurrent call cached a getter for this store first.
		_ = created.Close(ctx)
		return getter.acquire(), nil
	}
	getter := (&sharedGetter{SecretGetter: created}).acquire() // the cache's reference
	p.secretGetterCache.Add(version, cacheKey, getter)
	return getter.acquire(), nil
}

// acquireCachedGetter takes a reference under the lock, so eviction cannot close the getter first.
func (p *YandexCloudProvider) acquireCachedGetter(version string, key cache.Key) (*sharedGetter, bool) {
	p.secretGetterMutex.Lock()
	defer p.secretGetterMutex.Unlock()
	getter, ok := p.secretGetterCache.Get(version, key)
	if !ok {
		return nil, false
	}
	return getter.acquire(), true
}

func isReferentSpec(input *SecretsClientInput) bool {
	return (input.Auth.AuthorizedKey.Name != "" && input.Auth.AuthorizedKey.Namespace == nil) ||
		(input.CACertificate != nil && input.CACertificate.Namespace == nil)
}

// cacheVersion ties the SDK to the store's spec, not its ResourceVersion: status writes bump
// the ResourceVersion, and replacing the cached SDK shuts down the one in-flight reads still use.
// It also mixes in a digest of the resolved credentials: rotating the authorized key or CA bundle
// inside the referenced Kubernetes Secret does not change the store.
func cacheVersion(store *metav1.ObjectMeta, authorizedKeyData, caCertificate []byte) string {
	digest := sha256.New()
	digest.Write(authorizedKeyData)
	digest.Write([]byte{0})
	digest.Write(caCertificate)
	return fmt.Sprintf("%s/%d/%s", store.UID, store.Generation, hex.EncodeToString(digest.Sum(nil)[:8]))
}

// ValidateStore validates the provider-specific configuration in the SecretStore resource.
func (p *YandexCloudProvider) ValidateStore(store esv1.GenericStore) (admission.Warnings, error) {
	_, err := p.validatedInput(store)
	return nil, err
}

func (p *YandexCloudProvider) validatedInput(store esv1.GenericStore) (*SecretsClientInput, error) {
	input, err := p.adaptInputFunc(store)
	if err != nil {
		return nil, err
	}
	if input.Auth.WorkloadIdentity != nil {
		if input.Auth.AuthorizedKey != (esmeta.SecretKeySelector{}) {
			return nil, errors.New("Yandex auth.workloadIdentity and authorizedKeySecretRef are mutually exclusive")
		}
		if err := iamtokencreator.ValidateWorkloadIdentity(store, input.Auth.WorkloadIdentity); err != nil {
			return nil, err
		}
	}
	return input, nil
}
