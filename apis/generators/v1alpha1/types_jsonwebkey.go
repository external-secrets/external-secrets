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

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// JSONWebKeySpec controls the behavior of the JSON Web Key generator.
// +kubebuilder:validation:XValidation:rule="!has(self.keySize) || (has(self.alg) && (self.alg.startsWith('RS') || self.alg.startsWith('PS')))",message="keySize is only allowed for the RSA algorithms RS256, RS384, RS512, PS256, PS384 and PS512"
type JSONWebKeySpec struct {
	// Alg is the signing algorithm. It decides the key type: EC for ES*, RSA for RS* and PS*, Ed25519 for EdDSA.
	// +kubebuilder:validation:Enum=ES256;ES384;ES512;RS256;RS384;RS512;PS256;PS384;PS512;EdDSA
	// +kubebuilder:default="ES256"
	// +optional
	Alg string `json:"alg,omitempty"`

	// KeySize is the size of an RSA key in bits. Only allowed for the RS* and PS* algorithms.
	// Defaults to 3072.
	// +kubebuilder:validation:Enum=2048;3072;4096
	// +optional
	KeySize *int `json:"keySize,omitempty"`

	// Kid is the key ID written into the JWK.
	// Defaults to the RFC 7638 SHA-256 thumbprint of the key.
	// +kubebuilder:validation:MaxLength=100
	// +optional
	Kid string `json:"kid,omitempty"`

	// Use is the intended use of the key (RFC 7517). Only sig (signature) is supported.
	// +kubebuilder:validation:Enum=sig
	// +kubebuilder:default="sig"
	// +optional
	Use string `json:"use,omitempty"`
}

// JSONWebKey generates an asymmetric key pair and returns it as JSON Web Key (RFC 7517).
// The output keys are jwk (the private key), publicJwk (the public key) and kid (the key ID).
// +kubebuilder:object:root=true
// +kubebuilder:storageversion
// +kubebuilder:subresource:status
// +kubebuilder:metadata:labels="external-secrets.io/component=controller"
// +kubebuilder:resource:scope=Namespaced,categories={external-secrets, external-secrets-generators}
type JSONWebKey struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec JSONWebKeySpec `json:"spec,omitempty"`
}

// +kubebuilder:object:root=true

// JSONWebKeyList contains a list of JSONWebKey resources.
type JSONWebKeyList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []JSONWebKey `json:"items"`
}
