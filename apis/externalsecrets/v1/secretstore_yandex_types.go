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

package v1

import (
	esmeta "github.com/external-secrets/external-secrets/apis/meta/v1"
)

// YandexAuth defines the authentication method for the Yandex provider.
// An empty object selects the instance service account.
type YandexAuth struct {
	// The authorized key used for authentication
	// +optional
	AuthorizedKey esmeta.SecretKeySelector `json:"authorizedKeySecretRef,omitempty"`

	// WorkloadIdentity configures workload identity federation with Yandex Cloud.
	// +optional
	WorkloadIdentity *YandexWorkloadIdentity `json:"workloadIdentity,omitempty"`
}

// YandexWorkloadIdentity configures authentication with a federated workload identity.
type YandexWorkloadIdentity struct {
	// YandexCloudServiceAccountID is the ID of the Yandex Cloud service account with the federated credential.
	// +kubebuilder:validation:MinLength=1
	YandexCloudServiceAccountID string `json:"yandexCloudServiceAccountID"`

	// ServiceAccountRef selects the Kubernetes identity. Provide the audiences accepted by the federation.
	// A ClusterSecretStore must set the namespace. A SecretStore may only reference its own namespace.
	// +kubebuilder:validation:XValidation:rule="has(self.audiences) && size(self.audiences) > 0",message="at least one federation audience is required"
	ServiceAccountRef esmeta.ServiceAccountSelector `json:"serviceAccountRef"`

	// TokenExchangeEndpoint is the host:port of the Yandex Cloud token exchange service.
	// Defaults to auth.yandex.cloud. The provider's caProvider also applies to this connection.
	// +optional
	TokenExchangeEndpoint string `json:"tokenExchangeEndpoint,omitempty"`
}

// YandexCAProvider defines the configuration for Yandex custom certificate authority.
type YandexCAProvider struct {
	Certificate esmeta.SecretKeySelector `json:"certSecretRef,omitempty"`
}

// ByID configures the provider to interpret the `data.secretKey.remoteRef.key` field in ExternalSecret as secret ID.
type ByID struct{}

// ByName configures the provider to interpret the `data.secretKey.remoteRef.key` field in ExternalSecret as secret name.
type ByName struct {
	// The folder to fetch secrets from
	FolderID string `json:"folderID"`
}

// FetchingPolicy configures how the provider interprets the `data.secretKey.remoteRef.key` field in ExternalSecret.
// +kubebuilder:validation:MinProperties=1
// +kubebuilder:validation:MaxProperties=1
type FetchingPolicy struct {
	ByID   *ByID   `json:"byID,omitempty"`
	ByName *ByName `json:"byName,omitempty"`
}
