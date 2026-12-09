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
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"github.com/yandex-cloud/go-sdk/iamkey"
	kclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esmeta "github.com/external-secrets/external-secrets/apis/meta/v1"
	"github.com/external-secrets/external-secrets/providers/v1/yandex/common/clock"
	"github.com/external-secrets/external-secrets/providers/v1/yandex/common/iamtokencreator"
	"github.com/external-secrets/external-secrets/runtime/esutils/resolvers"
)

const (
	maxSecretsClientLifetime = 5 * time.Minute // supposed SecretsClient lifetime is quite short
	iamTokenTimeout          = 5 * time.Second
)

// https://github.com/external-secrets/external-secrets/issues/644
var _ esv1.Provider = &YandexCloudProvider{}

// YandexCloudProvider implements the Provider interface for Yandex.Cloud services.
type YandexCloudProvider struct {
	logger              logr.Logger
	clock               clock.Clock
	adaptInputFunc      AdaptInputFunc
	newSecretGetterFunc NewSecretGetterFunc
	newIAMTokenCreator  NewIAMTokenCreatorFunc

	connections      *connectionCache
	iamTokenMap      map[iamtokencreator.CacheKey]*IamToken
	iamTokenMapMutex sync.Mutex
}

// InitYandexCloudProvider creates and initializes a new YandexCloudProvider instance.
func InitYandexCloudProvider(
	logger logr.Logger,
	clock clock.Clock,
	adaptInputFunc AdaptInputFunc,
	newSecretGetterFunc NewSecretGetterFunc,
	newIAMTokenCreator NewIAMTokenCreatorFunc,
	iamTokenCleanupDelay time.Duration,
) *YandexCloudProvider {
	provider := &YandexCloudProvider{
		logger:              logger,
		clock:               clock,
		adaptInputFunc:      adaptInputFunc,
		newSecretGetterFunc: newSecretGetterFunc,
		newIAMTokenCreator:  newIAMTokenCreator,
		connections:         newConnectionCache(),
		iamTokenMap:         make(map[iamtokencreator.CacheKey]*IamToken),
	}

	if iamTokenCleanupDelay > 0 {
		go func() {
			for {
				time.Sleep(iamTokenCleanupDelay)
				provider.CleanUpIamTokenMap()
			}
		}()
	}

	return provider
}

// NewSecretSetterFunc defines a function type to create a new secret setter.
type NewSecretSetterFunc func()

// AdaptInputFunc defines a function type to adapt generic store to client input.
type AdaptInputFunc func(store esv1.GenericStore) (*SecretsClientInput, error)

// NewSecretGetterFunc defines a function type to create a new secret getter.
type NewSecretGetterFunc func(ctx context.Context, apiEndpoint, iamToken string, caCertificate []byte) (SecretGetter, error)

// NewIAMTokenCreatorFunc defines a function type to create an IAM token creator for the store's authentication method.
type NewIAMTokenCreatorFunc func(
	ctx context.Context,
	kube kclient.Client,
	store esv1.GenericStore,
	input *SecretsClientInput,
	authorizedKey *iamkey.Key,
	caCertificate []byte,
	clk clock.Clock,
) (iamtokencreator.Creator, error)

// IamToken represents an authentication token for Yandex Cloud API.
type IamToken = iamtokencreator.Token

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

// Capabilities returns the esv1.SecretStoreCapabilities of the Yandex.Cloud provider.
func (p *YandexCloudProvider) Capabilities() esv1.SecretStoreCapabilities {
	return esv1.SecretStoreReadOnly
}

// NewClient constructs a Yandex.Cloud Provider.
func (p *YandexCloudProvider) NewClient(ctx context.Context, store esv1.GenericStore, kube kclient.Client, namespace string) (esv1.SecretsClient, error) {
	input, err := p.validatedInput(store)
	if err != nil {
		return nil, err
	}

	authorizedKey, err := resolveAuthorizedKey(ctx, kube, store.GetKind(), namespace, input.Auth.AuthorizedKey)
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
	if _, err := iamtokencreator.TLSConfig(caCertificateData); err != nil {
		return nil, fmt.Errorf("failed to create Yandex.Cloud client: %w", err)
	}

	creator, err := p.newIAMTokenCreator(ctx, kube, store, input, authorizedKey, caCertificateData, p.clock)
	if err != nil {
		return nil, fmt.Errorf("failed to create IAM token: %w", err)
	}
	iamToken, err := p.cachedIAMToken(ctx, creator)
	if err != nil {
		return nil, fmt.Errorf("failed to create IAM token: %w", err)
	}
	getter, err := p.connections.getOrCreate(ctx, newConnectionKey(input.APIEndpoint, caCertificateData), func(ctx context.Context) (SecretGetter, error) {
		return p.newSecretGetterFunc(ctx, input.APIEndpoint, iamToken.Token, caCertificateData)
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create Yandex.Cloud client: %w", err)
	}

	return &yandexCloudSecretsClient{getter, nil, iamToken.Token, input.ResourceKeyType, input.FolderID}, nil
}

// NewIAMTokenCreator selects the IAM token creator for the store's authentication method.
func NewIAMTokenCreator(
	ctx context.Context,
	kube kclient.Client,
	store esv1.GenericStore,
	input *SecretsClientInput,
	authorizedKey *iamkey.Key,
	caCertificate []byte,
	clk clock.Clock,
) (iamtokencreator.Creator, error) {
	switch {
	case input.Auth.WorkloadIdentity != nil:
		creator, err := iamtokencreator.NewWorkloadIdentity(ctx, kube, store, input.Auth.WorkloadIdentity, clk, nil)
		if err != nil {
			return nil, err
		}
		return creator, nil
	case authorizedKey != nil:
		return &iamtokencreator.AuthorizedKey{
			APIEndpoint:   input.APIEndpoint,
			CACertificate: caCertificate,
			Key:           authorizedKey,
		}, nil
	default:
		return &iamtokencreator.InstanceServiceAccount{
			APIEndpoint:   input.APIEndpoint,
			CACertificate: caCertificate,
		}, nil
	}
}

func resolveAuthorizedKey(ctx context.Context, kube kclient.Client, storeKind, namespace string, ref esmeta.SecretKeySelector) (*iamkey.Key, error) {
	if ref.Name == "" {
		return nil, nil
	}
	key, err := resolvers.SecretKeyRef(ctx, kube, storeKind, namespace, &ref)
	if err != nil {
		return nil, err
	}
	authorizedKey := &iamkey.Key{}
	if err := json.Unmarshal([]byte(key), authorizedKey); err != nil {
		return nil, fmt.Errorf("unable to unmarshal authorized key: %w", err)
	}
	return authorizedKey, nil
}

func (p *YandexCloudProvider) cachedIAMToken(ctx context.Context, creator iamtokencreator.Creator) (*IamToken, error) {
	key := creator.CacheKey()
	p.iamTokenMapMutex.Lock()
	token := p.iamTokenMap[key]
	p.iamTokenMapMutex.Unlock()
	if token != nil && p.isIamTokenUsable(token) {
		return token, nil
	}

	logger := p.logger.WithValues("credentials", key.String())
	logger.Info("creating IAM token")
	ctx, cancel := context.WithTimeout(ctx, iamTokenTimeout)
	defer cancel()
	token, err := creator.Create(ctx)
	if err != nil {
		return nil, err
	}
	logger.Info("created IAM token", "expiresAt", token.ExpiresAt)
	p.iamTokenMapMutex.Lock()
	p.iamTokenMap[key] = token
	p.iamTokenMapMutex.Unlock()
	return token, nil
}

func (p *YandexCloudProvider) isIamTokenUsable(iamToken *IamToken) bool {
	now := p.clock.CurrentTime()
	return now.Add(maxSecretsClientLifetime).Before(iamToken.ExpiresAt)
}

// IsIamTokenCached checks if the IAM token for the given authorized key is cached.
// Used for testing purposes.
func (p *YandexCloudProvider) IsIamTokenCached(authorizedKey *iamkey.Key) bool {
	var creator iamtokencreator.Creator = &iamtokencreator.InstanceServiceAccount{}
	if authorizedKey != nil {
		creator = &iamtokencreator.AuthorizedKey{Key: authorizedKey}
	}
	p.iamTokenMapMutex.Lock()
	defer p.iamTokenMapMutex.Unlock()

	_, ok := p.iamTokenMap[creator.CacheKey()]
	return ok
}

// CleanUpIamTokenMap removes expired IAM tokens from the cache.
func (p *YandexCloudProvider) CleanUpIamTokenMap() {
	p.iamTokenMapMutex.Lock()
	defer p.iamTokenMapMutex.Unlock()

	for key, value := range p.iamTokenMap {
		if p.clock.CurrentTime().After(value.ExpiresAt) {
			p.logger.Info("deleting IAM token", "credentials", key.String())
			delete(p.iamTokenMap, key)
		}
	}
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
		if err := validateWorkloadIdentity(store, input.Auth); err != nil {
			return nil, err
		}
	}
	return input, nil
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
