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

package infisical

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	infisicalSdk "github.com/infisical/go-sdk"
	authv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	kclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esmeta "github.com/external-secrets/external-secrets/apis/meta/v1"
	"github.com/external-secrets/external-secrets/providers/v1/infisical/constants"
	"github.com/external-secrets/external-secrets/runtime/esutils"
	"github.com/external-secrets/external-secrets/runtime/esutils/resolvers"
	"github.com/external-secrets/external-secrets/runtime/metrics"
)

const (
	machineIdentityLoginViaUniversalAuth         = "MachineIdentityLoginViaUniversalAuth"
	machineIdentityLoginViaAzureAuth             = "MachineIdentityLoginViaAzureAuth"
	machineIdentityLoginViaGCPIDTokenAuth        = "MachineIdentityLoginViaGcpIdTokenAuth"
	machineIdentityLoginViaGcpServiceAccountAuth = "MachineIdentityLoginViaGcpServiceAccountAuth"
	machineIdentityLoginViaJwtAuth               = "MachineIdentityLoginViaJwtAuth"
	machineIdentityLoginViaLdapAuth              = "MachineIdentityLoginViaLdapAuth"
	machineIdentityLoginViaOciAuth               = "MachineIdentityLoginViaOciAuth"
	machineIdentityLoginViaKubernetesAuth        = "MachineIdentityLoginViaKubernetesAuth"
	machineIdentityLoginViaAwsAuth               = "MachineIdentityLoginViaAwsAuth"
	machineIdentityLoginViaTokenAuth             = "MachineIdentityLoginViaTokenAuth"
	revokeAccessToken                            = "RevokeAccessToken"
)

const (
	errSecretDataFormat                        = "failed to get secret data identityId %w"
	serviceAccountTokenExpirationSeconds int64 = 600
)

// Provider implements the Infisical external secrets provider.
type Provider struct {
	cancelSdkClient context.CancelFunc
	sdkClient       infisicalSdk.InfisicalClientInterface
	apiScope        *ClientScope
	authMethod      string

	// hostAPI, caCertificate and authIdentity back the project-ID resolution
	// the write endpoints need (see push_secret.go): the SecretStore carries a
	// project slug but Create/Update/Delete require the project UUID.
	hostAPI       string
	caCertificate string
	authIdentity  string
}

// ClientScope represents the scope configuration for an Infisical client.
type ClientScope struct {
	EnvironmentSlug        string
	ProjectSlug            string
	Recursive              bool
	SecretPath             string
	ExpandSecretReferences bool
}

// https://github.com/external-secrets/external-secrets/issues/644
var _ esv1.SecretsClient = &Provider{}
var _ esv1.Provider = &Provider{}

// Capabilities returns the SecretsClient methods this provider implements.
func (p *Provider) Capabilities(_ esv1.GenericStore) esv1.SecretStoreFineCapabilities {
	return esv1.SecretStoreFineCapabilities{
		esv1.CapabilityGetSecret,
		esv1.CapabilityGetSecretMap,
		esv1.CapabilityGetAllSecrets,
		esv1.CapabilityPushSecret,
		esv1.CapabilityDeleteSecret,
		esv1.CapabilitySecretExists,
		esv1.CapabilityValidate,
		esv1.CapabilityClose,
	}
}

// Each perform*Login function authenticates the SDK client and returns the
// machine-identity discriminator it resolved (the value already read for login,
// so no second credential read is needed). NewClient hashes that value into
// authIdentity to scope the project-ID cache per credential. The returned
// string is empty only when the accompanying error is non-nil.

// performUniversalAuthLogin logs in via Universal Auth and returns the client
// ID as the cache discriminator.
func performUniversalAuthLogin(
	ctx context.Context,
	store esv1.GenericStore,
	infisicalSpec *esv1.InfisicalProvider,
	sdkClient infisicalSdk.InfisicalClientInterface,
	kube kclient.Client,
	namespace string,
) (string, error) {
	universalAuthCredentials := infisicalSpec.Auth.UniversalAuthCredentials
	clientID, err := GetStoreSecretData(ctx, store, kube, namespace, universalAuthCredentials.ClientID)
	if err != nil {
		return "", err
	}

	clientSecret, err := GetStoreSecretData(ctx, store, kube, namespace, universalAuthCredentials.ClientSecret)
	if err != nil {
		return "", err
	}

	err = cachedLogin(sdkClient, infisicalSpec, machineIdentityLoginViaUniversalAuth, []string{clientID, clientSecret}, func() (infisicalSdk.MachineIdentityCredential, error) {
		return sdkClient.Auth().UniversalAuthLogin(clientID, clientSecret)
	})

	if err != nil {
		return "", fmt.Errorf("failed to authenticate via universal auth %w", err)
	}

	return clientID, nil
}

// performAzureAuthLogin logs in via Azure Auth and returns the machine
// identity ID as the cache discriminator.
func performAzureAuthLogin(
	ctx context.Context,
	store esv1.GenericStore,
	infisicalSpec *esv1.InfisicalProvider,
	sdkClient infisicalSdk.InfisicalClientInterface,
	kube kclient.Client,
	namespace string,
) (string, error) {
	azureAuthCredentials := infisicalSpec.Auth.AzureAuthCredentials
	identityID, err := GetStoreSecretData(ctx, store, kube, namespace, azureAuthCredentials.IdentityID)
	if err != nil {
		return "", fmt.Errorf("failed to get secret data id %w", err)
	}

	resource := ""
	if azureAuthCredentials.Resource.Name != "" {
		resource, err = GetStoreSecretData(ctx, store, kube, namespace, azureAuthCredentials.Resource)

		if err != nil {
			return "", fmt.Errorf("failed to get secret data resource %w", err)
		}
	}

	err = cachedLogin(sdkClient, infisicalSpec, machineIdentityLoginViaAzureAuth, []string{identityID, resource}, func() (infisicalSdk.MachineIdentityCredential, error) {
		return sdkClient.Auth().AzureAuthLogin(identityID, resource)
	})

	if err != nil {
		return "", fmt.Errorf("failed to authenticate via azure auth %w", err)
	}

	return identityID, nil
}

// performGcpIDTokenAuthLogin logs in via GCP ID-token Auth and returns the
// machine identity ID as the cache discriminator.
func performGcpIDTokenAuthLogin(
	ctx context.Context,
	store esv1.GenericStore,
	infisicalSpec *esv1.InfisicalProvider,
	sdkClient infisicalSdk.InfisicalClientInterface,
	kube kclient.Client,
	namespace string,
) (string, error) {
	gcpIDTokenAuthCredentials := infisicalSpec.Auth.GcpIDTokenAuthCredentials
	identityID, err := GetStoreSecretData(ctx, store, kube, namespace, gcpIDTokenAuthCredentials.IdentityID)
	if err != nil {
		return "", fmt.Errorf(errSecretDataFormat, err)
	}

	err = cachedLogin(sdkClient, infisicalSpec, machineIdentityLoginViaGCPIDTokenAuth, []string{identityID}, func() (infisicalSdk.MachineIdentityCredential, error) {
		return sdkClient.Auth().GcpIdTokenAuthLogin(identityID)
	})

	if err != nil {
		return "", fmt.Errorf("failed to authenticate via gcp id token auth %w", err)
	}

	return identityID, nil
}

// performGcpIamAuthLogin logs in via GCP IAM Auth and returns the machine
// identity ID as the cache discriminator.
func performGcpIamAuthLogin(
	ctx context.Context,
	store esv1.GenericStore,
	infisicalSpec *esv1.InfisicalProvider,
	sdkClient infisicalSdk.InfisicalClientInterface,
	kube kclient.Client,
	namespace string,
) (string, error) {
	gcpIamAuthCredentials := infisicalSpec.Auth.GcpIamAuthCredentials
	identityID, err := GetStoreSecretData(ctx, store, kube, namespace, gcpIamAuthCredentials.IdentityID)
	if err != nil {
		return "", fmt.Errorf(errSecretDataFormat, err)
	}

	serviceAccountKeyFilePath, err := GetStoreSecretData(ctx, store, kube, namespace, gcpIamAuthCredentials.ServiceAccountKeyFilePath)
	if err != nil {
		return "", fmt.Errorf("failed to get secret data serviceAccountKeyFilePath %w", err)
	}

	err = cachedLogin(sdkClient, infisicalSpec, machineIdentityLoginViaGcpServiceAccountAuth, []string{identityID, serviceAccountKeyFilePath}, func() (infisicalSdk.MachineIdentityCredential, error) {
		return sdkClient.Auth().GcpIamAuthLogin(identityID, serviceAccountKeyFilePath)
	})

	if err != nil {
		return "", fmt.Errorf("failed to authenticate via gcp iam auth %w", err)
	}

	return identityID, nil
}

// performJwtAuthLogin logs in via JWT Auth and returns the machine identity ID
// as the cache discriminator.
func performJwtAuthLogin(
	ctx context.Context,
	store esv1.GenericStore,
	infisicalSpec *esv1.InfisicalProvider,
	sdkClient infisicalSdk.InfisicalClientInterface,
	kube kclient.Client,
	namespace string,
) (string, error) {
	jwtAuthCredentials := infisicalSpec.Auth.JwtAuthCredentials
	identityID, err := GetStoreSecretData(ctx, store, kube, namespace, jwtAuthCredentials.IdentityID)
	if err != nil {
		return "", fmt.Errorf(errSecretDataFormat, err)
	}

	jwt, err := GetStoreSecretData(ctx, store, kube, namespace, jwtAuthCredentials.JWT)
	if err != nil {
		return "", fmt.Errorf("failed to get secret data jwt %w", err)
	}

	err = cachedLogin(sdkClient, infisicalSpec, machineIdentityLoginViaJwtAuth, []string{identityID, jwt}, func() (infisicalSdk.MachineIdentityCredential, error) {
		return sdkClient.Auth().JwtAuthLogin(identityID, jwt)
	})

	if err != nil {
		return "", fmt.Errorf("failed to authenticate via jwt auth %w", err)
	}

	return identityID, nil
}

// performLdapAuthLogin logs in via LDAP Auth and returns the machine identity
// ID as the cache discriminator.
func performLdapAuthLogin(
	ctx context.Context,
	store esv1.GenericStore,
	infisicalSpec *esv1.InfisicalProvider,
	sdkClient infisicalSdk.InfisicalClientInterface,
	kube kclient.Client,
	namespace string,
) (string, error) {
	ldapAuthCredentials := infisicalSpec.Auth.LdapAuthCredentials
	identityID, err := GetStoreSecretData(ctx, store, kube, namespace, ldapAuthCredentials.IdentityID)
	if err != nil {
		return "", fmt.Errorf(errSecretDataFormat, err)
	}

	ldapPassword, err := GetStoreSecretData(ctx, store, kube, namespace, ldapAuthCredentials.LDAPPassword)
	if err != nil {
		return "", fmt.Errorf("failed to get secret data ldapPassword %w", err)
	}

	ldapUsername, err := GetStoreSecretData(ctx, store, kube, namespace, ldapAuthCredentials.LDAPUsername)
	if err != nil {
		return "", fmt.Errorf("failed to get secret data ldapUsername %w", err)
	}

	err = cachedLogin(sdkClient, infisicalSpec, machineIdentityLoginViaLdapAuth, []string{identityID, ldapPassword, ldapUsername}, func() (infisicalSdk.MachineIdentityCredential, error) {
		return sdkClient.Auth().LdapAuthLogin(identityID, ldapPassword, ldapUsername)
	})

	if err != nil {
		return "", fmt.Errorf("failed to authenticate via ldap auth %w", err)
	}

	return identityID, nil
}

// performOciAuthLogin logs in via OCI Auth and returns the machine identity ID
// as the cache discriminator.
func performOciAuthLogin(
	ctx context.Context,
	store esv1.GenericStore,
	infisicalSpec *esv1.InfisicalProvider,
	sdkClient infisicalSdk.InfisicalClientInterface,
	kube kclient.Client,
	namespace string,
) (string, error) {
	ociAuthCredentials := infisicalSpec.Auth.OciAuthCredentials
	identityID, err := GetStoreSecretData(ctx, store, kube, namespace, ociAuthCredentials.IdentityID)
	if err != nil {
		return "", fmt.Errorf(errSecretDataFormat, err)
	}

	privateKey, err := GetStoreSecretData(ctx, store, kube, namespace, ociAuthCredentials.PrivateKey)
	if err != nil {
		return "", fmt.Errorf("failed to get secret data privateKey %w", err)
	}

	var privateKeyPassphrase *string
	var passphrase string
	if ociAuthCredentials.PrivateKeyPassphrase.Name != "" {
		passphrase, err = GetStoreSecretData(ctx, store, kube, namespace, ociAuthCredentials.PrivateKeyPassphrase)
		if err != nil {
			return "", fmt.Errorf("failed to get secret data privateKeyPassphrase %w", err)
		}
		privateKeyPassphrase = &passphrase
	}

	fingerprint, err := GetStoreSecretData(ctx, store, kube, namespace, ociAuthCredentials.Fingerprint)
	if err != nil {
		return "", fmt.Errorf("failed to get secret data fingerprint %w", err)
	}

	userID, err := GetStoreSecretData(ctx, store, kube, namespace, ociAuthCredentials.UserID)
	if err != nil {
		return "", fmt.Errorf("failed to get secret data userId %w", err)
	}

	tenancyID, err := GetStoreSecretData(ctx, store, kube, namespace, ociAuthCredentials.TenancyID)
	if err != nil {
		return "", fmt.Errorf("failed to get secret data tenancyId %w", err)
	}

	region, err := GetStoreSecretData(ctx, store, kube, namespace, ociAuthCredentials.Region)
	if err != nil {
		return "", fmt.Errorf("failed to get secret data region %w", err)
	}

	err = cachedLogin(
		sdkClient,
		infisicalSpec,
		machineIdentityLoginViaOciAuth,
		[]string{identityID, privateKey, passphrase, fingerprint, userID, tenancyID, region},
		func() (infisicalSdk.MachineIdentityCredential, error) {
			return sdkClient.Auth().OciAuthLogin(infisicalSdk.OciAuthLoginOptions{
				IdentityID:  identityID,
				PrivateKey:  privateKey,
				Passphrase:  privateKeyPassphrase,
				Fingerprint: fingerprint,
				UserID:      userID,
				TenancyID:   tenancyID,
				Region:      region,
			})
		},
	)

	if err != nil {
		return "", fmt.Errorf("failed to authenticate via oci auth %w", err)
	}

	return identityID, nil
}

// performKubernetesAuthLogin logs in via Kubernetes Auth and returns the
// machine identity ID as the cache discriminator.
func performKubernetesAuthLogin(
	ctx context.Context,
	store esv1.GenericStore,
	infisicalSpec *esv1.InfisicalProvider,
	sdkClient infisicalSdk.InfisicalClientInterface,
	kube kclient.Client,
	namespace string,
) (string, error) {
	kubernetesAuthCredentials := infisicalSpec.Auth.KubernetesAuthCredentials
	identityID, err := GetStoreSecretData(ctx, store, kube, namespace, kubernetesAuthCredentials.IdentityID)
	if err != nil {
		return "", fmt.Errorf(errSecretDataFormat, err)
	}

	if saRef := kubernetesAuthCredentials.ServiceAccountRef; saRef != nil {
		saNamespace := ""
		if saRef.Namespace != nil {
			saNamespace = *saRef.Namespace
		}
		inputs := append([]string{identityID, namespace, saNamespace, saRef.Name}, saRef.Audiences...)
		var tokenErr error
		err = cachedLogin(sdkClient, infisicalSpec, machineIdentityLoginViaKubernetesAuth, inputs, func() (infisicalSdk.MachineIdentityCredential, error) {
			token, err := createServiceAccountToken(ctx, store, kube, namespace, saRef)
			if err != nil {
				tokenErr = err
				return infisicalSdk.MachineIdentityCredential{}, err
			}
			return sdkClient.Auth().KubernetesRawServiceAccountTokenLogin(identityID, token)
		})
		if tokenErr != nil {
			return "", tokenErr
		}
	} else {
		serviceAccountTokenPath := ""
		if kubernetesAuthCredentials.ServiceAccountTokenPath.Name != "" {
			serviceAccountTokenPath, err = GetStoreSecretData(ctx, store, kube, namespace, kubernetesAuthCredentials.ServiceAccountTokenPath)
			if err != nil {
				return "", fmt.Errorf("failed to get secret data serviceAccountTokenPath %w", err)
			}
		}
		err = cachedLogin(sdkClient, infisicalSpec, machineIdentityLoginViaKubernetesAuth, []string{identityID, serviceAccountTokenPath}, func() (infisicalSdk.MachineIdentityCredential, error) {
			return sdkClient.Auth().KubernetesAuthLogin(identityID, serviceAccountTokenPath)
		})
	}

	if err != nil {
		return "", fmt.Errorf("failed to authenticate via kubernetes auth %w", err)
	}

	return identityID, nil
}

func createServiceAccountToken(ctx context.Context, store esv1.GenericStore, kube kclient.Client, namespace string, saRef *esmeta.ServiceAccountSelector) (string, error) {
	if store.GetKind() == esv1.ClusterSecretStoreKind && saRef.Namespace != nil {
		namespace = *saRef.Namespace
	}

	sa := &corev1.ServiceAccount{Name: saRef.Name, Namespace: namespace}
	tokenRequest := &authv1.TokenRequest{
		Spec: authv1.TokenRequestSpec{
			Audiences:         saRef.Audiences,
			ExpirationSeconds: new(serviceAccountTokenExpirationSeconds),
		},
	}
	if err := kube.SubResource("token").Create(ctx, sa, tokenRequest); err != nil {
		return "", fmt.Errorf("failed to create token for service account %q: %w", saRef.Name, err)
	}
	return tokenRequest.Status.Token, nil
}

// performAwsAuthLogin logs in via AWS IAM Auth and returns the machine
// identity ID as the cache discriminator.
func performAwsAuthLogin(
	ctx context.Context,
	store esv1.GenericStore,
	infisicalSpec *esv1.InfisicalProvider,
	sdkClient infisicalSdk.InfisicalClientInterface,
	kube kclient.Client,
	namespace string,
) (string, error) {
	awsAuthCredentials := infisicalSpec.Auth.AwsAuthCredentials
	identityID, err := GetStoreSecretData(ctx, store, kube, namespace, awsAuthCredentials.IdentityID)
	if err != nil {
		return "", fmt.Errorf(errSecretDataFormat, err)
	}

	err = cachedLogin(sdkClient, infisicalSpec, machineIdentityLoginViaAwsAuth, []string{identityID}, func() (infisicalSdk.MachineIdentityCredential, error) {
		return sdkClient.Auth().AwsIamAuthLogin(identityID)
	})

	if err != nil {
		return "", fmt.Errorf("failed to authenticate via aws auth %w", err)
	}

	return identityID, nil
}

// performTokenAuthLogin sets the SDK client's pre-generated access token and
// returns it as the cache discriminator (there is no separate identity ID for
// token auth).
func performTokenAuthLogin(
	ctx context.Context,
	store esv1.GenericStore,
	infisicalSpec *esv1.InfisicalProvider,
	sdkClient infisicalSdk.InfisicalClientInterface,
	kube kclient.Client,
	namespace string,
) (string, error) {
	tokenAuthCredentials := infisicalSpec.Auth.TokenAuthCredentials
	accessToken, err := GetStoreSecretData(ctx, store, kube, namespace, tokenAuthCredentials.AccessToken)
	if err != nil {
		return "", fmt.Errorf(errSecretDataFormat, err)
	}

	sdkClient.Auth().WithOrganizationSlug(infisicalSpec.SecretsScope.OrganizationSlug).SetAccessToken(accessToken)
	metrics.ObserveAPICall(constants.ProviderName, machineIdentityLoginViaTokenAuth, err)

	return accessToken, nil
}

// NewClient creates a new Infisical client.
func (p *Provider) NewClient(ctx context.Context, store esv1.GenericStore, kube kclient.Client, namespace string) (esv1.SecretsClient, error) {
	storeSpec := store.GetSpec()

	if storeSpec == nil || storeSpec.Provider == nil || storeSpec.Provider.Infisical == nil {
		return nil, errors.New("invalid infisical store")
	}

	infisicalSpec := storeSpec.Provider.Infisical

	// Fetch CA certificate if configured
	var caCertificate string
	if len(infisicalSpec.CABundle) > 0 || infisicalSpec.CAProvider != nil {
		caCert, err := esutils.FetchCACertFromSource(ctx, esutils.CreateCertOpts{
			CABundle:   infisicalSpec.CABundle,
			CAProvider: infisicalSpec.CAProvider,
			StoreKind:  store.GetObjectKind().GroupVersionKind().Kind,
			Namespace:  namespace,
			Client:     kube,
		})
		if err != nil {
			return nil, fmt.Errorf("failed to get CA certificate: %w", err)
		}
		if caCert != nil {
			caCertificate = string(caCert)
		}
	}

	ctx, cancelSdkClient := context.WithCancel(ctx)

	sdkClient := infisicalSdk.NewInfisicalClient(ctx, infisicalSdk.Config{
		SiteUrl:       infisicalSpec.HostAPI,
		CaCertificate: caCertificate,
	})
	secretPath := infisicalSpec.SecretsScope.SecretsPath
	if secretPath == "" {
		secretPath = "/"
	}

	var loginFn func(ctx context.Context, store esv1.GenericStore, infisicalSpec *esv1.InfisicalProvider, sdkClient infisicalSdk.InfisicalClientInterface, kube kclient.Client, namespace string) (string, error)
	var authMethod string
	switch {
	case infisicalSpec.Auth.UniversalAuthCredentials != nil:
		loginFn = performUniversalAuthLogin
		authMethod = machineIdentityLoginViaUniversalAuth
	case infisicalSpec.Auth.AzureAuthCredentials != nil:
		loginFn = performAzureAuthLogin
		authMethod = machineIdentityLoginViaAzureAuth
	case infisicalSpec.Auth.GcpIDTokenAuthCredentials != nil:
		loginFn = performGcpIDTokenAuthLogin
		authMethod = machineIdentityLoginViaGCPIDTokenAuth
	case infisicalSpec.Auth.GcpIamAuthCredentials != nil:
		loginFn = performGcpIamAuthLogin
		authMethod = machineIdentityLoginViaGcpServiceAccountAuth
	case infisicalSpec.Auth.JwtAuthCredentials != nil:
		loginFn = performJwtAuthLogin
		authMethod = machineIdentityLoginViaJwtAuth
	case infisicalSpec.Auth.LdapAuthCredentials != nil:
		loginFn = performLdapAuthLogin
		authMethod = machineIdentityLoginViaLdapAuth
	case infisicalSpec.Auth.OciAuthCredentials != nil:
		loginFn = performOciAuthLogin
		authMethod = machineIdentityLoginViaOciAuth
	case infisicalSpec.Auth.KubernetesAuthCredentials != nil:
		loginFn = performKubernetesAuthLogin
		authMethod = machineIdentityLoginViaKubernetesAuth
	case infisicalSpec.Auth.AwsAuthCredentials != nil:
		loginFn = performAwsAuthLogin
		authMethod = machineIdentityLoginViaAwsAuth
	case infisicalSpec.Auth.TokenAuthCredentials != nil:
		loginFn = performTokenAuthLogin
		authMethod = machineIdentityLoginViaTokenAuth
	default:
		cancelSdkClient()
		return nil, errors.New("authentication method not found")
	}

	identity, err := loginFn(ctx, store, infisicalSpec, sdkClient, kube, namespace)
	if err != nil {
		cancelSdkClient()
		return nil, err
	}

	// hostAPI mirrors the SiteUrl the SDK uses; default it the same way the SDK
	// does so the write-path project lookup targets the right instance.
	hostAPI := infisicalSpec.HostAPI
	if hostAPI == "" {
		hostAPI = "https://app.infisical.com"
	}

	return &Provider{
		cancelSdkClient: cancelSdkClient,
		sdkClient:       sdkClient,
		apiScope: &ClientScope{
			EnvironmentSlug:        infisicalSpec.SecretsScope.EnvironmentSlug,
			ProjectSlug:            infisicalSpec.SecretsScope.ProjectSlug,
			Recursive:              infisicalSpec.SecretsScope.Recursive,
			SecretPath:             secretPath,
			ExpandSecretReferences: infisicalSpec.SecretsScope.ExpandSecretReferences,
		},
		authMethod:    authMethod,
		hostAPI:       hostAPI,
		caCertificate: caCertificate,
		authIdentity:  hashAuthIdentity(authMethod, identity),
	}, nil
}

// hashAuthIdentity returns a stable, non-secret discriminator for the
// authenticating machine identity, used to scope the project-ID cache so a
// project slug reused across tenants on a shared host cannot collide. The
// identity (client ID, identity ID, or access token) comes from the login
// step, so no second credential read is needed. It is hashed so a token-auth
// credential is never held verbatim as a map key.
func hashAuthIdentity(authMethod, identity string) string {
	sum := sha256.Sum256([]byte(authMethod + "\x00" + identity))
	return hex.EncodeToString(sum[:])
}

// Close releases any resources used by the provider.
func (p *Provider) Close(_ context.Context) error {
	p.cancelSdkClient()

	// Don't revoke token if token auth was used or if the token is cached
	if p.authMethod == machineIdentityLoginViaTokenAuth || enableTokenCache && !accessTokenCache.releaseOwned(p.sdkClient.Auth().GetAccessToken()) {
		return nil
	}

	err := p.sdkClient.Auth().RevokeAccessToken()
	metrics.ObserveAPICall(constants.ProviderName, revokeAccessToken, err)

	return err
}

// GetStoreSecretData retrieves secret data from a Kubernetes secret using the provided reference.
// It handles namespace resolution and returns the secret value as a string.
func GetStoreSecretData(ctx context.Context, store esv1.GenericStore, kube kclient.Client, namespace string, secret esmeta.SecretKeySelector) (string, error) {
	secretRef := esmeta.SecretKeySelector{
		Name: secret.Name,
		Key:  secret.Key,
	}
	if secret.Namespace != nil {
		secretRef.Namespace = secret.Namespace
	}

	secretData, err := resolvers.SecretKeyRef(ctx, kube, store.GetObjectKind().GroupVersionKind().Kind, namespace, &secretRef)
	if err != nil {
		return "", err
	}
	return secretData, nil
}

// ValidateStore validates the Infisical SecretStore configuration.
// It checks for required fields and valid authentication settings.
func (p *Provider) ValidateStore(store esv1.GenericStore) (admission.Warnings, error) {
	storeSpec := store.GetSpec()
	infisicalStoreSpec := storeSpec.Provider.Infisical
	if infisicalStoreSpec == nil {
		return nil, errors.New("invalid infisical store")
	}

	if err := validateSecretsScope(infisicalStoreSpec); err != nil {
		return nil, err
	}

	if err := validateCAProvider(store, infisicalStoreSpec); err != nil {
		return nil, err
	}

	if err := validateUniversalAuth(store, infisicalStoreSpec); err != nil {
		return nil, err
	}

	if err := validateKubernetesAuth(store, infisicalStoreSpec); err != nil {
		return nil, err
	}

	return nil, nil
}

func validateSecretsScope(spec *esv1.InfisicalProvider) error {
	if spec.SecretsScope.EnvironmentSlug == "" || spec.SecretsScope.ProjectSlug == "" {
		return errors.New("secretsScope.projectSlug and secretsScope.environmentSlug cannot be empty")
	}
	return nil
}

func validateCAProvider(store esv1.GenericStore, spec *esv1.InfisicalProvider) error {
	if spec.CAProvider == nil {
		return nil
	}

	storeKind := store.GetObjectKind().GroupVersionKind().Kind
	if storeKind == esv1.ClusterSecretStoreKind && spec.CAProvider.Namespace == nil {
		return errors.New("caProvider.namespace is required for ClusterSecretStore")
	}
	if storeKind == esv1.SecretStoreKind && spec.CAProvider.Namespace != nil {
		return errors.New("caProvider.namespace must be empty with SecretStore")
	}
	return nil
}

func validateUniversalAuth(store esv1.GenericStore, spec *esv1.InfisicalProvider) error {
	if spec.Auth.UniversalAuthCredentials == nil {
		return nil
	}

	uaCredential := spec.Auth.UniversalAuthCredentials
	if err := esutils.ValidateReferentSecretSelector(store, uaCredential.ClientID); err != nil {
		return err
	}
	if err := esutils.ValidateReferentSecretSelector(store, uaCredential.ClientSecret); err != nil {
		return err
	}
	if uaCredential.ClientID.Key == "" || uaCredential.ClientSecret.Key == "" {
		return errors.New("universalAuthCredentials.clientId and universalAuthCredentials.clientSecret cannot be empty")
	}
	return nil
}

func validateKubernetesAuth(store esv1.GenericStore, spec *esv1.InfisicalProvider) error {
	k8sAuth := spec.Auth.KubernetesAuthCredentials
	if k8sAuth == nil || k8sAuth.ServiceAccountRef == nil {
		return nil
	}
	return esutils.ValidateServiceAccountSelector(store, *k8sAuth.ServiceAccountRef)
}

// NewProvider creates a new Provider instance.
func NewProvider() esv1.Provider {
	return &Provider{}
}

// ProviderSpec returns the provider specification for registration.
func ProviderSpec() *esv1.SecretStoreProvider {
	return &esv1.SecretStoreProvider{
		Infisical: &esv1.InfisicalProvider{},
	}
}

// MaintenanceStatus returns the maintenance status of the provider.
func MaintenanceStatus() esv1.MaintenanceStatus {
	return esv1.MaintenanceStatusMaintained
}
