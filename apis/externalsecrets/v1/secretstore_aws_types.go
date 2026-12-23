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

// AWSAuth tells the controller how to do authentication with aws.
// Only one of secretRef or jwt can be specified.
// if none is specified the controller will load credentials using the aws sdk defaults.
// +kubebuilder:validation:XValidation:rule="!(has(self.jwt) && has(self.jwt.oidcToken) && has(self.secretRef))",message="secretRef cannot be combined with jwt.oidcToken"
type AWSAuth struct {
	// +optional
	SecretRef *AWSAuthSecretRef `json:"secretRef,omitempty"`
	// +optional
	JWTAuth *AWSJWTAuth `json:"jwt,omitempty"`
}

// AWSAuthSecretRef holds secret references for AWS credentials
// both AccessKeyID and SecretAccessKey must be defined in order to properly authenticate.
type AWSAuthSecretRef struct {
	// The AccessKeyID is used for authentication
	AccessKeyID esmeta.SecretKeySelector `json:"accessKeyIDSecretRef,omitempty"`

	// The SecretAccessKey is used for authentication
	SecretAccessKey esmeta.SecretKeySelector `json:"secretAccessKeySecretRef,omitempty"`

	// The SessionToken used for authentication
	// This must be defined if AccessKeyID and SecretAccessKey are temporary credentials
	// see: https://docs.aws.amazon.com/IAM/latest/UserGuide/id_credentials_temp_use-resources.html
	// +Optional
	SessionToken *esmeta.SecretKeySelector `json:"sessionTokenSecretRef,omitempty"`
}

// AWSJWTAuth stores reference to Authenticate against AWS using service account tokens
// or a JWT stored in a Kubernetes Secret.
// Only one of serviceAccountRef or oidcToken can be specified.
// +kubebuilder:validation:MinProperties=1
// +kubebuilder:validation:MaxProperties=1
type AWSJWTAuth struct {
	ServiceAccountRef *esmeta.ServiceAccountSelector `json:"serviceAccountRef,omitempty"`

	// OIDCToken authenticates with a JWT read from a Secret, e.g. one issued
	// by an OIDC identity provider other than the cluster's service account issuer.
	// +optional
	OIDCToken *AWSOIDCTokenAuth `json:"oidcToken,omitempty"`
}

// AWSOIDCTokenAuth exchanges a JWT stored in a Kubernetes Secret for AWS credentials
// using sts:AssumeRoleWithWebIdentity.
type AWSOIDCTokenAuth struct {
	// SecretRef references a key in a Secret that holds the JWT.
	// The token is read from the Secret every time credentials are refreshed.
	// +required
	// +kubebuilder:validation:XValidation:rule="has(self.name) && has(self.key)",message="secretRef.name and secretRef.key are required"
	SecretRef esmeta.SecretKeySelector `json:"secretRef"`

	// RoleArn is the ARN of the IAM role to assume with the JWT.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=2048
	RoleArn string `json:"roleArn"`
}

// AWSServiceType is a enum that defines the service/API that is used to fetch the secrets.
// +kubebuilder:validation:Enum=SecretsManager;ParameterStore;CertificateManager
type AWSServiceType string

const (
	// AWSServiceSecretsManager is the AWS SecretsManager service.
	// see: https://docs.aws.amazon.com/secretsmanager/latest/userguide/intro.html
	AWSServiceSecretsManager AWSServiceType = "SecretsManager"
	// AWSServiceParameterStore is the AWS SystemsManager ParameterStore service.
	// see: https://docs.aws.amazon.com/systems-manager/latest/userguide/systems-manager-parameter-store.html
	AWSServiceParameterStore AWSServiceType = "ParameterStore"
	// AWSServiceCertificateManager is the AWS Certificate Manager service.
	// see: https://docs.aws.amazon.com/acm/latest/userguide/acm-overview.html
	AWSServiceCertificateManager AWSServiceType = "CertificateManager"
)

// SecretsManager defines how the provider behaves when interacting with AWS
// SecretsManager. Some of these settings are only applicable to controlling how
// secrets are deleted, and hence only apply to PushSecret (and only when
// deletionPolicy is set to Delete).
type SecretsManager struct {
	// Specifies whether to delete the secret without any recovery window. You
	// can't use both this parameter and RecoveryWindowInDays in the same call.
	// If you don't use either, then by default Secrets Manager uses a 30 day
	// recovery window.
	// see: https://docs.aws.amazon.com/secretsmanager/latest/apireference/API_DeleteSecret.html#SecretsManager-DeleteSecret-request-ForceDeleteWithoutRecovery
	// +optional
	ForceDeleteWithoutRecovery bool `json:"forceDeleteWithoutRecovery,omitempty"`
	// The number of days from 7 to 30 that Secrets Manager waits before
	// permanently deleting the secret. You can't use both this parameter and
	// ForceDeleteWithoutRecovery in the same call. If you don't use either,
	// then by default Secrets Manager uses a 30-day recovery window.
	// see: https://docs.aws.amazon.com/secretsmanager/latest/apireference/API_DeleteSecret.html#SecretsManager-DeleteSecret-request-RecoveryWindowInDays
	// +optional
	RecoveryWindowInDays int64 `json:"recoveryWindowInDays,omitempty"`
}

// Tag is a key-value pair that can be attached to an AWS resource.
// see: https://docs.aws.amazon.com/general/latest/gr/aws_tagging.html
type Tag struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// SessionTagsPolicy defines how STS session tags are handled.
// +kubebuilder:validation:Enum=None;Simple;Custom
type SessionTagsPolicy string

const (
	// SessionTagsPolicyNone is the default behavior - no session tags are added.
	SessionTagsPolicyNone SessionTagsPolicy = "None"
	// SessionTagsPolicySimple automatically adds esoNamespace, esoStoreName, and esoStoreKind
	// session tags.
	SessionTagsPolicySimple SessionTagsPolicy = "Simple"
	// SessionTagsPolicyCustom adds the tags defined in CustomSessionTags in addition to
	// the esoNamespace, esoStoreName, and esoStoreKind tags.
	SessionTagsPolicyCustom SessionTagsPolicy = "Custom"
)

// AWSProvider configures a store to sync secrets with AWS.
type AWSProvider struct {
	// Service defines which service should be used to fetch the secrets
	Service AWSServiceType `json:"service"`

	// Auth defines the information necessary to authenticate against AWS
	// if not set aws sdk will infer credentials from your environment
	// see: https://docs.aws.amazon.com/sdk-for-go/v1/developer-guide/configuring-sdk.html#specifying-credentials
	// +optional
	Auth AWSAuth `json:"auth,omitempty"`

	// Role is a Role ARN which the provider will assume
	// +optional
	Role string `json:"role,omitempty"`

	// AWS Region to be used for the provider
	Region string `json:"region"`

	// AdditionalRoles is a chained list of Role ARNs which the provider will sequentially assume before assuming the Role
	// +optional
	AdditionalRoles []string `json:"additionalRoles,omitempty"`

	// AWS External ID set on assumed IAM roles
	ExternalID string `json:"externalID,omitempty"`

	// AWS STS assume role session tags
	// +optional
	SessionTags []*Tag `json:"sessionTags,omitempty"`

	// SecretsManager defines how the provider behaves when interacting with AWS SecretsManager
	// +optional
	SecretsManager *SecretsManager `json:"secretsManager,omitempty"`

	// AWS STS assume role transitive session tags. Required when multiple rules are used with the provider
	// +optional
	TransitiveTagKeys []string `json:"transitiveTagKeys,omitempty"`

	// SessionTagsPolicy controls whether and how STS session tags are added when assuming roles.
	// None (default): no tags are added.
	// Simple: automatically adds esoNamespace (from the ExternalSecret), esoStoreName, and esoStoreKind tags.
	// Custom: adds esoNamespace, esoStoreName, and esoStoreKind plus any tags defined in CustomSessionTags.
	// Note: the IAM role must have sts:TagSession permission when using Simple or Custom.
	// +optional
	// +kubebuilder:default=None
	SessionTagsPolicy SessionTagsPolicy `json:"sessionTagsPolicy,omitempty"`

	// CustomSessionTags defines additional STS session tags to include when SessionTagsPolicy is Custom.
	// These are merged with the automatically injected esoNamespace, esoStoreName, and esoStoreKind tags.
	// +optional
	// +kubebuilder:validation:XValidation:rule="!('esoNamespace' in self) && !('esoStoreName' in self) && !('esoStoreKind' in self)",message="customSessionTags cannot contain automatically injected reserved keys: esoNamespace, esoStoreName, esoStoreKind"
	CustomSessionTags map[string]string `json:"customSessionTags,omitempty"`

	// Prefix adds a prefix to all retrieved values.
	// +optional
	Prefix string `json:"prefix,omitempty"`
}
