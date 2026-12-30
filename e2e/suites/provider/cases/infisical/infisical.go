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
	//nolint
	. "github.com/onsi/ginkgo/v2"
	v1 "k8s.io/api/core/v1"

	"github.com/external-secrets/external-secrets-e2e/framework"
	"github.com/external-secrets/external-secrets-e2e/framework/addon"
	"github.com/external-secrets/external-secrets-e2e/suites/provider/cases/common"
	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esv1alpha1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1alpha1"
	"github.com/external-secrets/external-secrets/runtime/testing/fake"
)

const (
	withUniversalAuth        = "with universal auth"
	withUniversalAuthCluster = "with universal auth and cluster store"
)

// The suite seeds read-path secrets through the SDK, or through the API when
// they carry tags or metadata, and exercises the push path through the
// provider's PushSecret implementation.
// FindByNameWithPath and FindByTagWithPath are excluded because they search
// from a bare folder name, while Infisical wants an absolute folder path.
var _ = Describe("[infisical]", Label("infisical"), Ordered, func() {
	f := framework.New("infisical")
	infisical := addon.NewInfisical()
	prov := newInfisicalProvider(f, infisical)
	fakeSecretClient := fake.New()

	BeforeAll(func() {
		addon.InstallGlobalAddon(infisical)
	})

	DescribeTable("sync secrets",
		framework.TableFuncWithExternalSecret(f, prov),
		framework.Compose(withUniversalAuth, f, common.SimpleDataSync, useUniversalAuth(prov)),
		framework.Compose(withUniversalAuth, f, common.SyncWithoutTargetName, useUniversalAuth(prov)),
		framework.Compose(withUniversalAuth, f, common.JSONDataWithProperty, useUniversalAuth(prov)),
		framework.Compose(withUniversalAuth, f, common.JSONDataWithoutTargetName, useUniversalAuth(prov)),
		framework.Compose(withUniversalAuth, f, common.JSONDataWithTemplate, useUniversalAuth(prov)),
		framework.Compose(withUniversalAuth, f, common.JSONDataWithTemplateFromLiteral, useUniversalAuth(prov)),
		framework.Compose(withUniversalAuth, f, common.TemplateFromConfigmaps, useUniversalAuth(prov)),
		framework.Compose(withUniversalAuth, f, common.JSONDataFromSync, useUniversalAuth(prov)),
		framework.Compose(withUniversalAuth, f, common.JSONDataFromRewrite, useUniversalAuth(prov)),
		framework.Compose(withUniversalAuth, f, common.NestedJSONWithGJSON, useUniversalAuth(prov)),
		framework.Compose(withUniversalAuth, f, common.FindByName, useUniversalAuth(prov)),
		framework.Compose(withUniversalAuth, f, common.FindByNameAndRewrite, useUniversalAuth(prov)),
		// FindByTag seeds and finds metadata, since its keys are not the
		// reserved infisical.com/tags key. findByTagSlugs covers real tags.
		framework.Compose(withUniversalAuth, f, common.FindByTag, useUniversalAuth(prov)),
		framework.Compose(withUniversalAuth, f, findByTagSlugs, useUniversalAuth(prov)),
		framework.Compose(withUniversalAuth, f, common.DataPropertyDockerconfigJSON, useUniversalAuth(prov)),
		framework.Compose(withUniversalAuth, f, common.SSHKeySync, useUniversalAuth(prov)),
		framework.Compose(withUniversalAuth, f, common.SSHKeySyncDataProperty, useUniversalAuth(prov)),
		framework.Compose(withUniversalAuth, f, common.DecodingPolicySync, useUniversalAuth(prov)),
		framework.Compose(withUniversalAuth, f, common.StatusNotUpdatedAfterSuccessfulSync, useUniversalAuth(prov)),
		// DeletionPolicyDelete depends on GetSecret returning NoSecretErr for a
		// missing key, which the provider now does (see issue #6413).
		framework.Compose(withUniversalAuth, f, common.DeletionPolicyDelete, useUniversalAuth(prov)),
		framework.Compose(withUniversalAuth, f, findPathScopesTheSearch, useUniversalAuth(prov)),
		// one case through a ClusterSecretStore to cover the cluster-scoped path
		framework.Compose(withUniversalAuthCluster, f, common.JSONDataFromSync, useUniversalAuthClusterStore(prov)),
		// serviceAccountRef: the identity accepts only the test ServiceAccount's
		// token with its audience, so these fail if the controller logs in with
		// its own token or drops the audiences.
		framework.Compose(withKubernetesAuth, f, common.SimpleDataSync, useServiceAccount(prov, kubernetesAuth)),
		framework.Compose(withKubernetesAuthCluster, f, common.JSONDataFromSync, useServiceAccountClusterStore(prov, kubernetesAuth)),
		// JWT Auth checks the issuer and ServiceAccount subject, not the audience.
		framework.Compose("with JWT auth", f, common.SimpleDataSync, useServiceAccount(prov, jwtAuth)),
		framework.Compose("with JWT auth and cluster store", f, common.JSONDataFromSync, useServiceAccountClusterStore(prov, jwtAuth)),
	)

	DescribeTable("push secrets",
		framework.TableFuncWithPushSecret(f, prov, fakeSecretClient),
		framework.Compose(withUniversalAuth, f, pushSecretValue(prov), useUniversalAuthForPush(prov)),
		framework.Compose(withUniversalAuth, f, pushSecretDeletesOnPolicy(prov), useUniversalAuthForPush(prov)),
		framework.Compose(withUniversalAuth, f, pushSecretWithProperty(prov), useUniversalAuthForPush(prov)),
		framework.Compose(withUniversalAuth, f, pushSecretWholeSecret(prov), useUniversalAuthForPush(prov)),
		framework.Compose(withUniversalAuth, f, pushSecretUpdatesExisting(prov), useUniversalAuthForPush(prov)),
		framework.Compose(withUniversalAuth, f, pushSecretIfNotExists(prov), useUniversalAuthForPush(prov)),
		framework.Compose(withUniversalAuthCluster, f, pushSecretViaClusterStore(prov), useUniversalAuthClusterStoreForPush(prov)),
	)
})

// findPathScopesTheSearch covers #6685: without find.path reaching the request
// the provider asks from the store's scope, which is the project root here, and
// every seed below answers. Three of them are left out of the expectation for
// three different reasons. The sibling repeats DB_HOST, which is the #6230
// layout, and carries a key of its own, since the SDK collapses duplicates by
// key and could leave the in-scope value standing even if the sibling leaked in.
// The nested one is out because this store is not recursive, and a find path
// says where to look rather than how far.
func findPathScopesTheSearch(f *framework.Framework) (string, func(*framework.TestCase)) {
	return "[infisical] should search from find.path, no deeper and not into a folder that merely starts with it", func(tc *framework.TestCase) {
		root := "/find-path-" + f.Namespace.Name
		tc.Secrets = map[string]framework.SecretEntry{
			root + "/DB_HOST":            {Value: "root-value"},
			root + "/nested/API_KEY":     {Value: "nested-value"},
			root + "-other/DB_HOST":      {Value: "sibling-value"},
			root + "-other/OUT_OF_SCOPE": {Value: "sibling-only"},
		}
		tc.ExpectedSecret = &v1.Secret{
			Type: v1.SecretTypeOpaque,
			Data: map[string][]byte{
				"DB_HOST": []byte("root-value"),
			},
		}
		tc.ExternalSecret.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{
			{Find: &esv1.ExternalSecretFind{Path: &root}},
		}
	}
}

// findByTagSlugs covers the reserved find.tags key: it matches Infisical tags
// by slug, the other keys match metadata, and a secret must have all of them.
// Each of the two secrets left out lacks one entry, the tag or the metadata.
// The tag slug is the namespace name, so specs do not share tags.
func findByTagSlugs(f *framework.Framework) (string, func(*framework.TestCase)) {
	return "[infisical] should find secrets that have every listed tag and metadata entry", func(tc *framework.TestCase) {
		ns := f.Namespace.Name
		match := map[string]string{infisicalTagsKey: ns, "team": ns}
		tc.Secrets = map[string]framework.SecretEntry{
			"E2E_TAGS_MATCH":       {Value: "match", Tags: match},
			"E2E_TAGS_NO_METADATA": {Value: "tag-only", Tags: map[string]string{infisicalTagsKey: ns}},
			"E2E_TAGS_NO_TAG":      {Value: "metadata-only", Tags: map[string]string{"team": ns}},
		}
		tc.ExpectedSecret = &v1.Secret{
			Type: v1.SecretTypeOpaque,
			Data: map[string][]byte{
				"E2E_TAGS_MATCH": []byte("match"),
			},
		}
		tc.ExternalSecret.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{
			{Find: &esv1.ExternalSecretFind{Tags: match}},
		}
	}
}

func useUniversalAuth(prov *infisicalProvider) func(*framework.TestCase) {
	return func(tc *framework.TestCase) {
		prov.CreateUniversalAuthStore()
		tc.ExternalSecret.Spec.SecretStoreRef.Name = tc.Framework.Namespace.Name
	}
}

func useUniversalAuthClusterStore(prov *infisicalProvider) func(*framework.TestCase) {
	return func(tc *framework.TestCase) {
		prov.CreateUniversalAuthClusterStore()
		tc.ExternalSecret.Spec.SecretStoreRef.Name = clusterStoreName(tc.Framework)
		tc.ExternalSecret.Spec.SecretStoreRef.Kind = esv1.ClusterSecretStoreKind
	}
}

// useUniversalAuthClusterStoreForPush creates the Universal Auth
// ClusterSecretStore and points the test's PushSecret at it.
func useUniversalAuthClusterStoreForPush(prov *infisicalProvider) func(*framework.TestCase) {
	return func(tc *framework.TestCase) {
		prov.CreateUniversalAuthClusterStore()
		tc.PushSecret.Spec.SecretStoreRefs = []esv1alpha1.PushSecretStoreRef{
			{Name: clusterStoreName(tc.Framework), Kind: esv1.ClusterSecretStoreKind},
		}
	}
}

// useUniversalAuthForPush creates the namespaced Universal Auth store and points
// the test's PushSecret at it.
func useUniversalAuthForPush(prov *infisicalProvider) func(*framework.TestCase) {
	return func(tc *framework.TestCase) {
		prov.CreateUniversalAuthStore()
		tc.PushSecret.Spec.SecretStoreRefs = []esv1alpha1.PushSecretStoreRef{
			{Name: tc.Framework.Namespace.Name},
		}
	}
}
