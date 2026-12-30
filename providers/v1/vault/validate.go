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

package vault

import (
	"context"
	"errors"
	"fmt"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/external-secrets/external-secrets/runtime/esutils"
)

const (
	errInvalidCredentials     = "invalid vault credentials: %w"
	errInvalidStore           = "invalid store"
	errInvalidStoreSpec       = "invalid store spec"
	errInvalidStoreProv       = "invalid store provider"
	errInvalidVaultProv       = "invalid vault provider"
	errInvalidAppRoleRef      = "invalid Auth.AppRole.RoleRef: %w"
	errInvalidAppRoleSec      = "invalid Auth.AppRole.SecretRef: %w"
	errInvalidClientCert      = "invalid Auth.Cert.ClientCert: %w"
	errInvalidCertSec         = "invalid Auth.Cert.SecretRef: %w"
	errInvalidJwtSec          = "invalid Auth.Jwt.SecretRef: %w"
	errInvalidJwtK8sSA        = "invalid Auth.Jwt.KubernetesServiceAccountToken.ServiceAccountRef: %w"
	errInvalidKubeSA          = "invalid Auth.Kubernetes.ServiceAccountRef: %w"
	errInvalidKubeSec         = "invalid Auth.Kubernetes.SecretRef: %w"
	errInvalidLdapSec         = "invalid Auth.Ldap.SecretRef: %w"
	errInvalidTokenRef        = "invalid Auth.TokenSecretRef: %w"
	errInvalidUserPassSec     = "invalid Auth.UserPass.SecretRef: %w"
	errInvalidClientTLSCert   = "invalid ClientTLS.ClientCert: %w"
	errInvalidClientTLSSecret = "invalid ClientTLS.SecretRef: %w"
	errInvalidClientTLS       = "when provided, both ClientTLS.ClientCert and ClientTLS.SecretRef should be provided"
	errCASNotSupportedInKVv1  = "checkAndSet is not supported with Vault KV version v1"
)

// ValidateStore validates the Vault provider configuration in the SecretStore.
func (p *Provider) ValidateStore(store esv1.GenericStore) (admission.Warnings, error) {
	if store == nil {
		return nil, errors.New(errInvalidStore)
	}
	spc := store.GetSpec()
	if spc == nil {
		return nil, errors.New(errInvalidStoreSpec)
	}
	if spc.Provider == nil {
		return nil, errors.New(errInvalidStoreProv)
	}
	vaultProvider := spc.Provider.Vault
	if vaultProvider == nil {
		return nil, errors.New(errInvalidVaultProv)
	}
	if err := validateAuth(store, vaultProvider.Auth); err != nil {
		return nil, err
	}
	if err := validateClientTLS(store, vaultProvider.ClientTLS); err != nil {
		return nil, err
	}

	// Validate CAS configuration
	if vaultProvider.CheckAndSet != nil && vaultProvider.CheckAndSet.Required {
		if vaultProvider.Version == esv1.VaultKVStoreV1 {
			return nil, errors.New(errCASNotSupportedInKVv1)
		}
	}

	return nil, nil
}

func validateAuth(store esv1.GenericStore, auth *esv1.VaultAuth) error {
	if auth == nil {
		return nil
	}
	if err := validateAppRoleAuth(store, auth.AppRole); err != nil {
		return err
	}
	if err := validateCertAuth(store, auth.Cert); err != nil {
		return err
	}
	if err := validateJwtAuth(store, auth.Jwt); err != nil {
		return err
	}
	if err := validateKubernetesAuth(store, auth.Kubernetes); err != nil {
		return err
	}
	if auth.Ldap != nil {
		if err := esutils.ValidateReferentSecretSelector(store, auth.Ldap.SecretRef); err != nil {
			return fmt.Errorf(errInvalidLdapSec, err)
		}
	}
	if auth.UserPass != nil {
		if err := esutils.ValidateReferentSecretSelector(store, auth.UserPass.SecretRef); err != nil {
			return fmt.Errorf(errInvalidUserPassSec, err)
		}
	}
	if auth.TokenSecretRef != nil {
		if err := esutils.ValidateReferentSecretSelector(store, *auth.TokenSecretRef); err != nil {
			return fmt.Errorf(errInvalidTokenRef, err)
		}
	}
	return validateIamAuth(store, auth.Iam)
}

func validateAppRoleAuth(store esv1.GenericStore, auth *esv1.VaultAppRole) error {
	if auth == nil {
		return nil
	}
	// check SecretRef for valid configuration
	if err := esutils.ValidateReferentSecretSelector(store, auth.SecretRef); err != nil {
		return fmt.Errorf(errInvalidAppRoleSec, err)
	}

	// prefer .auth.appRole.roleId, fallback to .auth.appRole.roleRef, give up after that.
	if auth.RoleID == "" { // prevents further RoleID tests if .auth.appRole.roleId is given
		if auth.RoleRef != nil { // check RoleRef for valid configuration
			if err := esutils.ValidateReferentSecretSelector(store, *auth.RoleRef); err != nil {
				return fmt.Errorf(errInvalidAppRoleRef, err)
			}
		} else { // we ran out of ways to get RoleID. return an appropriate error
			return errors.New(errInvalidAppRoleID)
		}
	}
	return nil
}

func validateCertAuth(store esv1.GenericStore, auth *esv1.VaultCertAuth) error {
	if auth == nil {
		return nil
	}
	if err := esutils.ValidateReferentSecretSelector(store, auth.ClientCert); err != nil {
		return fmt.Errorf(errInvalidClientCert, err)
	}
	if err := esutils.ValidateReferentSecretSelector(store, auth.SecretRef); err != nil {
		return fmt.Errorf(errInvalidCertSec, err)
	}
	return nil
}

func validateJwtAuth(store esv1.GenericStore, auth *esv1.VaultJwtAuth) error {
	if auth == nil {
		return nil
	}
	if auth.SecretRef != nil {
		if err := esutils.ValidateReferentSecretSelector(store, *auth.SecretRef); err != nil {
			return fmt.Errorf(errInvalidJwtSec, err)
		}
	} else if auth.KubernetesServiceAccountToken != nil {
		if err := esutils.ValidateReferentServiceAccountSelector(store, auth.KubernetesServiceAccountToken.ServiceAccountRef); err != nil {
			return fmt.Errorf(errInvalidJwtK8sSA, err)
		}
	} else {
		return errors.New(errJwtNoTokenSource)
	}
	return nil
}

func validateKubernetesAuth(store esv1.GenericStore, auth *esv1.VaultKubernetesAuth) error {
	if auth == nil {
		return nil
	}
	if auth.ServiceAccountRef != nil {
		if err := esutils.ValidateReferentServiceAccountSelector(store, *auth.ServiceAccountRef); err != nil {
			return fmt.Errorf(errInvalidKubeSA, err)
		}
	}
	if auth.SecretRef != nil {
		if err := esutils.ValidateReferentSecretSelector(store, *auth.SecretRef); err != nil {
			return fmt.Errorf(errInvalidKubeSec, err)
		}
	}
	return nil
}

func validateIamAuth(store esv1.GenericStore, auth *esv1.VaultIamAuth) error {
	if auth == nil {
		return nil
	}
	if auth.JWTAuth != nil && auth.JWTAuth.ServiceAccountRef != nil {
		if err := esutils.ValidateReferentServiceAccountSelector(store, *auth.JWTAuth.ServiceAccountRef); err != nil {
			return fmt.Errorf(errInvalidTokenRef, err)
		}
	}

	if auth.SecretRef == nil {
		return nil
	}
	if err := esutils.ValidateReferentSecretSelector(store, auth.SecretRef.AccessKeyID); err != nil {
		return fmt.Errorf(errInvalidTokenRef, err)
	}
	if err := esutils.ValidateReferentSecretSelector(store, auth.SecretRef.SecretAccessKey); err != nil {
		return fmt.Errorf(errInvalidTokenRef, err)
	}
	if auth.SecretRef.SessionToken != nil {
		if err := esutils.ValidateReferentSecretSelector(store, *auth.SecretRef.SessionToken); err != nil {
			return fmt.Errorf(errInvalidTokenRef, err)
		}
	}
	return nil
}

func validateClientTLS(store esv1.GenericStore, clientTLS esv1.VaultClientTLS) error {
	if clientTLS.CertSecretRef != nil && clientTLS.KeySecretRef != nil {
		if err := esutils.ValidateReferentSecretSelector(store, *clientTLS.CertSecretRef); err != nil {
			return fmt.Errorf(errInvalidClientTLSCert, err)
		}
		if err := esutils.ValidateReferentSecretSelector(store, *clientTLS.KeySecretRef); err != nil {
			return fmt.Errorf(errInvalidClientTLSSecret, err)
		}
	} else if clientTLS.CertSecretRef != nil || clientTLS.KeySecretRef != nil {
		return errors.New(errInvalidClientTLS)
	}
	return nil
}

func (c *client) Validate() (esv1.ValidationResult, error) {
	// when using referent namespace we can not validate the token
	// because the namespace is not known yet when Validate() is called
	// from the SecretStore controller.
	if c.storeKind == esv1.ClusterSecretStoreKind && isReferentSpec(c.store) {
		return esv1.ValidationResultUnknown, nil
	}
	if c.tokenExpiryTime != nil && c.tokenExpiryTime.After(time.Now()) {
		return esv1.ValidationResultReady, nil
	}
	_, _, err := checkToken(context.Background(), c.token)
	if err != nil {
		return esv1.ValidationResultError, fmt.Errorf(errInvalidCredentials, err)
	}
	return esv1.ValidationResultReady, nil
}
