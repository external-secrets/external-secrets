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
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"github.com/yandex-cloud/go-sdk/iamkey"
	kclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esmeta "github.com/external-secrets/external-secrets/apis/meta/v1"
	"github.com/external-secrets/external-secrets/providers/v1/yandex/common/clock"
	"github.com/external-secrets/external-secrets/runtime/esutils/resolvers"
)

const maxSecretsClientLifetime = 5 * time.Minute // supposed SecretsClient lifetime is quite short

// https://github.com/external-secrets/external-secrets/issues/644
var _ esv1.Provider = &YandexCloudProvider{}

// YandexCloudProvider implements the Provider interface for Yandex.Cloud services.
type YandexCloudProvider struct {
	logger              logr.Logger
	clock               clock.Clock
	adaptInputFunc      AdaptInputFunc
	newSecretGetterFunc NewSecretGetterFunc
	newIamTokenFunc     NewIamTokenFunc
	exchangeClient      *http.Client
	exchangeClientErr   error

	connections      *connectionCache
	iamTokenMap      map[iamTokenKey]*IamToken
	iamTokenMapMutex sync.Mutex
	tokenRequests    map[iamTokenKey]*tokenRequest
}

type tokenRequest struct {
	done     chan struct{}
	token    *IamToken
	err      error
	canceled bool
}

type iamTokenKey struct {
	workloadIdentity workloadIdentityKey
	connection       connectionKey
	authorizedKeyID  string
	serviceAccountID string
	privateKeyHash   string
}

// InitYandexCloudProvider creates and initializes a new YandexCloudProvider instance.
func InitYandexCloudProvider(
	logger logr.Logger,
	clock clock.Clock,
	adaptInputFunc AdaptInputFunc,
	newSecretGetterFunc NewSecretGetterFunc,
	newIamTokenFunc NewIamTokenFunc,
	iamTokenCleanupDelay time.Duration,
) *YandexCloudProvider {
	exchangeClient, exchangeClientErr := newTokenExchangeClient(nil)
	provider := &YandexCloudProvider{
		logger:              logger,
		clock:               clock,
		adaptInputFunc:      adaptInputFunc,
		newSecretGetterFunc: newSecretGetterFunc,
		newIamTokenFunc:     newIamTokenFunc,
		exchangeClient:      exchangeClient,
		exchangeClientErr:   exchangeClientErr,
		connections:         newConnectionCache(32),
		iamTokenMap:         make(map[iamTokenKey]*IamToken),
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

// NewIamTokenFunc defines a function type to create a new IAM token.
type NewIamTokenFunc func(ctx context.Context, apiEndpoint string, authorizedKey *iamkey.Key, caCertificate []byte) (*IamToken, error)

// IamToken represents an authentication token for Yandex Cloud API.
type IamToken struct {
	Token     string
	ExpiresAt time.Time
}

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

	var caCertificateData []byte
	if input.Auth.WorkloadIdentity != nil {
		caCertificateData, err = configureWorkloadIdentityAPI(input)
		if err != nil {
			return nil, err
		}
	}

	authorizedKey, err := resolveAuthorizedKey(ctx, kube, store.GetKind(), namespace, input.Auth.AuthorizedKey)
	if err != nil {
		return nil, err
	}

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
	if caCertificateData != nil {
		if _, err := tlsConfig(caCertificateData); err != nil {
			return nil, fmt.Errorf("failed to create Yandex.Cloud client: %w", err)
		}
	}

	connection := newConnectionKey(input.APIEndpoint, caCertificateData)
	var iamToken *IamToken
	if input.Auth.WorkloadIdentity != nil {
		iamToken, err = p.workloadIdentityToken(ctx, kube, store, input.Auth.WorkloadIdentity)
	} else {
		iamToken, err = p.cachedIAMToken(ctx, buildIamTokenKey(authorizedKey, connection), func() (*IamToken, error) {
			return p.newIamTokenFunc(ctx, input.APIEndpoint, authorizedKey, caCertificateData)
		})
	}
	if err != nil {
		return nil, fmt.Errorf("failed to create IAM token: %w", err)
	}
	getter, err := p.connections.acquire(connection, func() (SecretGetter, error) {
		return p.newSecretGetterFunc(ctx, input.APIEndpoint, iamToken.Token, caCertificateData)
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create Yandex.Cloud client: %w", err)
	}
	if !p.clock.CurrentTime().Before(iamToken.ExpiresAt) {
		_ = getter.release()
		return nil, fmt.Errorf("IAM token expired at %s during endpoint discovery", iamToken.ExpiresAt)
	}

	return &yandexCloudSecretsClient{
		secretGetter:    getter.SecretGetter,
		close:           sync.OnceValue(getter.release),
		iamToken:        iamToken.Token,
		resourceKeyType: input.ResourceKeyType,
		folderID:        input.FolderID,
	}, nil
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

func (p *YandexCloudProvider) cachedIAMToken(ctx context.Context, key iamTokenKey, create func() (*IamToken, error)) (*IamToken, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p.iamTokenMapMutex.Lock()
		if token := p.iamTokenMap[key]; token != nil && p.isIamTokenUsable(token) {
			p.iamTokenMapMutex.Unlock()
			return token, nil
		}
		pending := p.tokenRequests[key]
		if pending == nil {
			if p.tokenRequests == nil {
				p.tokenRequests = make(map[iamTokenKey]*tokenRequest)
			}
			pending = &tokenRequest{done: make(chan struct{})}
			p.tokenRequests[key] = pending
			p.iamTokenMapMutex.Unlock()
			return p.refreshIAMToken(ctx, key, pending, create)
		}
		p.iamTokenMapMutex.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-pending.done:
			// The previous request used its caller's context. A live caller
			// can retry if that request was interrupted by cancellation.
			if !pending.canceled {
				return pending.token, pending.err
			}
		}
	}
}

func (p *YandexCloudProvider) refreshIAMToken(ctx context.Context, key iamTokenKey, pending *tokenRequest, create func() (*IamToken, error)) (*IamToken, error) {
	logger := p.logger
	tokenDescription := "IAM token"
	switch {
	case key.workloadIdentity.cloudSA != "":
		tokenDescription = "workload identity IAM token"
		logger = logger.WithValues(
			"yandexCloudServiceAccountID", key.workloadIdentity.cloudSA,
			"serviceAccount", key.workloadIdentity.kubernetesSA.String(),
		)
	case key.privateKeyHash != "":
		logger = logger.WithValues("authorizedKeyId", key.authorizedKeyID)
	default:
		tokenDescription = "instance SA IAM token"
	}
	logger.Info("creating " + tokenDescription)
	pending.token, pending.err = create()
	if pending.err == nil {
		logger.Info("created "+tokenDescription, "expiresAt", pending.token.ExpiresAt)
	}
	pending.canceled = pending.err != nil && ctx.Err() != nil
	p.iamTokenMapMutex.Lock()
	if pending.err == nil {
		p.iamTokenMap[key] = pending.token
	}
	delete(p.tokenRequests, key)
	close(pending.done)
	p.iamTokenMapMutex.Unlock()
	return pending.token, pending.err
}

func (p *YandexCloudProvider) isIamTokenUsable(iamToken *IamToken) bool {
	now := p.clock.CurrentTime()
	return now.Add(maxSecretsClientLifetime).Before(iamToken.ExpiresAt)
}

func buildIamTokenKey(authorizedKey *iamkey.Key, connection connectionKey) iamTokenKey {
	if authorizedKey == nil {
		return iamTokenKey{connection: connection}
	}

	privateKeyHash := sha256.Sum256([]byte(authorizedKey.PrivateKey))
	return iamTokenKey{
		connection:       connection,
		authorizedKeyID:  authorizedKey.GetId(),
		serviceAccountID: authorizedKey.GetServiceAccountId(),
		privateKeyHash:   hex.EncodeToString(privateKeyHash[:]),
	}
}

// IsIamTokenCached checks the default API endpoint and system trust roots.
// Used for testing purposes.
func (p *YandexCloudProvider) IsIamTokenCached(authorizedKey *iamkey.Key) bool {
	p.iamTokenMapMutex.Lock()
	defer p.iamTokenMapMutex.Unlock()

	_, ok := p.iamTokenMap[buildIamTokenKey(authorizedKey, newConnectionKey("", nil))]
	return ok
}

// CleanUpIamTokenMap removes expired IAM tokens from the cache.
func (p *YandexCloudProvider) CleanUpIamTokenMap() {
	p.iamTokenMapMutex.Lock()
	defer p.iamTokenMapMutex.Unlock()

	for key, value := range p.iamTokenMap {
		if p.clock.CurrentTime().After(value.ExpiresAt) {
			p.logger.Info("deleting IAM token", "authorizedKeyId", key.authorizedKeyID)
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
