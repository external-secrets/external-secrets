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
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/go-logr/logr"
	"github.com/yandex-cloud/go-sdk/v2/pkg/iamkey"
	"github.com/yandex-cloud/go-sdk/v2/pkg/transport"
	kclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esmeta "github.com/external-secrets/external-secrets/apis/meta/v1"
	"github.com/external-secrets/external-secrets/providers/v1/yandex/common/clock"
	"github.com/external-secrets/external-secrets/providers/v1/yandex/common/iamtokencreator"
	"github.com/external-secrets/external-secrets/runtime/esutils"
	"github.com/external-secrets/external-secrets/runtime/esutils/resolvers"
)

// https://github.com/external-secrets/external-secrets/issues/644
var _ esv1.Provider = &YandexCloudProvider{}

// YandexCloudProvider implements the Provider interface for Yandex.Cloud services.
type YandexCloudProvider struct {
	logger              logr.Logger
	clock               clock.Clock
	adaptInputFunc      AdaptInputFunc
	newSDK              NewSDKFunc
	newSecretGetterFunc NewSecretGetterFunc
	newIAMTokenCreator  NewIAMTokenCreatorFunc

	sdks      sdkCache
	iamTokens *iamTokenCache
}

// InitYandexCloudProvider creates and initializes a new YandexCloudProvider instance.
func InitYandexCloudProvider(
	logger logr.Logger,
	clock clock.Clock,
	adaptInputFunc AdaptInputFunc,
	newSDK NewSDKFunc,
	newSecretGetterFunc NewSecretGetterFunc,
	newIAMTokenCreator NewIAMTokenCreatorFunc,
	iamTokenCleanupDelay time.Duration,
) *YandexCloudProvider {
	provider := &YandexCloudProvider{
		logger:              logger,
		clock:               clock,
		adaptInputFunc:      adaptInputFunc,
		newSDK:              newSDK,
		newSecretGetterFunc: newSecretGetterFunc,
		newIAMTokenCreator:  newIAMTokenCreator,
		iamTokens:           newIAMTokenCache(logger, clock),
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

// NewSDKFunc defines a function type to connect to an API endpoint.
type NewSDKFunc func(ctx context.Context, apiEndpoint string, tlsConf *tls.Config) (transport.Connector, error)

// NewSecretGetterFunc defines a function type to create a new secret getter.
type NewSecretGetterFunc func(sdk transport.Connector) (SecretGetter, error)

// NewIAMTokenCreatorFunc defines a function type to create an IAM token creator for the store's authentication method.
type NewIAMTokenCreatorFunc func(
	ctx context.Context,
	kube kclient.Client,
	store esv1.GenericStore,
	namespace string,
	input *SecretsClientInput,
	sdk transport.Connector,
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

	sdk, err := p.sdks.getOrCreate(ctx, input.APIEndpoint, caCertificateData, func(ctx context.Context) (transport.Connector, error) {
		p.logger.Info("creating SDK", "apiEndpoint", input.APIEndpoint)
		return p.newSDK(ctx, input.APIEndpoint, tlsConf)
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create Yandex.Cloud client: %w", err)
	}
	creator, err := p.newIAMTokenCreator(ctx, kube, store, namespace, input, sdk, caCertificateData, p.clock)
	if err != nil {
		return nil, err
	}
	iamToken, err := p.iamTokens.getOrCreate(ctx, creator)
	if err != nil {
		return nil, fmt.Errorf("failed to create IAM token: %w", err)
	}
	getter, err := p.newSecretGetterFunc(sdk)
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
	namespace string,
	input *SecretsClientInput,
	sdk transport.Connector,
	caCertificate []byte,
	clk clock.Clock,
) (iamtokencreator.Creator, error) {
	switch {
	case input.Auth.WorkloadIdentity != nil:
		tlsConf, err := tlsConfig(caCertificate)
		if err != nil {
			return nil, err
		}
		transport, err := esutils.CloneDefaultHTTPTransport()
		if err != nil {
			return nil, err
		}
		transport.TLSClientConfig = tlsConf
		creator, err := iamtokencreator.NewWorkloadIdentity(ctx, kube, store, input.Auth.WorkloadIdentity, clk, transport, caCertificate)
		if err != nil {
			return nil, err
		}
		return creator, nil
	case input.Auth.AuthorizedKey.Name != "":
		authorizedKey, err := resolveAuthorizedKey(ctx, kube, store.GetKind(), namespace, &input.Auth.AuthorizedKey)
		if err != nil {
			return nil, err
		}
		return &iamtokencreator.AuthorizedKey{
			Connector: sdk,
			Key:       authorizedKey,
		}, nil
	default:
		return &iamtokencreator.InstanceServiceAccount{}, nil
	}
}

func resolveAuthorizedKey(ctx context.Context, kube kclient.Client, storeKind, namespace string, ref *esmeta.SecretKeySelector) (*iamkey.Key, error) {
	key, err := resolvers.SecretKeyRef(ctx, kube, storeKind, namespace, ref)
	if err != nil {
		return nil, err
	}
	authorizedKey := &iamkey.Key{}
	if err := json.Unmarshal([]byte(key), authorizedKey); err != nil {
		return nil, fmt.Errorf("unable to unmarshal authorized key: %w", err)
	}
	return authorizedKey, nil
}

// IsIamTokenCached checks if the IAM token for the given authorized key is cached.
// Used for testing purposes.
func (p *YandexCloudProvider) IsIamTokenCached(authorizedKey *iamkey.Key) bool {
	var creator iamtokencreator.Creator = &iamtokencreator.InstanceServiceAccount{}
	if authorizedKey != nil {
		creator = &iamtokencreator.AuthorizedKey{Key: authorizedKey}
	}
	return p.iamTokens.contains(creator.CacheKey())
}

// CleanUpIamTokenMap removes expired IAM tokens from the cache.
func (p *YandexCloudProvider) CleanUpIamTokenMap() {
	p.iamTokens.cleanUp()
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
