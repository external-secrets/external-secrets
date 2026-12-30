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

package openbao

import (
	"errors"
	"fmt"

	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/external-secrets/external-secrets/runtime/esutils"
)

const (
	errInvalidStore       = "invalid store"
	errInvalidStoreSpec   = "invalid store spec"
	errInvalidStoreProv   = "invalid store provider"
	errInvalidOpenBaoProv = "invalid OpenBao provider"
	errInvalidRef         = "invalid %s: %w"
)

// ValidateStore validates the OpenBao provider configuration in the SecretStore.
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
	baoProvider := spc.Provider.OpenBao
	if baoProvider == nil {
		return nil, errors.New(errInvalidOpenBaoProv)
	}
	if baoProvider.Auth != nil {
		return nil, validateAuth(store, baoProvider.Auth)
	}

	return nil, nil
}

func validateAuth(store esv1.GenericStore, auth *esv1.OpenBaoAuth) error {
	if auth.AppRole != nil {
		if err := validateAppRoleAuth(store, auth.AppRole); err != nil {
			return err
		}
	}
	if auth.TokenSecretRef != nil {
		if err := esutils.ValidateReferentSecretSelector(store, *auth.TokenSecretRef); err != nil {
			return fmt.Errorf(errInvalidRef, "Auth.TokenSecretRef", err)
		}
	}
	if auth.UserPass != nil {
		if err := esutils.ValidateReferentSecretSelector(store, auth.UserPass.SecretRef); err != nil {
			return fmt.Errorf(errInvalidRef, "Auth.UserPass.SecretRef", err)
		}
	}
	if auth.Kubernetes != nil {
		return validateKubernetesAuth(store, auth.Kubernetes)
	}
	return nil
}

func validateAppRoleAuth(store esv1.GenericStore, appRole *esv1.OpenBaoAppRole) error {
	if appRole.RoleRef != nil {
		if err := esutils.ValidateReferentSecretSelector(store, *appRole.RoleRef); err != nil {
			return fmt.Errorf(errInvalidRef, "Auth.AppRole.RoleRef", err)
		}
	}
	if err := esutils.ValidateReferentSecretSelector(store, appRole.SecretRef); err != nil {
		return fmt.Errorf(errInvalidRef, "Auth.AppRole.SecretRef", err)
	}
	return nil
}

func validateKubernetesAuth(store esv1.GenericStore, kubernetes *esv1.OpenBaoKubernetesAuth) error {
	if kubernetes.SecretRef != nil {
		if err := esutils.ValidateReferentSecretSelector(store, *kubernetes.SecretRef); err != nil {
			return fmt.Errorf(errInvalidRef, "Auth.Kubernetes.SecretRef", err)
		}
	}
	if kubernetes.ServiceAccountRef != nil {
		if err := esutils.ValidateReferentServiceAccountSelector(store, *kubernetes.ServiceAccountRef); err != nil {
			return fmt.Errorf(errInvalidRef, "Auth.Kubernetes.ServiceAccountRef", err)
		}
	}
	return nil
}
