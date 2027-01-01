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

// IBMProvider configures a store to sync secrets using a IBM Cloud Secrets Manager
// backend.
type IBMProvider struct {
	// Auth configures how secret-manager authenticates with the IBM secrets manager.
	Auth IBMAuth `json:"auth"`

	// ServiceURL is the Endpoint URL that is specific to the Secrets Manager service instance
	ServiceURL *string `json:"serviceUrl,omitempty"`
}

// IBMAuth defines authentication options for connecting to IBM Cloud Secrets Manager.
// +kubebuilder:validation:MinProperties=1
// +kubebuilder:validation:MaxProperties=1
type IBMAuth struct {
	SecretRef     *IBMAuthSecretRef     `json:"secretRef,omitempty"`
	ContainerAuth *IBMAuthContainerAuth `json:"containerAuth,omitempty"`
}

// IBMAuthSecretRef contains the secret reference for IBM Cloud API key authentication.
type IBMAuthSecretRef struct {
	// The SecretAccessKey is used for authentication
	SecretAPIKey esmeta.SecretKeySelector `json:"secretApiKeySecretRef,omitempty"`

	// The IAM endpoint used to obain a token
	IAMEndpoint string `json:"iamEndpoint,omitempty"`
}

// IBMAuthContainerAuth defines container-based authentication with IAM Trusted Profile.
// +kubebuilder:validation:XValidation:rule="(has(self.profile) && size(self.profile) > 0) || (has(self.profileId) && size(self.profileId) > 0)",message="one of profile or profileId is required"
type IBMAuthContainerAuth struct {
	// the IBM Trusted Profile
	Profile string `json:"profile,omitempty"`

	// the IBM Trusted Profile ID, use it when the profile is in another account than the cluster
	ProfileID string `json:"profileId,omitempty"`

	// Location the token is mounted on the pod
	TokenLocation string `json:"tokenLocation,omitempty"`

	IAMEndpoint string `json:"iamEndpoint,omitempty"`
}
