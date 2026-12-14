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

package bitwarden

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/external-secrets/external-secrets/runtime/esutils"
	"github.com/external-secrets/external-secrets/runtime/esutils/resolvers"
)

// Provider implements the External Secrets provider interface for Bitwarden Secrets Manager.
type Provider struct {
	kube               client.Client
	namespace          string
	store              esv1.GenericStore
	bitwardenSdkClient Client
}

// NewProvider creates a new Provider instance.
func NewProvider() esv1.Provider {
	return &Provider{}
}

// ProviderSpec returns the provider specification for registration.
func ProviderSpec() *esv1.SecretStoreProvider {
	return &esv1.SecretStoreProvider{BitwardenSecretsManager: &esv1.BitwardenSecretsManagerProvider{}}
}

// MaintenanceStatus returns the maintenance status of the provider.
func MaintenanceStatus() esv1.MaintenanceStatus {
	return esv1.MaintenanceStatusMaintained
}

// NewClient creates a new Bitwarden Secret Manager client.
func (p *Provider) NewClient(ctx context.Context, store esv1.GenericStore, kube client.Client, namespace string) (esv1.SecretsClient, error) {
	storeSpec := store.GetSpec()
	if storeSpec == nil || storeSpec.Provider == nil || storeSpec.Provider.BitwardenSecretsManager == nil {
		return nil, errors.New("no store type or wrong store type")
	}

	token, err := resolvers.SecretKeyRef(
		ctx,
		kube,
		store.GetKind(),
		namespace,
		&storeSpec.Provider.BitwardenSecretsManager.Auth.SecretRef.Credentials,
	)
	if err != nil {
		return nil, fmt.Errorf("could not resolve auth credentials: %w", err)
	}

	sdkClient, err := NewSdkClient(ctx,
		kube,
		store.GetKind(),
		namespace,
		storeSpec.Provider.BitwardenSecretsManager,
		token,
	)
	if err != nil {
		return nil, fmt.Errorf("could not create SdkClient: %w", err)
	}

	return &Provider{
		kube:               kube,
		namespace:          namespace,
		store:              store,
		bitwardenSdkClient: sdkClient,
	}, nil
}

// Capabilities returns the SecretsClient methods this provider implements.
func (p *Provider) Capabilities(_ esv1.GenericStore) esv1.SecretStoreFineCapabilities {
	return esv1.SecretStoreFineCapabilities{
		esv1.CapabilityGetSecret,
		esv1.CapabilityGetSecretMap,
		esv1.CapabilityGetAllSecrets,
		esv1.CapabilityPushSecret,
		esv1.CapabilityDeleteSecret,
		esv1.CapabilitySecretExists,
	}
}

// ValidateStore validates the store.
func (p *Provider) ValidateStore(store esv1.GenericStore) (admission.Warnings, error) {
	storeSpec := store.GetSpec()
	if storeSpec == nil {
		return admission.Warnings{}, errors.New("no store type or wrong store type")
	}

	if storeSpec.Provider == nil {
		return admission.Warnings{}, errors.New("provider not configured")
	}

	bitwardenSpec := storeSpec.Provider.BitwardenSecretsManager
	if bitwardenSpec == nil {
		return admission.Warnings{}, errors.New("bitwarden spec not configured")
	}

	if bitwardenSpec.BitwardenServerSDKURL == "" {
		return admission.Warnings{}, errors.New("bitwardenServerSDKURL not configured")
	}

	if bitwardenSpec.CAProvider == nil && bitwardenSpec.CABundle == "" {
		return admission.Warnings{
			"Neither CA nor CA bundle is configured; user is expected to provide certificate information via volume mount.",
		}, nil
	}

	return nil, nil
}

// newHTTPSClient creates a new HTTPS client with the given cert.
func newHTTPSClient(ctx context.Context, c client.Client, storeKind, namespace string, provider *esv1.BitwardenSecretsManagerProvider) (*http.Client, error) {
	cert, err := esutils.FetchCACertFromSource(ctx, esutils.CreateCertOpts{
		CABundle:   []byte(provider.CABundle),
		CAProvider: provider.CAProvider,
		StoreKind:  storeKind,
		Namespace:  namespace,
		Client:     c,
	})
	if err != nil {
		return nil, err
	}

	pool := x509.NewCertPool()
	ok := pool.AppendCertsFromPEM(cert)
	if !ok {
		return nil, errors.New("failed to append caBundle")
	}

	transport, err := esutils.CloneDefaultHTTPTransport()
	if err != nil {
		return nil, err
	}
	transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}

	return &http.Client{Transport: transport, Timeout: time.Second * 10}, nil
}
