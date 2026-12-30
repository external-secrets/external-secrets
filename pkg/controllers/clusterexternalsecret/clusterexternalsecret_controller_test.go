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

package clusterexternalsecret

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"sort"
	"testing"
	"time"

	"github.com/go-logr/logr"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/external-secrets/external-secrets/pkg/controllers/clusterexternalsecret/cesmetrics"
	ctrlmetrics "github.com/external-secrets/external-secrets/pkg/controllers/metrics"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func init() {
	ctrlmetrics.SetUpLabelNames(false)
	cesmetrics.SetUpMetrics()
}

const (
	metadataLabelName       = "kubernetes.io/metadata.name"
	testLabelKey            = "test-label-key"
	testAnnotationKey       = "test-annotation-key"
	testLabelValue          = "test-label-value"
	testAnnotationValue     = "test-annotation-value"
	updatedTestStore        = "updated-test-store"
	noLongerMatchLabelKey   = "no-longer-match-label-key"
	noLongerMatchLabelValue = "no-longer-match-label-value"
)

var (
	timeout  = time.Second * 10
	interval = time.Millisecond * 250
)

type testCase struct {
	namespaces                    []v1.Namespace
	clusterExternalSecret         func(namespaces []v1.Namespace) esv1.ClusterExternalSecret
	beforeCheck                   func(ctx context.Context, namespaces []v1.Namespace, created esv1.ClusterExternalSecret)
	expectedClusterExternalSecret func(namespaces []v1.Namespace, created esv1.ClusterExternalSecret) esv1.ClusterExternalSecret
	expectedExternalSecrets       func(namespaces []v1.Namespace, created esv1.ClusterExternalSecret) []esv1.ExternalSecret
}

var _ = Describe("ClusterExternalSecret controller", func() {
	defaultClusterExternalSecret := func() *esv1.ClusterExternalSecret {
		return &esv1.ClusterExternalSecret{
			Name: fmt.Sprintf("test-ces-%s", randString(10)),
			Spec: esv1.ClusterExternalSecretSpec{
				ExternalSecretSpec: esv1.ExternalSecretSpec{
					SecretStoreRef: esv1.SecretStoreRef{
						Name: "test-store",
					},
					Target: esv1.ExternalSecretTarget{
						Name: "test-secret",
					},
					Data: []esv1.ExternalSecretData{
						{
							SecretKey: "test-secret-key",
							RemoteRef: esv1.ExternalSecretDataRemoteRef{
								Key:            "test-remote-key",
								NullBytePolicy: esv1.ExternalSecretNullBytePolicyIgnore,
							},
						},
					},
				},
			},
		}
	}

	DescribeTable("When reconciling a ClusterExternal Secret",
		func(tc testCase) {
			ctx := context.Background()
			By("creating namespaces")
			namespaces := make([]v1.Namespace, 0, len(tc.namespaces))
			for _, ns := range tc.namespaces {
				err := k8sClient.Create(ctx, &ns)
				Expect(err).ShouldNot(HaveOccurred())
				namespaces = append(namespaces, ns)
			}

			By("creating a cluster external secret")
			ces := tc.clusterExternalSecret(tc.namespaces)
			err := k8sClient.Create(ctx, &ces)
			Expect(err).ShouldNot(HaveOccurred())

			By("running before check")
			if tc.beforeCheck != nil {
				tc.beforeCheck(ctx, namespaces, ces)
			}

			// the before check above may have updated the namespaces, so refresh them
			for i, ns := range namespaces {
				err := k8sClient.Get(ctx, types.NamespacedName{Name: ns.Name}, &ns)
				Expect(err).ShouldNot(HaveOccurred())
				namespaces[i] = ns
			}

			By("checking the cluster external secret")
			expectedCES := tc.expectedClusterExternalSecret(namespaces, ces)

			Eventually(func(g Gomega) {
				key := types.NamespacedName{Name: expectedCES.Name}
				var gotCes esv1.ClusterExternalSecret
				err = k8sClient.Get(ctx, key, &gotCes)
				g.Expect(err).ShouldNot(HaveOccurred())

				g.Expect(gotCes.Labels).To(Equal(expectedCES.Labels))
				g.Expect(gotCes.Annotations).To(Equal(expectedCES.Annotations))
				g.Expect(gotCes.Spec).To(Equal(expectedCES.Spec))
				g.Expect(gotCes.Status).To(Equal(expectedCES.Status))
			}).WithTimeout(timeout).WithPolling(interval).Should(Succeed())

			By("checking the external secrets")
			expectedESs := tc.expectedExternalSecrets(namespaces, ces)

			Eventually(func(g Gomega) {
				var gotESs []esv1.ExternalSecret //nolint:prealloc // size unknown before loop
				for _, ns := range namespaces {
					var externalSecrets esv1.ExternalSecretList
					err := k8sClient.List(ctx, &externalSecrets, crclient.InNamespace(ns.Name))
					g.Expect(err).ShouldNot(HaveOccurred())

					gotESs = append(gotESs, externalSecrets.Items...)
				}

				g.Expect(len(gotESs)).Should(Equal(len(expectedESs)))
				for _, gotES := range gotESs {
					found := false
					for _, expectedES := range expectedESs {
						if gotES.Namespace == expectedES.Namespace && gotES.Name == expectedES.Name {
							found = true
							g.Expect(gotES.Labels).To(Equal(expectedES.Labels))
							g.Expect(gotES.Annotations).To(Equal(expectedES.Annotations))
							g.Expect(gotES.Spec).To(Equal(expectedES.Spec))
						}
					}
					g.Expect(found).To(Equal(true))
				}
			}).WithTimeout(timeout).WithPolling(interval).Should(Succeed())
		},

		Entry("Should use cluster external secret name if external secret name isn't defined", testCase{
			namespaces: []v1.Namespace{
				{Name: randomNamespaceName()},
			},
			clusterExternalSecret: func(namespaces []v1.Namespace) esv1.ClusterExternalSecret {
				ces := defaultClusterExternalSecret()
				ces.Spec.NamespaceSelector = &metav1.LabelSelector{
					MatchLabels: map[string]string{metadataLabelName: namespaces[0].Name},
				}
				return *ces
			},
			expectedClusterExternalSecret: func(namespaces []v1.Namespace, created esv1.ClusterExternalSecret) esv1.ClusterExternalSecret {
				return esv1.ClusterExternalSecret{
					Name: created.Name,
					Spec: created.Spec,
					Status: esv1.ClusterExternalSecretStatus{
						ExternalSecretName:    created.Name,
						ProvisionedNamespaces: []string{namespaces[0].Name},
						Conditions: []esv1.ClusterExternalSecretStatusCondition{
							{
								Type:   esv1.ClusterExternalSecretReady,
								Status: v1.ConditionTrue,
							},
						},
					},
				}
			},
			expectedExternalSecrets: func(namespaces []v1.Namespace, created esv1.ClusterExternalSecret) []esv1.ExternalSecret {
				return []esv1.ExternalSecret{
					{
						Namespace: namespaces[0].Name,
						Name:      created.Name,
						Spec:      created.Spec.ExternalSecretSpec,
					},
				}
			},
		}),
		Entry("Should set external secret name and metadata if the fields are set", testCase{
			namespaces: []v1.Namespace{
				{Name: randomNamespaceName()},
			},
			clusterExternalSecret: func(namespaces []v1.Namespace) esv1.ClusterExternalSecret {
				ces := defaultClusterExternalSecret()
				ces.Spec.NamespaceSelector = &metav1.LabelSelector{
					MatchLabels: map[string]string{metadataLabelName: namespaces[0].Name},
				}
				ces.Spec.ExternalSecretName = "test-es"
				ces.Spec.ExternalSecretMetadata = esv1.ExternalSecretMetadata{
					Labels:      map[string]string{"test-label-key1": "test-label-value1", "test-label-key2": "test-label-value2"},
					Annotations: map[string]string{"test-annotation-key1": "test-annotation-value1", "test-annotation-key2": "test-annotation-value2"},
				}
				return *ces
			},
			expectedClusterExternalSecret: func(namespaces []v1.Namespace, created esv1.ClusterExternalSecret) esv1.ClusterExternalSecret {
				return esv1.ClusterExternalSecret{
					Name: created.Name,
					Spec: created.Spec,
					Status: esv1.ClusterExternalSecretStatus{
						ExternalSecretName:    "test-es",
						ProvisionedNamespaces: []string{namespaces[0].Name},
						Conditions: []esv1.ClusterExternalSecretStatusCondition{
							{
								Type:   esv1.ClusterExternalSecretReady,
								Status: v1.ConditionTrue,
							},
						},
					},
				}
			},
			expectedExternalSecrets: func(namespaces []v1.Namespace, created esv1.ClusterExternalSecret) []esv1.ExternalSecret {
				return []esv1.ExternalSecret{
					{
						Namespace:   namespaces[0].Name,
						Name:        "test-es",
						Labels:      map[string]string{"test-label-key1": "test-label-value1", "test-label-key2": "test-label-value2"},
						Annotations: map[string]string{"test-annotation-key1": "test-annotation-value1", "test-annotation-key2": "test-annotation-value2"},
						Spec:        created.Spec.ExternalSecretSpec,
					},
				}
			},
		}),
		Entry("Should delete old external secrets if name has changed", testCase{
			namespaces: []v1.Namespace{
				{Name: randomNamespaceName()},
			},
			clusterExternalSecret: func(namespaces []v1.Namespace) esv1.ClusterExternalSecret {
				ces := defaultClusterExternalSecret()
				ces.Spec.NamespaceSelector = &metav1.LabelSelector{
					MatchLabels: map[string]string{metadataLabelName: namespaces[0].Name},
				}
				ces.Spec.ExternalSecretName = "old-es-name"
				return *ces
			},
			beforeCheck: func(ctx context.Context, namespaces []v1.Namespace, created esv1.ClusterExternalSecret) {
				// Wait until the external secret is provisioned
				var es esv1.ExternalSecret
				Eventually(func(g Gomega) {
					key := types.NamespacedName{Namespace: namespaces[0].Name, Name: "old-es-name"}
					g.Expect(k8sClient.Get(ctx, key, &es)).ShouldNot(HaveOccurred())
				}).WithTimeout(timeout).WithPolling(interval).Should(Succeed())

				copied := created.DeepCopy()
				copied.Spec.ExternalSecretName = "new-es-name"
				Expect(k8sClient.Patch(ctx, copied, crclient.MergeFrom(created.DeepCopy()))).ShouldNot(HaveOccurred())
			},
			expectedClusterExternalSecret: func(namespaces []v1.Namespace, created esv1.ClusterExternalSecret) esv1.ClusterExternalSecret {
				updatedSpec := created.Spec.DeepCopy()
				updatedSpec.ExternalSecretName = "new-es-name"

				return esv1.ClusterExternalSecret{
					Name: created.Name,
					Spec: *updatedSpec,
					Status: esv1.ClusterExternalSecretStatus{
						ExternalSecretName:    "new-es-name",
						ProvisionedNamespaces: []string{namespaces[0].Name},
						Conditions: []esv1.ClusterExternalSecretStatusCondition{
							{
								Type:   esv1.ClusterExternalSecretReady,
								Status: v1.ConditionTrue,
							},
						},
					},
				}
			},
			expectedExternalSecrets: func(namespaces []v1.Namespace, created esv1.ClusterExternalSecret) []esv1.ExternalSecret {
				return []esv1.ExternalSecret{
					{
						Namespace: namespaces[0].Name,
						Name:      "new-es-name",
						Spec:      created.Spec.ExternalSecretSpec,
					},
				}
			},
		}),
		Entry("Should update external secret if the fields change", testCase{
			namespaces: []v1.Namespace{
				{Name: randomNamespaceName()},
			},
			clusterExternalSecret: func(namespaces []v1.Namespace) esv1.ClusterExternalSecret {
				ces := defaultClusterExternalSecret()
				ces.Spec.NamespaceSelector = &metav1.LabelSelector{
					MatchLabels: map[string]string{metadataLabelName: namespaces[0].Name},
				}
				return *ces
			},
			beforeCheck: func(ctx context.Context, namespaces []v1.Namespace, created esv1.ClusterExternalSecret) {
				// Wait until the external secret is provisioned
				var es esv1.ExternalSecret
				Eventually(func(g Gomega) {
					key := types.NamespacedName{Namespace: namespaces[0].Name, Name: created.Name}
					g.Expect(k8sClient.Get(ctx, key, &es)).ShouldNot(HaveOccurred())
					g.Expect(len(es.Labels)).Should(Equal(0))
					g.Expect(len(es.Annotations)).Should(Equal(0))
					g.Expect(es.Spec).Should(Equal(created.Spec.ExternalSecretSpec))
				}).WithTimeout(timeout).WithPolling(interval).Should(Succeed())

				copied := created.DeepCopy()
				copied.Spec.ExternalSecretMetadata = esv1.ExternalSecretMetadata{
					Labels:      map[string]string{testLabelKey: testLabelValue},
					Annotations: map[string]string{testAnnotationKey: testAnnotationValue},
				}
				copied.Spec.ExternalSecretSpec.SecretStoreRef.Name = updatedTestStore
				Expect(k8sClient.Patch(ctx, copied, crclient.MergeFrom(created.DeepCopy()))).ShouldNot(HaveOccurred())
			},
			expectedClusterExternalSecret: func(namespaces []v1.Namespace, created esv1.ClusterExternalSecret) esv1.ClusterExternalSecret {
				updatedSpec := created.Spec.DeepCopy()
				updatedSpec.ExternalSecretMetadata = esv1.ExternalSecretMetadata{
					Labels:      map[string]string{testLabelKey: testLabelValue},
					Annotations: map[string]string{testAnnotationKey: testAnnotationValue},
				}
				updatedSpec.ExternalSecretSpec.SecretStoreRef.Name = updatedTestStore

				return esv1.ClusterExternalSecret{
					Name: created.Name,
					Spec: *updatedSpec,
					Status: esv1.ClusterExternalSecretStatus{
						ExternalSecretName:    created.Name,
						ProvisionedNamespaces: []string{namespaces[0].Name},
						Conditions: []esv1.ClusterExternalSecretStatusCondition{
							{
								Type:   esv1.ClusterExternalSecretReady,
								Status: v1.ConditionTrue,
							},
						},
					},
				}
			},
			expectedExternalSecrets: func(namespaces []v1.Namespace, created esv1.ClusterExternalSecret) []esv1.ExternalSecret {
				updatedSpec := created.Spec.ExternalSecretSpec.DeepCopy()
				updatedSpec.SecretStoreRef.Name = updatedTestStore

				return []esv1.ExternalSecret{
					{
						Namespace:   namespaces[0].Name,
						Name:        created.Name,
						Labels:      map[string]string{testLabelKey: testLabelValue},
						Annotations: map[string]string{testAnnotationKey: testAnnotationValue},
						Spec:        *updatedSpec,
					},
				}
			},
		}),
		Entry("Should not overwrite existing external secrets and error out if one is present", testCase{
			namespaces: []v1.Namespace{
				{Name: randomNamespaceName()},
			},
			clusterExternalSecret: func(namespaces []v1.Namespace) esv1.ClusterExternalSecret {
				ces := defaultClusterExternalSecret()
				ces.Spec.NamespaceSelector = &metav1.LabelSelector{
					MatchLabels: map[string]string{metadataLabelName: namespaces[0].Name},
				}

				es := &esv1.ExternalSecret{
					Name:      ces.Name,
					Namespace: namespaces[0].Name,
				}
				Expect(k8sClient.Create(context.Background(), es)).ShouldNot(HaveOccurred())

				return *ces
			},
			expectedClusterExternalSecret: func(namespaces []v1.Namespace, created esv1.ClusterExternalSecret) esv1.ClusterExternalSecret {
				return esv1.ClusterExternalSecret{
					Name: created.Name,
					Spec: created.Spec,
					Status: esv1.ClusterExternalSecretStatus{
						ExternalSecretName: created.Name,
						FailedNamespaces: []esv1.ClusterExternalSecretNamespaceFailure{
							{
								Namespace: namespaces[0].Name,
								Reason:    "external secret already exists in namespace",
							},
						},
						Conditions: []esv1.ClusterExternalSecretStatusCondition{
							{
								Type:    esv1.ClusterExternalSecretReady,
								Status:  v1.ConditionFalse,
								Message: "one or more namespaces failed",
							},
						},
					},
				}
			},
			expectedExternalSecrets: func(namespaces []v1.Namespace, created esv1.ClusterExternalSecret) []esv1.ExternalSecret {
				return []esv1.ExternalSecret{
					{
						Namespace: namespaces[0].Name,
						Name:      created.Name,
						Spec: esv1.ExternalSecretSpec{
							Target: esv1.ExternalSecretTarget{
								CreationPolicy: "Owner",
								DeletionPolicy: "Retain",
							},
							RefreshInterval: &metav1.Duration{Duration: time.Hour},
						},
					},
				}
			},
		}),
		Entry("Should crate an external secret if one with the same name has been deleted", testCase{
			namespaces: []v1.Namespace{
				{Name: randomNamespaceName()},
			},
			clusterExternalSecret: func(namespaces []v1.Namespace) esv1.ClusterExternalSecret {
				ces := defaultClusterExternalSecret()
				ces.Spec.NamespaceSelector = &metav1.LabelSelector{
					MatchLabels: map[string]string{metadataLabelName: namespaces[0].Name},
				}

				es := &esv1.ExternalSecret{
					Name:      ces.Name,
					Namespace: namespaces[0].Name,
				}
				Expect(k8sClient.Create(context.Background(), es)).ShouldNot(HaveOccurred())
				return *ces
			},
			beforeCheck: func(ctx context.Context, namespaces []v1.Namespace, created esv1.ClusterExternalSecret) {
				ces := esv1.ClusterExternalSecret{}
				Eventually(func(g Gomega) {
					key := types.NamespacedName{Namespace: created.Namespace, Name: created.Name}
					g.Expect(k8sClient.Get(ctx, key, &ces)).ShouldNot(HaveOccurred())
					g.Expect(len(ces.Status.FailedNamespaces)).Should(Equal(1))
				}).WithTimeout(timeout).WithPolling(interval).Should(Succeed())

				es := &esv1.ExternalSecret{
					Name:      ces.Name,
					Namespace: namespaces[0].Name,
				}
				Expect(k8sClient.Delete(ctx, es)).ShouldNot(HaveOccurred())
			},
			expectedClusterExternalSecret: func(namespaces []v1.Namespace, created esv1.ClusterExternalSecret) esv1.ClusterExternalSecret {
				return esv1.ClusterExternalSecret{
					Name: created.Name,
					Spec: created.Spec,
					Status: esv1.ClusterExternalSecretStatus{
						ExternalSecretName:    created.Name,
						ProvisionedNamespaces: []string{namespaces[0].Name},
						Conditions: []esv1.ClusterExternalSecretStatusCondition{
							{
								Type:   esv1.ClusterExternalSecretReady,
								Status: v1.ConditionTrue,
							},
						},
					},
				}
			},
			expectedExternalSecrets: func(namespaces []v1.Namespace, created esv1.ClusterExternalSecret) []esv1.ExternalSecret {
				return []esv1.ExternalSecret{
					{
						Namespace: namespaces[0].Name,
						Name:      created.Name,
						Spec:      created.Spec.ExternalSecretSpec,
					},
				}
			},
		}),
		Entry("Should delete external secrets when namespaces no longer match", testCase{
			namespaces: []v1.Namespace{
				{
					Name:   randomNamespaceName(),
					Labels: map[string]string{noLongerMatchLabelKey: noLongerMatchLabelValue},
				},
				{
					Name:   randomNamespaceName(),
					Labels: map[string]string{noLongerMatchLabelKey: noLongerMatchLabelValue},
				},
			},
			clusterExternalSecret: func(_ []v1.Namespace) esv1.ClusterExternalSecret {
				ces := defaultClusterExternalSecret()
				ces.Spec.RefreshInterval = &metav1.Duration{Duration: 100 * time.Millisecond}
				ces.Spec.NamespaceSelector = &metav1.LabelSelector{
					MatchLabels: map[string]string{noLongerMatchLabelKey: noLongerMatchLabelValue},
				}
				return *ces
			},
			beforeCheck: func(ctx context.Context, namespaces []v1.Namespace, created esv1.ClusterExternalSecret) {
				// Wait until the target ESs have been created
				Eventually(func(g Gomega) {
					for _, ns := range namespaces {
						key := types.NamespacedName{Namespace: ns.Name, Name: created.Name}
						g.Expect(k8sClient.Get(ctx, key, &esv1.ExternalSecret{})).ShouldNot(HaveOccurred())
					}
				}).WithTimeout(timeout).WithPolling(interval).Should(Succeed())

				// Retry on conflict since controller may be updating namespace with finalizers
				Eventually(func() error {
					var ns v1.Namespace
					if err := k8sClient.Get(ctx, types.NamespacedName{Name: namespaces[0].Name}, &ns); err != nil {
						return err
					}
					ns.Labels = map[string]string{}
					return k8sClient.Update(ctx, &ns)
				}).WithTimeout(timeout).WithPolling(interval).Should(Succeed())
			},
			expectedClusterExternalSecret: func(namespaces []v1.Namespace, created esv1.ClusterExternalSecret) esv1.ClusterExternalSecret {
				return esv1.ClusterExternalSecret{
					Name: created.Name,
					Spec: created.Spec,
					Status: esv1.ClusterExternalSecretStatus{
						ExternalSecretName:    created.Name,
						ProvisionedNamespaces: []string{namespaces[1].Name},
						Conditions: []esv1.ClusterExternalSecretStatusCondition{
							{
								Type:   esv1.ClusterExternalSecretReady,
								Status: v1.ConditionTrue,
							},
						},
					},
				}
			},
			expectedExternalSecrets: func(namespaces []v1.Namespace, created esv1.ClusterExternalSecret) []esv1.ExternalSecret {
				return []esv1.ExternalSecret{
					{
						Namespace: namespaces[1].Name,
						Name:      created.Name,
						Spec:      created.Spec.ExternalSecretSpec,
					},
				}
			},
		}),
		Entry("Should sync with match expression", testCase{
			namespaces: []v1.Namespace{
				{
					Name:   randomNamespaceName(),
					Labels: map[string]string{"prefix": "foo"},
				},
				{
					Name:   randomNamespaceName(),
					Labels: map[string]string{"prefix": "bar"},
				},
				{
					Name:   randomNamespaceName(),
					Labels: map[string]string{"prefix": "baz"},
				},
			},
			clusterExternalSecret: func(_ []v1.Namespace) esv1.ClusterExternalSecret {
				ces := defaultClusterExternalSecret()
				ces.Spec.RefreshInterval = &metav1.Duration{Duration: 100 * time.Millisecond}
				ces.Spec.NamespaceSelector = &metav1.LabelSelector{
					MatchExpressions: []metav1.LabelSelectorRequirement{
						{
							Key:      "prefix",
							Operator: metav1.LabelSelectorOpIn,
							Values:   []string{"foo", "bar"}, // "baz" is excluded
						},
					},
				}
				return *ces
			},
			expectedClusterExternalSecret: func(namespaces []v1.Namespace, created esv1.ClusterExternalSecret) esv1.ClusterExternalSecret {
				provisionedNamespaces := []string{namespaces[0].Name, namespaces[1].Name}
				sort.Strings(provisionedNamespaces)
				return esv1.ClusterExternalSecret{
					Name: created.Name,
					Spec: created.Spec,
					Status: esv1.ClusterExternalSecretStatus{
						ExternalSecretName:    created.Name,
						ProvisionedNamespaces: provisionedNamespaces,
						Conditions: []esv1.ClusterExternalSecretStatusCondition{
							{
								Type:   esv1.ClusterExternalSecretReady,
								Status: v1.ConditionTrue,
							},
						},
					},
				}
			},
			expectedExternalSecrets: func(namespaces []v1.Namespace, created esv1.ClusterExternalSecret) []esv1.ExternalSecret {
				return []esv1.ExternalSecret{
					{
						Namespace: namespaces[0].Name,
						Name:      created.Name,
						Spec:      created.Spec.ExternalSecretSpec,
					},
					{
						Namespace: namespaces[1].Name,
						Name:      created.Name,
						Spec:      created.Spec.ExternalSecretSpec,
					},
				}
			},
		}),
		Entry("Should be ready if no namespace matches", testCase{
			namespaces: []v1.Namespace{
				{
					Name: randomNamespaceName(),
				},
			},
			clusterExternalSecret: func(_ []v1.Namespace) esv1.ClusterExternalSecret {
				ces := defaultClusterExternalSecret()
				ces.Spec.NamespaceSelector = &metav1.LabelSelector{
					MatchLabels: map[string]string{metadataLabelName: "no-namespace-matches"},
				}
				return *ces
			},
			expectedClusterExternalSecret: func(_ []v1.Namespace, created esv1.ClusterExternalSecret) esv1.ClusterExternalSecret {
				return esv1.ClusterExternalSecret{
					Name: created.Name,
					Spec: created.Spec,
					Status: esv1.ClusterExternalSecretStatus{
						ExternalSecretName: created.Name,
						Conditions: []esv1.ClusterExternalSecretStatusCondition{
							{
								Type:   esv1.ClusterExternalSecretReady,
								Status: v1.ConditionTrue,
							},
						},
					},
				}
			},
			expectedExternalSecrets: func(_ []v1.Namespace, _ esv1.ClusterExternalSecret) []esv1.ExternalSecret {
				return []esv1.ExternalSecret{}
			},
		}),
		Entry("Should be ready if namespace is selected via the namespace selectors", testCase{
			namespaces: []v1.Namespace{
				{
					Name: "namespace1",
					Labels: map[string]string{
						"key": "value1",
					},
				},
				{
					Name: "namespace2",
					Labels: map[string]string{
						"key": "value2",
					},
				},
				{
					Name: "namespace3",
					Labels: map[string]string{
						"key": "value3",
					},
				},
			},
			clusterExternalSecret: func(_ []v1.Namespace) esv1.ClusterExternalSecret {
				ces := defaultClusterExternalSecret()
				ces.Spec.NamespaceSelectors = []*metav1.LabelSelector{
					{
						MatchLabels: map[string]string{"key": "value1"},
					},
					{
						MatchLabels: map[string]string{"key": "value2"},
					},
				}
				return *ces
			},
			expectedClusterExternalSecret: func(_ []v1.Namespace, created esv1.ClusterExternalSecret) esv1.ClusterExternalSecret {
				return esv1.ClusterExternalSecret{
					Name: created.Name,
					Spec: created.Spec,
					Status: esv1.ClusterExternalSecretStatus{
						ExternalSecretName: created.Name,
						ProvisionedNamespaces: []string{
							"namespace1",
							"namespace2",
						},
						Conditions: []esv1.ClusterExternalSecretStatusCondition{
							{
								Type:   esv1.ClusterExternalSecretReady,
								Status: v1.ConditionTrue,
							},
						},
					},
				}
			},
			expectedExternalSecrets: func(_ []v1.Namespace, created esv1.ClusterExternalSecret) []esv1.ExternalSecret {
				return []esv1.ExternalSecret{
					{
						Namespace: "namespace1",
						Name:      created.Name,
						Spec:      created.Spec.ExternalSecretSpec,
					},
					{
						Namespace: "namespace2",
						Name:      created.Name,
						Spec:      created.Spec.ExternalSecretSpec,
					},
				}
			},
		}),
		Entry("Should be ready if namespace is selected via namespaces", testCase{
			namespaces: []v1.Namespace{
				{
					Name: "not-matching-namespace",
				},
			},
			clusterExternalSecret: func(_ []v1.Namespace) esv1.ClusterExternalSecret {
				ces := defaultClusterExternalSecret()
				// does-not-exists tests that we would continue on to the next and not stop if the
				// namespace hasn't been created yet.
				ces.Spec.Namespaces = []string{"does-not-exist", "not-matching-namespace"}
				return *ces
			},
			expectedClusterExternalSecret: func(_ []v1.Namespace, created esv1.ClusterExternalSecret) esv1.ClusterExternalSecret {
				return esv1.ClusterExternalSecret{
					Name: created.Name,
					Spec: created.Spec,
					Status: esv1.ClusterExternalSecretStatus{
						ExternalSecretName: created.Name,
						ProvisionedNamespaces: []string{
							"not-matching-namespace",
						},
						Conditions: []esv1.ClusterExternalSecretStatusCondition{
							{
								Type:   esv1.ClusterExternalSecretReady,
								Status: v1.ConditionTrue,
							},
						},
					},
				}
			},
			expectedExternalSecrets: func(_ []v1.Namespace, created esv1.ClusterExternalSecret) []esv1.ExternalSecret {
				return []esv1.ExternalSecret{
					{
						Namespace: "not-matching-namespace",
						Name:      created.Name,
						Spec:      created.Spec.ExternalSecretSpec,
					},
				}
			},
		}),
		Entry("Should propagate the force-sync annotation", testCase{
			namespaces: []v1.Namespace{
				{Name: randomNamespaceName()},
			},
			clusterExternalSecret: func(namespaces []v1.Namespace) esv1.ClusterExternalSecret {
				ces := defaultClusterExternalSecret()
				ces.Annotations = map[string]string{esv1.AnnotationForceSync: "true"}
				ces.Spec.NamespaceSelector = &metav1.LabelSelector{
					MatchLabels: map[string]string{metadataLabelName: namespaces[0].Name},
				}
				return *ces
			},
			expectedClusterExternalSecret: func(namespaces []v1.Namespace, created esv1.ClusterExternalSecret) esv1.ClusterExternalSecret {
				return esv1.ClusterExternalSecret{
					Name:        created.Name,
					Annotations: map[string]string{esv1.AnnotationForceSync: "true"},
					Spec:        created.Spec,
					Status: esv1.ClusterExternalSecretStatus{
						ExternalSecretName:    created.Name,
						ProvisionedNamespaces: []string{namespaces[0].Name},
						Conditions: []esv1.ClusterExternalSecretStatusCondition{
							{
								Type:   esv1.ClusterExternalSecretReady,
								Status: v1.ConditionTrue,
							},
						},
					},
				}
			},
			expectedExternalSecrets: func(namespaces []v1.Namespace, created esv1.ClusterExternalSecret) []esv1.ExternalSecret {
				return []esv1.ExternalSecret{
					{
						Namespace:   namespaces[0].Name,
						Name:        created.Name,
						Annotations: map[string]string{esv1.AnnotationForceSync: "true"},
						Spec:        created.Spec.ExternalSecretSpec,
					},
				}
			},
		}),
		Entry("Should prune the force-sync annotation", testCase{
			namespaces: []v1.Namespace{
				{Name: randomNamespaceName()},
			},
			clusterExternalSecret: func(namespaces []v1.Namespace) esv1.ClusterExternalSecret {
				ces := defaultClusterExternalSecret()
				ces.Annotations = map[string]string{esv1.AnnotationForceSync: "true"}
				ces.Spec.NamespaceSelector = &metav1.LabelSelector{
					MatchLabels: map[string]string{metadataLabelName: namespaces[0].Name},
				}
				return *ces
			},
			beforeCheck: func(ctx context.Context, namespaces []v1.Namespace, created esv1.ClusterExternalSecret) {
				// Wait until the external secret is provisioned and has
				// the force-sync annotation
				var es esv1.ExternalSecret
				Eventually(func(g Gomega) {
					key := types.NamespacedName{Namespace: namespaces[0].Name, Name: created.Name}
					g.Expect(k8sClient.Get(ctx, key, &es)).ShouldNot(HaveOccurred())
					g.Expect(len(es.Annotations)).Should(Equal(1))
					g.Expect(es.Spec).Should(Equal(created.Spec.ExternalSecretSpec))
				}).WithTimeout(timeout).WithPolling(interval).Should(Succeed())

				// Prune the force-sync annotation
				copied := created.DeepCopy()
				delete(copied.Annotations, esv1.AnnotationForceSync)
				Expect(k8sClient.Patch(ctx, copied, crclient.MergeFrom(created.DeepCopy()))).ShouldNot(HaveOccurred())
			},
			expectedClusterExternalSecret: func(namespaces []v1.Namespace, created esv1.ClusterExternalSecret) esv1.ClusterExternalSecret {
				return esv1.ClusterExternalSecret{
					Name: created.Name,
					Spec: created.Spec,
					Status: esv1.ClusterExternalSecretStatus{
						ExternalSecretName:    created.Name,
						ProvisionedNamespaces: []string{namespaces[0].Name},
						Conditions: []esv1.ClusterExternalSecretStatusCondition{
							{
								Type:   esv1.ClusterExternalSecretReady,
								Status: v1.ConditionTrue,
							},
						},
					},
				}
			},
			expectedExternalSecrets: func(namespaces []v1.Namespace, created esv1.ClusterExternalSecret) []esv1.ExternalSecret {
				return []esv1.ExternalSecret{
					{
						Namespace: namespaces[0].Name,
						Name:      created.Name,
						Spec:      created.Spec.ExternalSecretSpec,
					},
				}
			},
		}),
	)
})

var letterRunes = []rune("abcdefghijklmnopqrstuvwxyz")

// Releases before 3.0 set a finalizer on each ClusterExternalSecret and on each namespace it selected.
var _ = Describe("ClusterExternalSecret legacy finalizers", func() {
	It("are removed from a namespace, without a ClusterExternalSecret and without touching other finalizers", func() {
		ctx := context.Background()
		ns := v1.Namespace{
			Name: randomNamespaceName(),
			Finalizers: []string{
				legacyNamespaceFinalizerPrefix + "deleted-long-ago",
				"example.com/keep",
				legacyNamespaceFinalizerPrefix + "another",
			},
		}
		Expect(k8sClient.Create(ctx, &ns)).To(Succeed())

		Eventually(func(g Gomega) {
			var got v1.Namespace
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: ns.Name}, &got)).To(Succeed())
			g.Expect(got.Finalizers).To(Equal([]string{"example.com/keep"}))
		}).WithTimeout(timeout).WithPolling(interval).Should(Succeed())
	})

	It("are removed from a ClusterExternalSecret, whose deletion then waits for nothing", func() {
		ctx := context.Background()
		ces := unselectingClusterExternalSecret()
		ces.Finalizers = []string{ClusterExternalSecretFinalizer}
		Expect(k8sClient.Create(ctx, ces)).To(Succeed())

		key := types.NamespacedName{Name: ces.Name}
		Eventually(func(g Gomega) {
			var got esv1.ClusterExternalSecret
			g.Expect(k8sClient.Get(ctx, key, &got)).To(Succeed())
			g.Expect(got.Finalizers).To(BeEmpty())
			// The controller got past the cleanup and reconciled: it did not add a finalizer back.
			g.Expect(got.Status.Conditions).NotTo(BeEmpty())
		}).WithTimeout(timeout).WithPolling(interval).Should(Succeed())

		Expect(k8sClient.Delete(ctx, ces)).To(Succeed())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, &esv1.ClusterExternalSecret{}))).To(BeTrue())
	})
})

// What a ClusterExternalSecret has to clean up is what it owns, wherever that is.
var _ = Describe("ClusterExternalSecret ownership", func() {
	It("deletes an ExternalSecret it owns in a namespace its status never listed", func() {
		ctx := context.Background()
		ns := v1.Namespace{Name: randomNamespaceName()}
		Expect(k8sClient.Create(ctx, &ns)).To(Succeed())

		ces := unselectingClusterExternalSecret()
		Expect(k8sClient.Create(ctx, ces)).To(Succeed())

		owned := &esv1.ExternalSecret{Name: "owned", Namespace: ns.Name, Spec: ces.Spec.ExternalSecretSpec}
		Expect(controllerutil.SetControllerReference(ces, owned, scheme.Scheme)).To(Succeed())
		Expect(k8sClient.Create(ctx, owned)).To(Succeed())
		notOwned := &esv1.ExternalSecret{Name: "not-owned", Namespace: ns.Name, Spec: ces.Spec.ExternalSecretSpec}
		Expect(k8sClient.Create(ctx, notOwned)).To(Succeed())

		Eventually(func() bool {
			return apierrors.IsNotFound(k8sClient.Get(ctx, crclient.ObjectKeyFromObject(owned), &esv1.ExternalSecret{}))
		}).WithTimeout(timeout).WithPolling(interval).Should(BeTrue())
		Expect(k8sClient.Get(ctx, crclient.ObjectKeyFromObject(notOwned), &esv1.ExternalSecret{})).To(Succeed())
	})
})

// unselectingClusterExternalSecret returns a ClusterExternalSecret that selects no namespace.
func unselectingClusterExternalSecret() *esv1.ClusterExternalSecret {
	return &esv1.ClusterExternalSecret{
		Name: fmt.Sprintf("test-ces-%s", randString(10)),
		Spec: esv1.ClusterExternalSecretSpec{
			NamespaceSelectors: []*metav1.LabelSelector{
				{MatchLabels: map[string]string{noLongerMatchLabelKey: "no-namespace-matches"}},
			},
			ExternalSecretSpec: esv1.ExternalSecretSpec{
				SecretStoreRef: esv1.SecretStoreRef{Name: "test-store"},
				Target:         esv1.ExternalSecretTarget{Name: "test-secret"},
				Data: []esv1.ExternalSecretData{{
					SecretKey: "test-secret-key",
					RemoteRef: esv1.ExternalSecretDataRemoteRef{Key: "test-remote-key"},
				}},
			},
		},
	}
}

func randString(n int) string {
	b := make([]rune, n)
	for i := range b {
		b[i] = letterRunes[rand.Intn(len(letterRunes))]
	}
	return string(b)
}

func randomNamespaceName() string {
	return fmt.Sprintf("testns-%s", randString(10))
}

// namespaceTerminating is the error the NamespaceLifecycle admission plugin returns for a create
// in a namespace that is being deleted.
func namespaceTerminating() error {
	err := apierrors.NewForbidden(schema.GroupResource{Group: esv1.Group, Resource: "externalsecrets"}, "es",
		errors.New("unable to create new content in namespace ns because it is being terminated"))
	err.ErrStatus.Details.Causes = []metav1.StatusCause{{Type: v1.NamespaceTerminatingCause}}
	return err
}

// A namespace deleted after it was listed is neither provisioned nor failed.
func TestGatherProvisionedNamespacesSkipsTerminatingNamespace(t *testing.T) {
	g := NewWithT(t)
	g.Expect(esv1.AddToScheme(scheme.Scheme)).To(Succeed())

	r := &Reconciler{
		Client: fake.NewClientBuilder().WithScheme(scheme.Scheme).WithInterceptorFuncs(interceptor.Funcs{
			Create: func(context.Context, crclient.WithWatch, crclient.Object, ...crclient.CreateOption) error {
				return namespaceTerminating()
			},
		}).Build(),
		Scheme: scheme.Scheme,
	}
	ces := &esv1.ClusterExternalSecret{Name: "ces", UID: "ces-uid"}
	failedNamespaces := map[string]error{}

	provisioned := r.gatherProvisionedNamespaces(context.Background(), logr.Discard(), ces,
		[]v1.Namespace{{Name: "ns"}}, "es", failedNamespaces)

	g.Expect(provisioned).To(BeEmpty())
	g.Expect(failedNamespaces).To(BeEmpty())
}

func TestReconcileCleanupFailureDefersOnlyCurrentCESNamespace(t *testing.T) {
	for _, desiredExists := range []bool{false, true} {
		t.Run(fmt.Sprintf("desiredExists=%t", desiredExists), func(t *testing.T) {
			g := NewWithT(t)
			ctx := context.Background()
			g.Expect(esv1.AddToScheme(scheme.Scheme)).To(Succeed())

			blocked := &v1.Namespace{Name: "blocked", Labels: map[string]string{metadataLabelName: "blocked"}}
			healthy := &v1.Namespace{Name: "healthy", Labels: map[string]string{metadataLabelName: "healthy"}}
			ces := unselectingClusterExternalSecret()
			ces.Name, ces.UID = "ces-a", "ces-a-uid"
			ces.Spec.Namespaces = []string{blocked.Name, healthy.Name}
			ces.Spec.ExternalSecretName = "desired-a"
			ces.Spec.RefreshInterval = &metav1.Duration{}
			ces.Spec.ExternalSecretSpec.SecretStoreRef.Name = "new-store"
			ces.Spec.ExternalSecretSpec.Target.CreationPolicy = esv1.CreatePolicyOrphan
			other := unselectingClusterExternalSecret()
			other.Name, other.UID = "ces-b", "ces-b-uid"
			other.Spec.Namespaces = []string{blocked.Name}
			other.Spec.ExternalSecretName = "desired-b"

			oldSpec := *ces.Spec.ExternalSecretSpec.DeepCopy()
			oldSpec.SecretStoreRef.Name = "old-store"
			obsolete := &esv1.ExternalSecret{Name: "obsolete", Namespace: blocked.Name, Spec: oldSpec}
			g.Expect(controllerutil.SetControllerReference(ces, obsolete, scheme.Scheme)).To(Succeed())
			denied := apierrors.NewForbidden(schema.GroupResource{Group: esv1.Group, Resource: "externalsecrets"},
				obsolete.Name, errors.New("delete denied"))
			fail := true
			builder := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(blocked, healthy, ces, other, obsolete).
				WithStatusSubresource(&esv1.ClusterExternalSecret{}).
				WithIndex(&esv1.ExternalSecret{}, indexESOwnerField, func(obj crclient.Object) []string {
					return []string{ownerClusterExternalSecret(obj)}
				}).WithInterceptorFuncs(interceptor.Funcs{
				Delete: func(ctx context.Context, c crclient.WithWatch, obj crclient.Object, opts ...crclient.DeleteOption) error {
					if fail && crclient.ObjectKeyFromObject(obj) == crclient.ObjectKeyFromObject(obsolete) {
						return denied
					}
					return c.Delete(ctx, obj, opts...)
				},
			})
			if desiredExists {
				existing := &esv1.ExternalSecret{Name: ces.Spec.ExternalSecretName, Namespace: blocked.Name, Spec: oldSpec}
				g.Expect(controllerutil.SetControllerReference(ces, existing, scheme.Scheme)).To(Succeed())
				builder = builder.WithObjects(existing)
			}
			r := &Reconciler{Client: builder.Build(), Scheme: scheme.Scheme, Log: logr.Discard(), RequeueInterval: time.Hour}
			key := types.NamespacedName{Name: ces.Name}
			req := ctrl.Request{NamespacedName: key}

			result, err := r.Reconcile(ctx, req)
			g.Expect(errors.Is(err, denied)).To(BeTrue())
			g.Expect(result).To(Equal(ctrl.Result{}))
			var child esv1.ExternalSecret
			desiredKey := types.NamespacedName{Name: ces.Spec.ExternalSecretName, Namespace: blocked.Name}
			err = r.Get(ctx, desiredKey, &child)
			if desiredExists {
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(child.Spec).To(Equal(oldSpec), "cleanup failure must defer updates too")
			} else {
				g.Expect(apierrors.IsNotFound(err)).To(BeTrue(), "cleanup failure must defer creation")
			}
			g.Expect(r.Get(ctx, types.NamespacedName{Name: ces.Spec.ExternalSecretName, Namespace: healthy.Name}, &child)).To(Succeed())
			g.Expect(child.Spec).To(Equal(ces.Spec.ExternalSecretSpec))
			var got esv1.ClusterExternalSecret
			g.Expect(r.Get(ctx, key, &got)).To(Succeed())
			g.Expect(got.Status.FailedNamespaces).To(HaveLen(1))
			g.Expect(got.Status.FailedNamespaces[0].Namespace).To(Equal(blocked.Name))
			g.Expect(got.Status.ProvisionedNamespaces).To(Equal([]string{healthy.Name}))

			_, err = r.Reconcile(ctx, ctrl.Request{Name: other.Name})
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(r.Get(ctx, types.NamespacedName{Name: other.Spec.ExternalSecretName, Namespace: blocked.Name}, &child)).To(Succeed())
			g.Expect(child.Spec).To(Equal(other.Spec.ExternalSecretSpec), "another CES must still provision in the affected namespace")

			fail = false
			_, err = r.Reconcile(ctx, req)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(apierrors.IsNotFound(r.Get(ctx, crclient.ObjectKeyFromObject(obsolete), &esv1.ExternalSecret{}))).To(BeTrue())
			g.Expect(r.Get(ctx, desiredKey, &child)).To(Succeed())
			g.Expect(child.Spec).To(Equal(ces.Spec.ExternalSecretSpec))
			g.Expect(r.Get(ctx, key, &got)).To(Succeed())
			g.Expect(got.Status.FailedNamespaces).To(BeEmpty())
			g.Expect(got.Status.ProvisionedNamespaces).To(Equal([]string{blocked.Name, healthy.Name}))
		})
	}
}

func TestReconcileCleanupFailureUsesErrorBackoff(t *testing.T) {
	for _, tc := range []struct {
		name                string
		selected            bool
		provisioningFailure bool
	}{
		{name: "renamed child", selected: true},
		{name: "namespace no longer selected"},
		{name: "provisioning failure keeps refresh schedule", selected: true, provisioningFailure: true},
	} {
		for _, refreshTime := range []time.Duration{0, time.Hour} {
			t.Run(fmt.Sprintf("%s/refreshTime=%s", tc.name, refreshTime), func(t *testing.T) {
				testCleanupFailureUsesErrorBackoff(t, tc.selected, tc.provisioningFailure, refreshTime)
			})
		}
	}
}

func testCleanupFailureUsesErrorBackoff(t *testing.T, selected, provisioningFailure bool, refreshTime time.Duration) {
	g := NewWithT(t)
	ctx := context.Background()
	g.Expect(esv1.AddToScheme(scheme.Scheme)).To(Succeed())

	ns := &v1.Namespace{Name: "ns", Labels: map[string]string{metadataLabelName: "ns"}}
	ces := unselectingClusterExternalSecret()
	ces.UID = "ces-uid"
	ces.Spec.ExternalSecretName = "desired"
	ces.Spec.RefreshInterval = &metav1.Duration{Duration: refreshTime}
	if selected {
		ces.Spec.Namespaces = []string{ns.Name}
	}

	denied := apierrors.NewForbidden(schema.GroupResource{Group: esv1.Group, Resource: "externalsecrets"},
		"es", errors.New("operation denied"))
	fail := true
	builder := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(ns, ces).
		WithStatusSubresource(&esv1.ClusterExternalSecret{}).
		WithIndex(&esv1.ExternalSecret{}, indexESOwnerField, func(obj crclient.Object) []string {
			return []string{ownerClusterExternalSecret(obj)}
		}).WithInterceptorFuncs(interceptor.Funcs{
		Delete: func(ctx context.Context, c crclient.WithWatch, obj crclient.Object, opts ...crclient.DeleteOption) error {
			if fail {
				return denied
			}
			return c.Delete(ctx, obj, opts...)
		},
		Create: func(ctx context.Context, c crclient.WithWatch, obj crclient.Object, opts ...crclient.CreateOption) error {
			if fail && provisioningFailure {
				return denied
			}
			return c.Create(ctx, obj, opts...)
		},
	})
	if !provisioningFailure {
		owned := &esv1.ExternalSecret{Name: ces.Spec.ExternalSecretName, Namespace: ns.Name, Spec: ces.Spec.ExternalSecretSpec}
		if selected {
			owned.Name = "old"
		}
		g.Expect(controllerutil.SetControllerReference(ces, owned, scheme.Scheme)).To(Succeed())
		builder = builder.WithObjects(owned)
	}
	r := &Reconciler{Client: builder.Build(), Scheme: scheme.Scheme, Log: logr.Discard(), RequeueInterval: time.Hour}
	key := types.NamespacedName{Name: ces.Name}
	req := ctrl.Request{NamespacedName: key}

	result, err := r.Reconcile(ctx, req)
	if provisioningFailure {
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(result).To(Equal(ctrl.Result{RequeueAfter: refreshTime}))
	} else {
		g.Expect(errors.Is(err, denied)).To(BeTrue(), "cleanup must request error backoff independently of refreshTime")
		g.Expect(result).To(Equal(ctrl.Result{}))
	}
	var got esv1.ClusterExternalSecret
	g.Expect(r.Get(ctx, key, &got)).To(Succeed())
	g.Expect(got.Status.FailedNamespaces).To(HaveLen(1))
	g.Expect(got.Status.FailedNamespaces[0].Namespace).To(Equal(ns.Name))

	fail = false
	result, err = r.Reconcile(ctx, req)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(Equal(ctrl.Result{RequeueAfter: refreshTime}))
	g.Expect(r.Get(ctx, key, &got)).To(Succeed())
	g.Expect(got.Status.FailedNamespaces).To(BeEmpty())
}

// The cleanup must not undo a finalizer that someone else adds between its read and its write.
func TestLegacyNamespaceFinalizerKeepsConcurrentFinalizer(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	ns := &v1.Namespace{Name: "ns", Finalizers: []string{legacyNamespaceFinalizerPrefix + "a"}}
	key := types.NamespacedName{Name: ns.Name}
	c := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(ns).WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(ctx context.Context, c crclient.WithWatch, obj crclient.Object, patch crclient.Patch, opts ...crclient.PatchOption) error {
			var current v1.Namespace
			if err := c.Get(ctx, key, &current); err != nil {
				return err
			}
			current.Finalizers = append(current.Finalizers, "example.com/added-meanwhile")
			if err := c.Update(ctx, &current); err != nil {
				return err
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
	}).Build()

	r := &LegacyNamespaceFinalizerReconciler{Client: c, Log: logr.Discard()}
	_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
	g.Expect(err).NotTo(HaveOccurred())

	var got v1.Namespace
	g.Expect(c.Get(ctx, key, &got)).To(Succeed())
	g.Expect(got.Finalizers).To(Equal([]string{"example.com/added-meanwhile"}))
}

// Same guarantee for the ClusterExternalSecret's own finalizer: the stale write conflicts, the retry keeps the addition.
func TestLegacyFinalizerKeepsConcurrentFinalizer(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	ces := &esv1.ClusterExternalSecret{Name: "ces", Finalizers: []string{ClusterExternalSecretFinalizer}}
	key := types.NamespacedName{Name: ces.Name}
	raced := false
	c := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(ces).
		WithStatusSubresource(&esv1.ClusterExternalSecret{}).
		WithIndex(&esv1.ExternalSecret{}, indexESOwnerField, func(obj crclient.Object) []string {
			return []string{ownerClusterExternalSecret(obj)}
		}).WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(ctx context.Context, c crclient.WithWatch, obj crclient.Object, patch crclient.Patch, opts ...crclient.PatchOption) error {
			if !raced {
				raced = true
				var current esv1.ClusterExternalSecret
				if err := c.Get(ctx, key, &current); err != nil {
					return err
				}
				current.Finalizers = append(current.Finalizers, "example.com/added-meanwhile")
				if err := c.Update(ctx, &current); err != nil {
					return err
				}
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
	}).Build()

	r := &Reconciler{Client: c, Scheme: scheme.Scheme, Log: logr.Discard(), RequeueInterval: time.Hour}
	req := ctrl.Request{NamespacedName: key}
	_, err := r.Reconcile(ctx, req)
	g.Expect(apierrors.IsConflict(err)).To(BeTrue())

	_, err = r.Reconcile(ctx, req)
	g.Expect(err).NotTo(HaveOccurred())
	var got esv1.ClusterExternalSecret
	g.Expect(c.Get(ctx, key, &got)).To(Succeed())
	g.Expect(got.Finalizers).To(Equal([]string{"example.com/added-meanwhile"}))
}
