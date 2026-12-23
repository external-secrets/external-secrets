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
	"time"

	//nolint
	. "github.com/onsi/ginkgo/v2"
	//nolint
	. "github.com/onsi/gomega"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/external-secrets/external-secrets-e2e/framework"
	"github.com/external-secrets/external-secrets-e2e/framework/addon"
	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esmeta "github.com/external-secrets/external-secrets/apis/meta/v1"
)

type serviceAccountAuth string

const (
	kubernetesAuth serviceAccountAuth = "kubernetes"
	jwtAuth        serviceAccountAuth = "jwt"

	withKubernetesAuth        = "with kubernetes auth"
	withKubernetesAuthCluster = "with kubernetes auth and cluster store"

	kubernetesIdentitySecretName = "infisical-kubernetes-identity"
	identityIDKey                = "identityId"
)

func (s *infisicalProvider) createServiceAccountResources(identityID string) {
	ns := s.framework.Namespace.Name
	sa := &v1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:      addon.InfisicalKubernetesAuthServiceAccount,
			Namespace: ns,
		},
	}
	err := s.framework.CRClient.Create(GinkgoT().Context(), sa)
	Expect(err).ToNot(HaveOccurred())

	identity := &v1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      kubernetesIdentitySecretName,
			Namespace: ns,
		},
		Data: map[string][]byte{
			identityIDKey: []byte(identityID),
		},
	}
	err = s.framework.CRClient.Create(GinkgoT().Context(), identity)
	Expect(err).ToNot(HaveOccurred())
}

// kubernetesAuthProviderSpec authenticates through serviceAccountRef. A
// ClusterSecretStore must name the ServiceAccount namespace, so ns is set for
// it and nil for a SecretStore.
func (s *infisicalProvider) kubernetesAuthProviderSpec(ns *string) *esv1.InfisicalProvider {
	spec := s.infisicalProviderSpec(ns)
	spec.Auth = esv1.InfisicalAuth{
		KubernetesAuthCredentials: &esv1.KubernetesAuthCredentials{
			IdentityID: esmeta.SecretKeySelector{
				Name:      kubernetesIdentitySecretName,
				Key:       identityIDKey,
				Namespace: ns,
			},
			ServiceAccountRef: &esmeta.ServiceAccountSelector{
				Name:      addon.InfisicalKubernetesAuthServiceAccount,
				Namespace: ns,
				Audiences: []string{addon.InfisicalKubernetesAuthAudience},
			},
		},
	}
	return spec
}

func (s *infisicalProvider) setupServiceAccountAuth(ns *string, method serviceAccountAuth) *esv1.InfisicalProvider {
	spec := s.kubernetesAuthProviderSpec(ns)
	identityID := s.addon.KubernetesIdentityID
	if method == jwtAuth {
		refs := spec.Auth.KubernetesAuthCredentials
		spec.Auth = esv1.InfisicalAuth{
			JwtAuthCredentials: &esv1.JwtAuthCredentials{IdentityID: refs.IdentityID, ServiceAccountRef: refs.ServiceAccountRef},
		}
		identityID = s.addon.JWTIdentityID
	}
	s.createServiceAccountResources(identityID)
	return spec
}

func (s *infisicalProvider) createServiceAccountStore(method serviceAccountAuth) {
	ns := s.framework.Namespace.Name
	spec := s.setupServiceAccountAuth(nil, method)

	store := &esv1.SecretStore{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ns,
			Namespace: ns,
		},
		Spec: esv1.SecretStoreSpec{
			Provider: &esv1.SecretStoreProvider{
				Infisical: spec,
			},
		},
	}
	err := s.framework.CRClient.Create(GinkgoT().Context(), store)
	Expect(err).ToNot(HaveOccurred())
}

func (s *infisicalProvider) createServiceAccountClusterStore(method serviceAccountAuth) {
	ns := s.framework.Namespace.Name
	spec := s.setupServiceAccountAuth(&ns, method)

	store := &esv1.ClusterSecretStore{
		ObjectMeta: metav1.ObjectMeta{
			Name: clusterStoreName(s.framework),
		},
		Spec: esv1.SecretStoreSpec{
			Provider: &esv1.SecretStoreProvider{
				Infisical: spec,
			},
		},
	}
	err := s.framework.CRClient.Create(GinkgoT().Context(), store)
	Expect(err).ToNot(HaveOccurred())

	DeferCleanup(func() {
		// Cannot use the ginkgo context inside DeferCleanup, it would register
		// another cleanup. Use a plain context with a short timeout instead.
		ctx, cancel := context.WithTimeout(context.Background(), time.Second*5)
		defer cancel()
		_ = s.framework.CRClient.Delete(ctx, store)
	})
}

func useServiceAccount(prov *infisicalProvider, method serviceAccountAuth) func(*framework.TestCase) {
	return func(tc *framework.TestCase) {
		prov.createServiceAccountStore(method)
		tc.ExternalSecret.Spec.SecretStoreRef.Name = tc.Framework.Namespace.Name
	}
}

func useServiceAccountClusterStore(prov *infisicalProvider, method serviceAccountAuth) func(*framework.TestCase) {
	return func(tc *framework.TestCase) {
		prov.createServiceAccountClusterStore(method)
		tc.ExternalSecret.Spec.SecretStoreRef.Name = clusterStoreName(tc.Framework)
		tc.ExternalSecret.Spec.SecretStoreRef.Kind = esv1.ClusterSecretStoreKind
	}
}
