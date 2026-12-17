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

package externalsecret

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/go-logr/logr"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/onsi/gomega/format"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	v1 "k8s.io/api/core/v1"
	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	genv1alpha1 "github.com/external-secrets/external-secrets/apis/generators/v1alpha1"
	ctest "github.com/external-secrets/external-secrets/pkg/controllers/commontest"
	"github.com/external-secrets/external-secrets/pkg/controllers/externalsecret/esmetrics"
	ctrlmetrics "github.com/external-secrets/external-secrets/pkg/controllers/metrics"
	ctrlutil "github.com/external-secrets/external-secrets/pkg/controllers/util"
	"github.com/external-secrets/external-secrets/runtime/esutils"
	"github.com/external-secrets/external-secrets/runtime/testing/fake"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	labelKey           = "label-key"
	labelValue         = "label-value"
	annotationKey      = "annotation-key"
	annotationValue    = "annotation-value"
	existingLabelKey   = "existing-label-key"
	existingLabelValue = "existing-label-value"
	nullByteSecretVal  = "A\x00B"
)

var (
	fakeProvider   *fake.Client
	metric         dto.Metric
	metricDuration dto.Metric
	timeout        = time.Second * 10
	interval       = time.Millisecond * 250
)

var (
	testSyncCallsTotal *prometheus.CounterVec
	testSyncCallsError *prometheus.CounterVec

	testExternalSecretCondition         *prometheus.GaugeVec
	testExternalSecretReconcileDuration *prometheus.GaugeVec
)

type testCase struct {
	secretStore      esv1.GenericStore
	externalSecret   *esv1.ExternalSecret
	targetSecretName string

	// checkCondition should return true if the externalSecret
	// has the expected condition
	checkCondition func(*esv1.ExternalSecret) bool

	// checkExternalSecret is called after the condition has been verified
	// use this to verify the externalSecret
	checkExternalSecret func(*esv1.ExternalSecret)

	// optional. use this to test the secret value
	checkSecret func(*esv1.ExternalSecret, *v1.Secret)
}

func makeExternalSecret(policy esv1.ExternalSecretCreationPolicy) *esv1.ExternalSecret {
	return &esv1.ExternalSecret{
		Spec: esv1.ExternalSecretSpec{
			Target: esv1.ExternalSecretTarget{
				CreationPolicy: policy,
			},
		},
	}
}

type testTweaks func(*testCase)

var _ = Describe("Kind=secret existence logic", func() {
	validData := map[string][]byte{
		"foo": []byte("value1"),
		"bar": []byte("value2"),
	}
	type testCase struct {
		Name           string
		Input          *v1.Secret
		ExternalSecret *esv1.ExternalSecret
		ExpectedOutput bool
	}
	tests := []testCase{
		{
			Name:           "Should not be valid in case of missing uid",
			Input:          &v1.Secret{},
			ExternalSecret: &esv1.ExternalSecret{},
			ExpectedOutput: false,
		},
		{
			Name: "A nil annotation should not be valid",
			Input: &v1.Secret{
				UID: "xxx",
				Labels: map[string]string{
					esv1.LabelManaged: esv1.LabelManagedValue,
				},
				Annotations: map[string]string{},
			},
			ExternalSecret: makeExternalSecret(esv1.CreatePolicyOwner),
			ExpectedOutput: false,
		},
		{
			Name: "An invalid annotation hash should not be valid",
			Input: &v1.Secret{
				UID: "xxx",
				Labels: map[string]string{
					esv1.LabelManaged: esv1.LabelManagedValue,
				},
				Annotations: map[string]string{
					esv1.AnnotationDataHash: "xxxxxx",
				},
			},
			ExternalSecret: makeExternalSecret(esv1.CreatePolicyOwner),
			ExpectedOutput: false,
		},
		{
			Name: "A valid secret should return true",
			Input: &v1.Secret{
				UID: "xxx",
				Labels: map[string]string{
					esv1.LabelManaged: esv1.LabelManagedValue,
				},
				Annotations: map[string]string{
					esv1.AnnotationDataHash: esutils.ObjectHash(validData),
				},
				Data: validData,
			},
			ExternalSecret: makeExternalSecret(esv1.CreatePolicyOwner),
			ExpectedOutput: true,
		},
		{
			Name: "Ignore Annotations if creation policy is Orphan",
			Input: &v1.Secret{
				UID: "xxx",
				Labels: map[string]string{
					esv1.LabelManaged: esv1.LabelManagedValue,
				},
				Annotations: map[string]string{
					esv1.AnnotationDataHash: "xxxxxx",
				},
			},
			ExternalSecret: makeExternalSecret(esv1.CreatePolicyOrphan),
			ExpectedOutput: true,
		},
		{
			Name:           "Ignore missing UID Secret if creation policy is Orphan",
			Input:          &v1.Secret{},
			ExternalSecret: makeExternalSecret(esv1.CreatePolicyOrphan),
			ExpectedOutput: true,
		},
		{
			Name:           "Missing UID Secret is invalid with creation policy CreateOrMerge",
			Input:          &v1.Secret{},
			ExternalSecret: makeExternalSecret(esv1.CreatePolicyCreateOrMerge),
			ExpectedOutput: false,
		},
		{
			Name: "A valid secret with creation policy CreateOrMerge should return true",
			Input: &v1.Secret{
				UID: "xxx",
				Labels: map[string]string{
					esv1.LabelManaged: esv1.LabelManagedValue,
				},
				Annotations: map[string]string{
					esv1.AnnotationDataHash: esutils.ObjectHash(validData),
				},
				Data: validData,
			},
			ExternalSecret: makeExternalSecret(esv1.CreatePolicyCreateOrMerge),
			ExpectedOutput: true,
		},
	}

	for _, tt := range tests {
		It(tt.Name, func() {
			Expect(isSecretValid(tt.Input, tt.ExternalSecret)).To(BeEquivalentTo(tt.ExpectedOutput))
		})
	}
})
var _ = Describe("ExternalSecret controller", Serial, func() {

	const (
		ExternalSecretName             = "test-es"
		ExternalSecretFQDN             = "externalsecrets.external-secrets.io/test-es"
		ExternalSecretStore            = "test-store"
		ExternalSecretTargetSecretName = "test-secret"
		FakeManager                    = "fake.manager"
		expectedSecretVal              = "SOMEVALUE was templated"
		targetPropObj                  = "{{ .targetProperty | toString | upper }} was templated"
		FooValue                       = "map-foo-value"
		BarValue                       = "map-bar-value"
		NamespaceLabelKey              = "css-test-label-key"
		NamespaceLabelValue            = "css-test-label-value"
	)

	var ExternalSecretNamespace string

	// if we are in debug and need to increase the timeout for testing, we can do so by using an env var
	if customTimeout := os.Getenv("TEST_CUSTOM_TIMEOUT_SEC"); customTimeout != "" {
		if t, err := strconv.Atoi(customTimeout); err == nil {
			timeout = time.Second * time.Duration(t)
		}
	}

	BeforeEach(func() {
		var err error
		ExternalSecretNamespace, err = ctest.CreateNamespaceWithLabels("test-ns", k8sClient, map[string]string{NamespaceLabelKey: NamespaceLabelValue})
		Expect(err).ToNot(HaveOccurred())
		metric.Reset()
		testSyncCallsTotal.Reset()
		testSyncCallsError.Reset()
		testExternalSecretCondition.Reset()
		testExternalSecretReconcileDuration.Reset()
		fakeProvider.Reset()
	})

	AfterEach(
		func() {
			secretStore := &esv1.SecretStore{}
			secretStoreLookupKey := types.NamespacedName{
				Name:      ExternalSecretStore,
				Namespace: ExternalSecretNamespace,
			}

			if err := k8sClient.Get(context.Background(), secretStoreLookupKey, secretStore); err == nil {
				Expect(k8sClient.Delete(context.Background(), secretStore)).To(Succeed())
			}

			clusterSecretStore := &esv1.ClusterSecretStore{}
			clusterSecretStoreLookupKey := types.NamespacedName{
				Name: ExternalSecretStore,
			}

			if err := k8sClient.Get(context.Background(), clusterSecretStoreLookupKey, clusterSecretStore); err == nil {
				Expect(k8sClient.Delete(context.Background(), clusterSecretStore)).To(Succeed())
			}

			Expect(k8sClient.Delete(context.Background(), &v1.Namespace{
				Name: ExternalSecretNamespace,
			})).To(Succeed())
		},
	)

	const (
		secretVal      = "some-value"
		targetProp     = "targetProperty"
		remoteKey      = "barz"
		remoteProperty = "bang"
		existingKey    = "pre-existing-key"
		existingVal    = "pre-existing-value"
	)

	makeDefaultTestcase := func() *testCase {
		return &testCase{
			// default condition: es should be ready
			targetSecretName: ExternalSecretTargetSecretName,
			checkCondition: func(es *esv1.ExternalSecret) bool {
				cond := esv1.GetExternalSecretCondition(es.Status, esv1.ExternalSecretReady)
				if cond == nil || cond.Status != v1.ConditionTrue {
					return false
				}
				return true
			},
			checkExternalSecret: func(_ *esv1.ExternalSecret) {
				// noop by default
			},
			secretStore: &esv1.SecretStore{
				Name:      ExternalSecretStore,
				Namespace: ExternalSecretNamespace,
				Spec: esv1.SecretStoreSpec{
					Provider: &esv1.SecretStoreProvider{
						AWS: &esv1.AWSProvider{
							Service: esv1.AWSServiceSecretsManager,
						},
					},
				},
			},
			externalSecret: &esv1.ExternalSecret{
				Name:      ExternalSecretName,
				Namespace: ExternalSecretNamespace,
				Spec: esv1.ExternalSecretSpec{
					SecretStoreRef: esv1.SecretStoreRef{
						Name: ExternalSecretStore,
					},
					Target: esv1.ExternalSecretTarget{
						Name: ExternalSecretTargetSecretName,
					},
					Data: []esv1.ExternalSecretData{
						{
							SecretKey: targetProp,
							RemoteRef: esv1.ExternalSecretDataRemoteRef{
								Key:      remoteKey,
								Property: remoteProperty,
							},
						},
					},
				},
			},
		}
	}

	// if target Secret name is not specified it should use the ExternalSecret name.
	syncWithoutTargetName := func(tc *testCase) {
		tc.externalSecret.Spec.Target.Name = ""
		tc.checkSecret = func(es *esv1.ExternalSecret, secret *v1.Secret) {
			// check secret name
			Expect(secret.ObjectMeta.Name).To(Equal(ExternalSecretName))

			// check binding secret on external secret
			Expect(es.Status.Binding.Name).To(Equal(secret.ObjectMeta.Name))
		}
	}
	// if target Secret name is not specified it should use the ExternalSecret name.
	syncBigNames := func(tc *testCase) {
		tc.targetSecretName = "this-is-a-very-big-secret-name-that-wouldnt-be-generated-due-to-label-limits"
		tc.externalSecret.Spec.Target.Name = "this-is-a-very-big-secret-name-that-wouldnt-be-generated-due-to-label-limits"
		tc.checkSecret = func(es *esv1.ExternalSecret, _ *v1.Secret) {
			// check binding secret on external secret
			Expect(es.Status.Binding.Name).To(Equal(tc.externalSecret.Spec.Target.Name))
		}
	}
	// the secret name is reflected on the external secret's status as the binding secret
	syncBindingSecret := func(tc *testCase) {
		tc.checkSecret = func(es *esv1.ExternalSecret, secret *v1.Secret) {
			// check binding secret on external secret
			Expect(es.Status.Binding.Name).To(Equal(secret.ObjectMeta.Name))
		}
	}

	// their is no binding secret when a secret is not synced
	skipBindingSecret := func(tc *testCase) {
		tc.externalSecret.Spec.Target.CreationPolicy = esv1.CreatePolicyNone
		tc.checkExternalSecret = func(es *esv1.ExternalSecret) {
			// check binding secret is not set
			Expect(es.Status.Binding.Name).To(BeEmpty())
		}
	}

	// labels and annotations from the Kind=ExternalSecret
	// should be copied over to the Kind=Secret
	syncLabelsAnnotations := func(tc *testCase) {
		tc.externalSecret.ObjectMeta.Labels = map[string]string{
			labelKey: labelValue,
		}
		tc.externalSecret.ObjectMeta.Annotations = map[string]string{
			annotationKey: annotationValue,
		}
		fakeProvider.WithGetSecret([]byte(secretVal), nil)

		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			Expect(secret.ObjectMeta.Labels).To(HaveKeyWithValue(labelKey, labelValue))
			Expect(secret.ObjectMeta.Annotations).To(HaveKeyWithValue(annotationKey, annotationValue))

			// ownerRef must not be set!
			Expect(ctest.HasOwnerRef(secret.ObjectMeta, "ExternalSecret", ExternalSecretName)).To(BeTrue())
		}
	}

	// labels and annotations from the ExternalSecret
	// should be merged to the Secret if exists
	mergeLabelsAnnotations := func(tc *testCase) {
		tc.externalSecret.ObjectMeta.Labels = map[string]string{
			labelKey: labelValue,
		}
		tc.externalSecret.ObjectMeta.Annotations = map[string]string{
			annotationKey: annotationValue,
		}
		fakeProvider.WithGetSecret([]byte(secretVal), nil)
		// Create a secret owned by another entity to test if the pre-existing metadata is preserved
		Expect(k8sClient.Create(context.Background(), &v1.Secret{
			Name:      ExternalSecretTargetSecretName,
			Namespace: ExternalSecretNamespace,
			Labels: map[string]string{
				existingLabelKey: existingLabelValue,
			},
			Annotations: map[string]string{
				"existing-annotation-key": "existing-annotation-value",
			},
		}, client.FieldOwner(FakeManager))).To(Succeed())

		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			Expect(secret.ObjectMeta.Labels).To(HaveKeyWithValue(labelKey, labelValue))
			Expect(secret.ObjectMeta.Labels).To(HaveKeyWithValue(existingLabelKey, existingLabelValue))
			Expect(secret.ObjectMeta.Annotations).To(HaveKeyWithValue(annotationKey, annotationValue))
			Expect(secret.ObjectMeta.Annotations).To(HaveKeyWithValue("existing-annotation-key", "existing-annotation-value"))
		}
	}

	removeOutdatedLabelsAnnotations := func(tc *testCase) {
		tc.externalSecret.ObjectMeta.Labels = map[string]string{
			labelKey: labelValue,
		}
		tc.externalSecret.ObjectMeta.Annotations = map[string]string{
			annotationKey: annotationValue,
		}
		fakeProvider.WithGetSecret([]byte(secretVal), nil)
		// Create a secret owned by the operator to test if the outdated pre-existing metadata is removed
		Expect(k8sClient.Create(context.Background(), &v1.Secret{
			Name:      ExternalSecretTargetSecretName,
			Namespace: ExternalSecretNamespace,
			Labels: map[string]string{
				existingLabelKey: existingLabelValue,
			},
			Annotations: map[string]string{
				"existing-annotation-key": "existing-annotation-value",
			},
		}, client.FieldOwner(ExternalSecretFQDN))).To(Succeed())

		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			Expect(secret.ObjectMeta.Labels).To(HaveKeyWithValue(labelKey, labelValue))
			Expect(secret.ObjectMeta.Labels).NotTo(HaveKeyWithValue(existingLabelKey, existingLabelValue))
			Expect(secret.ObjectMeta.Annotations).To(HaveKeyWithValue(annotationKey, annotationValue))
			Expect(secret.ObjectMeta.Annotations).NotTo(HaveKeyWithValue("existing-annotation-key", "existing-annotation-value"))
		}
	}

	checkPrometheusCounters := func(tc *testCase) {
		const secretVal = "someValue"
		fakeProvider.WithGetSecret([]byte(secretVal), nil)
		tc.checkSecret = func(_ *esv1.ExternalSecret, _ *v1.Secret) {
			Expect(externalSecretConditionShouldBe(ExternalSecretName, ExternalSecretNamespace, esv1.ExternalSecretReady, v1.ConditionFalse, 0.0)).To(BeTrue())
			// Consolidated: the {status="True"} Ready series is no longer emitted.
			Expect(externalSecretConditionShouldBeGone(ExternalSecretName, ExternalSecretNamespace, esv1.ExternalSecretReady, v1.ConditionTrue)).To(BeTrue())
			Eventually(func() bool {
				Expect(testSyncCallsTotal.WithLabelValues(ExternalSecretName, ExternalSecretNamespace).Write(&metric)).To(Succeed())
				Expect(testExternalSecretReconcileDuration.WithLabelValues(ExternalSecretName, ExternalSecretNamespace).Write(&metricDuration)).To(Succeed())
				// three reconciliations: initial sync, status update, secret update
				return metric.GetCounter().GetValue() >= 2.0 && metricDuration.GetGauge().GetValue() > 0.0
			}, timeout, interval).Should(BeTrue())
		}
	}

	// merge with existing secret using creationPolicy=Merge
	// it should NOT have a ownerReference
	// metadata.managedFields with the correct owner should be added to the secret
	mergeWithSecret := func(tc *testCase) {
		const secretVal = "someValue"
		tc.externalSecret.Spec.Target.CreationPolicy = esv1.CreatePolicyMerge
		tc.externalSecret.Labels = map[string]string{
			"es-label-key": "es-label-value",
		}
		tc.externalSecret.Annotations = map[string]string{
			"es-annotation-key": "es-annotation-value",
		}

		// create secret beforehand
		Expect(k8sClient.Create(context.Background(), &v1.Secret{
			Name:      ExternalSecretTargetSecretName,
			Namespace: ExternalSecretNamespace,
			Labels: map[string]string{
				existingLabelKey: existingLabelValue,
			},
			Annotations: map[string]string{
				"existing-annotation-key": "existing-annotation-value",
			},
			Data: map[string][]byte{
				existingKey: []byte(existingVal),
			},
		}, client.FieldOwner(FakeManager))).To(Succeed())

		fakeProvider.WithGetSecret([]byte(secretVal), nil)
		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			// check value
			Expect(string(secret.Data[existingKey])).To(Equal(existingVal))
			Expect(string(secret.Data[targetProp])).To(Equal(secretVal))

			Expect(secret.ObjectMeta.Labels).To(HaveLen(3))
			Expect(secret.ObjectMeta.Labels).To(HaveKeyWithValue(existingLabelKey, existingLabelValue))
			Expect(secret.ObjectMeta.Labels).To(HaveKeyWithValue("es-label-key", "es-label-value"))
			Expect(secret.ObjectMeta.Labels).To(HaveKeyWithValue(esv1.LabelManaged, esv1.LabelManagedValue))

			Expect(secret.ObjectMeta.Annotations).To(HaveLen(3))
			Expect(secret.ObjectMeta.Annotations).To(HaveKeyWithValue("existing-annotation-key", "existing-annotation-value"))
			Expect(secret.ObjectMeta.Annotations).To(HaveKeyWithValue("es-annotation-key", "es-annotation-value"))
			Expect(secret.ObjectMeta.Annotations).To(HaveKey(esv1.AnnotationDataHash))

			Expect(ctest.HasOwnerRef(secret.ObjectMeta, "ExternalSecret", ExternalSecretFQDN)).To(BeFalse())
			Expect(secret.ObjectMeta.ManagedFields).To(HaveLen(2))
			oldCharactersAroundMismatchToInclude := format.CharactersAroundMismatchToInclude
			format.CharactersAroundMismatchToInclude = 10
			Expect(ctest.FirstManagedFieldForManager(secret.ObjectMeta, ExternalSecretFQDN)).To(
				Equal(
					fmt.Sprintf(
						`{"f:data":{"f:targetProperty":{}},"f:metadata":{"f:annotations":{"f:es-annotation-key":{},"f:%s":{}},"f:labels":{"f:es-label-key":{},"f:%s":{}}}}`,
						esv1.AnnotationDataHash,
						esv1.LabelManaged,
					),
				),
			)
			Expect(ctest.FirstManagedFieldForManager(secret.ObjectMeta, FakeManager)).To(
				Equal(`{"f:data":{".":{},"f:pre-existing-key":{}},"f:metadata":{"f:annotations":{".":{},"f:existing-annotation-key":{}},"f:labels":{".":{},"f:existing-label-key":{}}},"f:type":{}}`),
			)
			format.CharactersAroundMismatchToInclude = oldCharactersAroundMismatchToInclude
		}
	}

	mergeWithSecretUpdate := func(tc *testCase) {
		const secretVal = "someValue"
		tc.externalSecret.Spec.Target.CreationPolicy = esv1.CreatePolicyMerge
		tc.externalSecret.Spec.RefreshInterval = &metav1.Duration{Duration: time.Hour}

		Expect(k8sClient.Create(context.Background(), &v1.Secret{
			Name:      ExternalSecretTargetSecretName,
			Namespace: ExternalSecretNamespace,
			Data: map[string][]byte{
				existingKey: []byte(existingVal),
			},
		}, client.FieldOwner(FakeManager))).To(Succeed())

		fakeProvider.WithGetSecret([]byte(secretVal), nil)
		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			// Overwrite the secret value to check if the change kicks reconciliation and overwrites it again
			Expect(k8sClient.Update(context.Background(), &v1.Secret{
				Name:      ExternalSecretTargetSecretName,
				Namespace: ExternalSecretNamespace,
				Data: map[string][]byte{
					existingKey: []byte("differentValue"),
				},
			}, client.FieldOwner(FakeManager))).To(Succeed())

			Expect(string(secret.Data[existingKey])).To(Equal(existingVal))
			Expect(string(secret.Data[targetProp])).To(Equal(secretVal))
		}
	}

	// should not update if no changes
	mergeWithSecretNoChange := func(tc *testCase) {
		tc.externalSecret.Spec.Target.CreationPolicy = esv1.CreatePolicyMerge

		// create secret beforehand
		Expect(k8sClient.Create(context.Background(), &v1.Secret{
			Name:      ExternalSecretTargetSecretName,
			Namespace: ExternalSecretNamespace,
			Data: map[string][]byte{
				existingKey: []byte(existingVal),
			},
		}, client.FieldOwner(FakeManager))).To(Succeed())

		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			oldResourceVersion := secret.ResourceVersion

			cleanSecret := secret.DeepCopy()
			Expect(k8sClient.Patch(context.Background(), secret, client.MergeFrom(cleanSecret))).To(Succeed())

			newSecret := &v1.Secret{}

			Eventually(func() bool {
				secretLookupKey := types.NamespacedName{
					Name:      ExternalSecretTargetSecretName,
					Namespace: ExternalSecretNamespace,
				}

				err := k8sClient.Get(context.Background(), secretLookupKey, newSecret)
				if err != nil {
					return false
				}
				return oldResourceVersion == newSecret.ResourceVersion
			}, timeout, interval).Should(Equal(true))

		}
	}

	// should not merge with secret if it doesn't exist
	mergeWithSecretErr := func(tc *testCase) {
		const secretVal = "someValue"
		tc.externalSecret.Spec.Target.CreationPolicy = esv1.CreatePolicyMerge

		fakeProvider.WithGetSecret([]byte(secretVal), nil)
		tc.checkCondition = func(es *esv1.ExternalSecret) bool {
			expected := []esv1.ExternalSecretStatusCondition{
				{
					Type:    esv1.ExternalSecretReady,
					Status:  v1.ConditionTrue,
					Reason:  esv1.ConditionReasonSecretMissing,
					Message: msgMissing,
				},
			}

			opts := cmpopts.IgnoreFields(esv1.ExternalSecretStatusCondition{}, "LastTransitionTime")
			if diff := cmp.Diff(expected, es.Status.Conditions, opts); diff != "" {
				GinkgoLogr.Info("(-got, +want)\n%s", "diff", diff)
				return false
			}
			return true
		}
		tc.checkExternalSecret = func(_ *esv1.ExternalSecret) {
			Eventually(func() bool {
				Expect(testSyncCallsError.WithLabelValues(ExternalSecretName, ExternalSecretNamespace).Write(&metric)).To(Succeed())
				Expect(testExternalSecretReconcileDuration.WithLabelValues(ExternalSecretName, ExternalSecretNamespace).Write(&metricDuration)).To(Succeed())
				return metric.GetCounter().GetValue() == 0 && metricDuration.GetGauge().GetValue() > 0.0
			}, timeout, interval).Should(BeTrue())
			Expect(externalSecretConditionShouldBe(ExternalSecretName, ExternalSecretNamespace, esv1.ExternalSecretReady, v1.ConditionFalse, 0.0)).To(BeTrue())
			// Consolidated: the {status="True"} Ready series is no longer emitted.
			Expect(externalSecretConditionShouldBeGone(ExternalSecretName, ExternalSecretNamespace, esv1.ExternalSecretReady, v1.ConditionTrue)).To(BeTrue())
		}
	}

	// controller should force ownership
	mergeWithConflict := func(tc *testCase) {
		const secretVal = "someValue"
		// this should confict
		const existingKey = targetProp
		tc.externalSecret.Spec.Target.CreationPolicy = esv1.CreatePolicyMerge

		// create secret beforehand
		Expect(k8sClient.Create(context.Background(), &v1.Secret{
			Name:      ExternalSecretTargetSecretName,
			Namespace: ExternalSecretNamespace,
			Data: map[string][]byte{
				existingKey: []byte(existingVal),
			},
		}, client.FieldOwner(FakeManager))).To(Succeed())
		fakeProvider.WithGetSecret([]byte(secretVal), nil)

		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			// check that value stays the same
			Expect(string(secret.Data[existingKey])).To(Equal(secretVal))

			// check owner/managedFields
			Expect(ctest.HasOwnerRef(secret.ObjectMeta, "ExternalSecret", ExternalSecretFQDN)).To(BeFalse())
			Expect(secret.ObjectMeta.ManagedFields).To(HaveLen(2))
			oldCharactersAroundMismatchToInclude := format.CharactersAroundMismatchToInclude
			format.CharactersAroundMismatchToInclude = 10
			Expect(ctest.FirstManagedFieldForManager(secret.ObjectMeta, ExternalSecretFQDN)).To(
				Equal(fmt.Sprintf(`{"f:data":{"f:targetProperty":{}},"f:metadata":{"f:annotations":{".":{},"f:%s":{}},"f:labels":{".":{},"f:%s":{}}}}`, esv1.AnnotationDataHash, esv1.LabelManaged)),
			)
			format.CharactersAroundMismatchToInclude = oldCharactersAroundMismatchToInclude
		}
	}

	syncWithGeneratorRef := func(tc *testCase) {
		const secretKey = "somekey"
		const secretVal = "someValue"

		Expect(k8sClient.Create(context.Background(), &genv1alpha1.Fake{
			Name:      "mytestfake",
			Namespace: ExternalSecretNamespace,
			Spec: genv1alpha1.FakeSpec{
				Data: map[string]string{
					secretKey: secretVal,
				},
			},
		})).To(Succeed())

		// reset secretStoreRef
		tc.externalSecret.Spec.SecretStoreRef = esv1.SecretStoreRef{}
		tc.externalSecret.Spec.Data = nil
		tc.externalSecret.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{
			{
				SourceRef: &esv1.StoreGeneratorSourceRef{
					GeneratorRef: &esv1.GeneratorRef{
						APIVersion: genv1alpha1.Group + "/" + genv1alpha1.Version,
						Kind:       "Fake",
						Name:       "mytestfake",
					},
				},
			},
		}

		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			// check values
			Expect(string(secret.Data[secretKey])).To(Equal(secretVal))
		}
	}
	syncWithClusterGeneratorRef := func(tc *testCase) {
		const secretKey = "somekey2"
		const secretVal = "someValue2"
		Expect(k8sClient.Create(context.Background(), &genv1alpha1.ClusterGenerator{
			Name: "mytestfake",
			Spec: genv1alpha1.ClusterGeneratorSpec{
				Kind: "Fake",
				Generator: genv1alpha1.GeneratorSpec{
					FakeSpec: &genv1alpha1.FakeSpec{
						Data: map[string]string{
							secretKey: secretVal,
						},
					},
				},
			},
		})).To(Succeed())

		// reset secretStoreRef
		tc.externalSecret.Spec.SecretStoreRef = esv1.SecretStoreRef{}
		tc.externalSecret.Spec.Data = nil
		tc.externalSecret.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{
			{
				SourceRef: &esv1.StoreGeneratorSourceRef{
					GeneratorRef: &esv1.GeneratorRef{
						APIVersion: genv1alpha1.Group + "/" + genv1alpha1.Version,
						Kind:       "ClusterGenerator",
						Name:       "mytestfake",
					},
				},
			},
		}

		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			// check values
			Expect(string(secret.Data[secretKey])).To(Equal(secretVal))
		}
	}

	deleteOrphanedSecrets := func(tc *testCase) {
		tc.checkSecret = func(es *esv1.ExternalSecret, secret *v1.Secret) {
			cleanEs := es.DeepCopy()
			oldSecret := v1.Secret{}
			oldSecretName := types.NamespacedName{
				Name:      "test-secret",
				Namespace: secret.Namespace,
			}
			newSecret := v1.Secret{}
			secretName := types.NamespacedName{
				Name:      "new-foo",
				Namespace: secret.Namespace,
			}
			Eventually(func() bool {
				err := k8sClient.Get(context.Background(), oldSecretName, &oldSecret)
				return err == nil
			}, time.Second*10, time.Millisecond*200).Should(BeTrue())
			es.Spec.Target.Name = "new-foo"
			Expect(k8sClient.Patch(context.Background(), es, client.MergeFrom(cleanEs))).To(Succeed())
			Eventually(func() bool {
				err := k8sClient.Get(context.Background(), secretName, &newSecret)
				return err == nil
			}, time.Second*10, time.Millisecond*200).Should(BeTrue())
			Eventually(func() bool {
				err := k8sClient.Get(context.Background(), oldSecretName, &oldSecret)
				return apierrors.IsNotFound(err)
			}, time.Second*10, time.Millisecond*200).Should(BeTrue())
		}
	}

	ignoreMismatchControllerForGeneratorRef := func(_ *testCase) {
		const secretKey = "somekey"
		const secretVal = "someValue"

		fakeGenerator := &genv1alpha1.Fake{
			Name:      "mytestfake2",
			Namespace: ExternalSecretNamespace,
			Spec: genv1alpha1.FakeSpec{
				Data: map[string]string{
					secretKey: secretVal,
				},
				Controller: "fakeControllerClass",
			},
		}

		fakeGeneratorJSON, _ := json.Marshal(fakeGenerator)

		Expect(shouldSkipGenerator(
			&Reconciler{
				ControllerClass: "default",
			},
			&apiextensions.JSON{Raw: fakeGeneratorJSON},
		)).To(BeTrue())
	}

	syncWithMultipleSecretStores := func(tc *testCase) {
		Expect(k8sClient.Create(context.Background(), &esv1.SecretStore{
			Name:      "foo",
			Namespace: ExternalSecretNamespace,
			Spec: esv1.SecretStoreSpec{
				Provider: &esv1.SecretStoreProvider{
					Fake: &esv1.FakeProvider{
						Data: []esv1.FakeProviderData{
							{
								Key:     "foo",
								Version: "",
								Value:   `{"foo":"bar","foo2":"bar2"}`,
							},
						},
					},
				},
			},
		})).To(Succeed())

		Expect(k8sClient.Create(context.Background(), &esv1.SecretStore{
			Name:      "baz",
			Namespace: ExternalSecretNamespace,
			Spec: esv1.SecretStoreSpec{
				Provider: &esv1.SecretStoreProvider{
					Fake: &esv1.FakeProvider{
						Data: []esv1.FakeProviderData{
							{
								Key:     "baz",
								Version: "",
								Value:   `{"baz":"bang","baz2":"bang2"}`,
							},
						},
					},
				},
			},
		})).To(Succeed())

		tc.externalSecret.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{
			{
				Extract: &esv1.ExternalSecretDataRemoteRef{
					Key: "foo",
				},
				SourceRef: &esv1.StoreGeneratorSourceRef{
					SecretStoreRef: &esv1.SecretStoreRef{
						Name: "foo",
						Kind: esv1.SecretStoreKind,
					},
				},
			},
			{
				Extract: &esv1.ExternalSecretDataRemoteRef{
					Key: "baz",
				},
				SourceRef: &esv1.StoreGeneratorSourceRef{
					SecretStoreRef: &esv1.SecretStoreRef{
						Name: "baz",
						Kind: esv1.SecretStoreKind,
					},
				},
			},
		}

		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			// check values
			Expect(string(secret.Data["foo"])).To(Equal("bar"))
			Expect(string(secret.Data["foo2"])).To(Equal("bar2"))
			Expect(string(secret.Data["baz"])).To(Equal("bang"))
			Expect(string(secret.Data["baz2"])).To(Equal("bang2"))
		}
	}

	// when using a template it should be used as a blueprint
	// to construct a new secret: labels, annotations, finalizers and type
	syncWithTemplate := func(tc *testCase) {
		const secretVal = "someValue"
		const tplStaticKey = "tplstatickey"
		const tplStaticVal = "tplstaticvalue"
		tc.externalSecret.ObjectMeta.Labels = map[string]string{
			"fooobar": "bazz",
		}
		tc.externalSecret.ObjectMeta.Annotations = map[string]string{
			"hihihih": "hehehe",
		}
		tc.externalSecret.Spec.Target.Template = &esv1.ExternalSecretTemplate{
			Metadata: esv1.ExternalSecretTemplateMetadata{
				Labels: map[string]string{
					"foos": "ball",
				},
				Annotations: map[string]string{
					"hihi": "ga",
				},
				Finalizers: []string{
					"example.com/finalizer",
				},
			},
			Type:          v1.SecretTypeOpaque,
			EngineVersion: esv1.TemplateEngineV2,
			Data: map[string]string{
				targetProp:   targetPropObj,
				tplStaticKey: tplStaticVal,
			},
		}
		fakeProvider.WithGetSecret([]byte(secretVal), nil)
		tc.checkSecret = func(es *esv1.ExternalSecret, secret *v1.Secret) {
			// check values
			Expect(string(secret.Data[targetProp])).To(Equal(expectedSecretVal))
			Expect(string(secret.Data[tplStaticKey])).To(Equal(tplStaticVal))

			// labels/annotations/finalizers should be taken from the template
			for k, v := range es.Spec.Target.Template.Metadata.Labels {
				Expect(secret.ObjectMeta.Labels).To(HaveKeyWithValue(k, v))

			}
			for k, v := range es.Spec.Target.Template.Metadata.Annotations {
				Expect(secret.ObjectMeta.Annotations).To(HaveKeyWithValue(k, v))
			}
			for _, v := range es.Spec.Target.Template.Metadata.Finalizers {
				Expect(secret.ObjectMeta.Finalizers).To(ContainElement(v))
			}
		}
	}

	// when using a v2 template it should use the v2 engine version
	syncWithTemplateV2 := func(tc *testCase) {
		const secretVal = "someValue"
		tc.externalSecret.Spec.Target.Template = &esv1.ExternalSecretTemplate{
			Type: v1.SecretTypeOpaque,
			// it should default to v2 for beta11
			// EngineVersion: esv1.TemplateEngineV2,
			Data: map[string]string{
				targetProp: "{{ .targetProperty | upper }} was templated",
			},
		}
		fakeProvider.WithGetSecret([]byte(secretVal), nil)
		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			// check values
			Expect(string(secret.Data[targetProp])).To(Equal(expectedSecretVal))
		}
	}
	// // secret should be synced with correct value precedence:
	// // * fromString
	// // * template data
	// // * templateFrom
	// // * data
	// // * dataFrom
	syncWithTemplatePrecedence := func(tc *testCase) {
		const secretVal = "someValue"
		const tplStaticKey = "tplstatickey"
		const tplStaticVal = "tplstaticvalue"
		const tplFromCMName = "template-cm"
		const tplFromSecretName = "template-secret"
		const tplFromKey = "tpl-from-key"
		const tplFromSecKey = "tpl-from-sec-key"
		const tplFromVal = "tpl-from-value: {{ .targetProperty | toString }} // {{ .bar | toString }}"
		const tplFromSecVal = "tpl-from-sec-value: {{ .targetProperty | toString }} // {{ .bar | toString }}"
		Expect(k8sClient.Create(context.Background(), &v1.ConfigMap{
			Name:      tplFromCMName,
			Namespace: ExternalSecretNamespace,
			Data: map[string]string{
				tplFromKey: tplFromVal,
			},
		})).To(Succeed())
		Expect(k8sClient.Create(context.Background(), &v1.Secret{
			Name:      tplFromSecretName,
			Namespace: ExternalSecretNamespace,
			Data: map[string][]byte{
				tplFromSecKey: []byte(tplFromSecVal),
			},
		})).To(Succeed())
		tc.externalSecret.Spec.Target.Template = &esv1.ExternalSecretTemplate{
			Metadata: esv1.ExternalSecretTemplateMetadata{},
			Type:     v1.SecretTypeOpaque,
			TemplateFrom: []esv1.TemplateFrom{
				{
					ConfigMap: &esv1.TemplateRef{
						Name: tplFromCMName,
						Items: []esv1.TemplateRefItem{
							{
								Key: tplFromKey,
							},
						},
					},
				},
				{
					Secret: &esv1.TemplateRef{
						Name: tplFromSecretName,
						Items: []esv1.TemplateRefItem{
							{
								Key: tplFromSecKey,
							},
						},
					},
				},
			},
			Data: map[string]string{
				// this should be the data value, not dataFrom
				targetProp: targetPropObj,
				// this should use the value from the map
				"bar": "value from map: {{ .bar | toString }}",
				// just a static value
				tplStaticKey: tplStaticVal,
			},
		}
		tc.externalSecret.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{
			{
				Extract: &esv1.ExternalSecretDataRemoteRef{
					Key: "datamap",
				},
			},
		}
		fakeProvider.WithGetSecret([]byte(secretVal), nil)
		fakeProvider.WithGetSecretMap(map[string][]byte{
			"targetProperty": []byte(FooValue),
			"bar":            []byte(BarValue),
		}, nil)
		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			// check values
			Expect(string(secret.Data[targetProp])).To(Equal(expectedSecretVal))
			Expect(string(secret.Data[tplStaticKey])).To(Equal(tplStaticVal))
			Expect(string(secret.Data["bar"])).To(Equal("value from map: map-bar-value"))
			Expect(string(secret.Data[tplFromKey])).To(Equal("tpl-from-value: someValue // map-bar-value"))
			Expect(string(secret.Data[tplFromSecKey])).To(Equal("tpl-from-sec-value: someValue // map-bar-value"))
		}
	}
	syncTemplateFromKeysAndValues := func(tc *testCase) {
		const tplFromCMName = "template-cm"
		const tplFromSecretName = "template-secret"
		const tplFromKey = "tpl-from-key"
		const tplFromSecKey = "tpl-from-sec-key"
		const tplFromVal = "{{ .targetKey }}-cm: {{ .targetValue }}"
		const tplFromSecVal = "{{ .targetKey }}-sec: {{ .targetValue }}"
		Expect(k8sClient.Create(context.Background(), &v1.ConfigMap{
			Name:      tplFromCMName,
			Namespace: ExternalSecretNamespace,
			Data: map[string]string{
				tplFromKey: tplFromVal,
			},
		})).To(Succeed())
		Expect(k8sClient.Create(context.Background(), &v1.Secret{
			Name:      tplFromSecretName,
			Namespace: ExternalSecretNamespace,
			Data: map[string][]byte{
				tplFromSecKey: []byte(tplFromSecVal),
			},
		})).To(Succeed())
		tc.externalSecret.Spec.Target.Template = &esv1.ExternalSecretTemplate{
			Metadata: esv1.ExternalSecretTemplateMetadata{},
			Type:     v1.SecretTypeOpaque,
			TemplateFrom: []esv1.TemplateFrom{
				{
					ConfigMap: &esv1.TemplateRef{
						Name: tplFromCMName,
						Items: []esv1.TemplateRefItem{
							{
								Key:        tplFromKey,
								TemplateAs: esv1.TemplateScopeKeysAndValues,
							},
						},
					},
				},
				{
					Secret: &esv1.TemplateRef{
						Name: tplFromSecretName,
						Items: []esv1.TemplateRefItem{
							{
								Key:        tplFromSecKey,
								TemplateAs: esv1.TemplateScopeKeysAndValues,
							},
						},
					},
				},
			},
		}
		tc.externalSecret.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{
			{
				Extract: &esv1.ExternalSecretDataRemoteRef{
					Key: "datamap",
				},
			},
		}
		fakeProvider.WithGetSecretMap(map[string][]byte{
			"targetKey":   []byte(FooValue),
			"targetValue": []byte(BarValue),
		}, nil)
		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			// check values
			Expect(string(secret.Data["map-foo-value-cm"])).To(Equal(BarValue))
			Expect(string(secret.Data["map-foo-value-sec"])).To(Equal(BarValue))
		}
	}

	syncTemplateFromLiteral := func(tc *testCase) {
		tplDataVal := "{{ .targetKey }}-literal: {{ .targetValue }}"
		tplAnnotationsVal := "{{ .targetKey }}-annotations: {{ .targetValue }}"
		tplLabelsVal := "{{ .targetKey }}-labels: {{ .targetValue }}"
		tplComplexVal := `
{{- range $k, $v := ( .complex | fromJson )}}
{{ $k }}: {{ $v }}
{{- end }}
`
		tc.externalSecret.Spec.Target.Template = &esv1.ExternalSecretTemplate{
			Metadata: esv1.ExternalSecretTemplateMetadata{},
			Type:     v1.SecretTypeOpaque,
			TemplateFrom: []esv1.TemplateFrom{
				{
					Literal: &tplDataVal,
				},
				{
					Literal: &tplComplexVal,
				},
				{
					Target:  esv1.TemplateTargetAnnotations,
					Literal: &tplAnnotationsVal,
				},
				{
					Target:  esv1.TemplateTargetLabels,
					Literal: &tplLabelsVal,
				},
			},
		}
		tc.externalSecret.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{
			{
				Extract: &esv1.ExternalSecretDataRemoteRef{
					Key: "datamap",
				},
			},
		}
		fakeProvider.WithGetSecretMap(map[string][]byte{
			"targetKey":   []byte(FooValue),
			"targetValue": []byte(BarValue),
			"complex":     []byte("{\"nested\":\"json\",\"can\":\"be\",\"templated\":\"successfully\"}"),
		}, nil)
		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			// check values
			Expect(string(secret.Data["map-foo-value-literal"])).To(Equal(BarValue))
			Expect(string(secret.Data["nested"])).To(Equal("json"))
			Expect(string(secret.Data["can"])).To(Equal("be"))
			Expect(string(secret.Data["templated"])).To(Equal("successfully"))
			Expect(secret.ObjectMeta.Annotations["map-foo-value-annotations"]).To(Equal(BarValue))
			Expect(secret.ObjectMeta.Labels["map-foo-value-labels"]).To(Equal(BarValue))
		}
	}

	refreshWithTemplate := func(tc *testCase) {
		const secretVal = "someValue"
		const tplStaticKey = "tplstatickey"
		const tplStaticVal = "tplstaticvalue"
		tc.externalSecret.Spec.RefreshInterval = &metav1.Duration{Duration: time.Second}
		tc.externalSecret.Spec.Target.Template = &esv1.ExternalSecretTemplate{
			Metadata: esv1.ExternalSecretTemplateMetadata{
				Labels:      map[string]string{"foo": "bar"},
				Annotations: map[string]string{"foo": "bar"},
				Finalizers:  []string{"example.com/finalizer"},
			},
			Type: v1.SecretTypeOpaque,
			Data: map[string]string{
				targetProp:   targetPropObj,
				tplStaticKey: tplStaticVal,
			},
		}
		fakeProvider.WithGetSecret([]byte(secretVal), nil)
		tc.checkSecret = func(es *esv1.ExternalSecret, secret *v1.Secret) {
			// check values
			Expect(string(secret.Data[targetProp])).To(Equal(expectedSecretVal))
			Expect(string(secret.Data[tplStaticKey])).To(Equal(tplStaticVal))

			// labels/annotations/finalizers should be taken from the template
			for k, v := range es.Spec.Target.Template.Metadata.Labels {
				Expect(secret.ObjectMeta.Labels).To(HaveKeyWithValue(k, v))

			}

			// a secret will always have some extra annotations (i.e. hashmap check), so we only check for specific
			// source annotations
			for k, v := range es.Spec.Target.Template.Metadata.Annotations {
				Expect(secret.ObjectMeta.Annotations).To(HaveKeyWithValue(k, v))
			}

			for _, v := range es.Spec.Target.Template.Metadata.Finalizers {
				Expect(secret.ObjectMeta.Finalizers).To(ContainElement(v))
			}

			cleanEs := tc.externalSecret.DeepCopy()

			// now update ExternalSecret
			tc.externalSecret.Spec.Target.Template.Metadata.Annotations["fuzz"] = "buzz"
			tc.externalSecret.Spec.Target.Template.Metadata.Labels["fuzz"] = "buzz"
			tc.externalSecret.Spec.Target.Template.Data["new"] = "value"
			Expect(k8sClient.Patch(context.Background(), tc.externalSecret, client.MergeFrom(cleanEs))).To(Succeed())

			// wait for secret
			sec := &v1.Secret{}
			secretLookupKey := types.NamespacedName{
				Name:      ExternalSecretTargetSecretName,
				Namespace: ExternalSecretNamespace,
			}
			Eventually(func() bool {
				err := k8sClient.Get(context.Background(), secretLookupKey, sec)
				if err != nil {
					return false
				}
				// ensure new data value exist
				return string(sec.Data["new"]) == "value"
			}, time.Second*10, time.Millisecond*200).Should(BeTrue())

			// also check labels/annotations have been updated
			for k, v := range es.Spec.Target.Template.Metadata.Labels {
				Expect(secret.ObjectMeta.Labels).To(HaveKeyWithValue(k, v))

			}
			for k, v := range es.Spec.Target.Template.Metadata.Annotations {
				Expect(secret.ObjectMeta.Annotations).To(HaveKeyWithValue(k, v))
			}
		}
	}

	onlyMetadataFromTemplate := func(tc *testCase) {
		const secretVal = "someValue"
		tc.externalSecret.Spec.RefreshInterval = &metav1.Duration{Duration: time.Second}
		tc.externalSecret.Spec.Target.Template = &esv1.ExternalSecretTemplate{
			Metadata: esv1.ExternalSecretTemplateMetadata{
				Labels:      map[string]string{"foo": "bar"},
				Annotations: map[string]string{"foo": "bar"},
				Finalizers:  []string{"example.com/finalizer"},
			},
		}
		fakeProvider.WithGetSecret([]byte(secretVal), nil)
		tc.checkSecret = func(es *esv1.ExternalSecret, secret *v1.Secret) {
			// check values
			Expect(string(secret.Data[targetProp])).To(Equal(secretVal))

			// labels/annotations/finalizers should be taken from the template
			for k, v := range es.Spec.Target.Template.Metadata.Labels {
				Expect(secret.ObjectMeta.Labels).To(HaveKeyWithValue(k, v))
			}

			for k, v := range es.Spec.Target.Template.Metadata.Annotations {
				Expect(secret.ObjectMeta.Annotations).To(HaveKeyWithValue(k, v))
			}

			for _, v := range es.Spec.Target.Template.Metadata.Finalizers {
				Expect(secret.ObjectMeta.Finalizers).To(ContainElement(v))
			}
		}
	}

	// when the provider secret changes the Kind=Secret value
	// must change, too.
	refreshSecretValue := func(tc *testCase) {
		const targetProp = "targetProperty"
		const secretVal = "someValue"
		fakeProvider.WithGetSecret([]byte(secretVal), nil)
		tc.externalSecret.Spec.RefreshInterval = &metav1.Duration{Duration: time.Second}
		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			// check values
			Expect(string(secret.Data[targetProp])).To(Equal(secretVal))

			// update provider secret
			newValue := "NEW VALUE"
			sec := &v1.Secret{}
			fakeProvider.WithGetSecret([]byte(newValue), nil)
			secretLookupKey := types.NamespacedName{
				Name:      ExternalSecretTargetSecretName,
				Namespace: ExternalSecretNamespace,
			}
			Eventually(func() bool {
				err := k8sClient.Get(context.Background(), secretLookupKey, sec)
				if err != nil {
					return false
				}
				v := sec.Data[targetProp]
				return string(v) == newValue
			}, timeout, interval).Should(BeTrue())
		}
	}

	// when a provider secret was deleted it must be deleted from
	// the secret aswell
	refreshSecretValueMap := func(tc *testCase) {
		fakeProvider.WithGetSecretMap(map[string][]byte{
			"foo": []byte("1111"),
			"bar": []byte("2222"),
		}, nil)
		tc.externalSecret.Spec.Data = []esv1.ExternalSecretData{}
		tc.externalSecret.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{
			{
				Extract: &esv1.ExternalSecretDataRemoteRef{
					Key: remoteKey,
				},
			},
		}
		tc.externalSecret.Spec.RefreshInterval = &metav1.Duration{Duration: time.Second}
		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			// check values
			Expect(string(secret.Data["foo"])).To(Equal("1111"))
			Expect(string(secret.Data["bar"])).To(Equal("2222"))

			// update provider secret
			sec := &v1.Secret{}
			fakeProvider.WithGetSecretMap(map[string][]byte{
				"foo": []byte("1111"),
			}, nil)
			secretLookupKey := types.NamespacedName{
				Name:      ExternalSecretTargetSecretName,
				Namespace: ExternalSecretNamespace,
			}
			Eventually(func() bool {
				err := k8sClient.Get(context.Background(), secretLookupKey, sec)
				if err != nil {
					return false
				}
				return string(sec.Data["foo"]) == "1111" &&
					sec.Data["bar"] == nil // must not be defined, it was deleted
			}, timeout, interval).Should(BeTrue())
		}
	}

	// when a provider secret was deleted it must be deleted from
	// the secret aswell when using a template
	refreshSecretValueMapTemplate := func(tc *testCase) {
		fakeProvider.WithGetSecretMap(map[string][]byte{
			"foo": []byte("1111"),
			"bar": []byte("2222"),
		}, nil)
		tc.externalSecret.Spec.Target.Template = &esv1.ExternalSecretTemplate{}
		tc.externalSecret.Spec.Data = []esv1.ExternalSecretData{}
		tc.externalSecret.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{
			{
				Extract: &esv1.ExternalSecretDataRemoteRef{
					Key: remoteKey,
				},
			},
		}
		tc.externalSecret.Spec.RefreshInterval = &metav1.Duration{Duration: time.Second}
		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			// check values
			Expect(string(secret.Data["foo"])).To(Equal("1111"))
			Expect(string(secret.Data["bar"])).To(Equal("2222"))

			// update provider secret
			sec := &v1.Secret{}
			fakeProvider.WithGetSecretMap(map[string][]byte{
				"foo": []byte("1111"),
			}, nil)
			secretLookupKey := types.NamespacedName{
				Name:      ExternalSecretTargetSecretName,
				Namespace: ExternalSecretNamespace,
			}
			Eventually(func() bool {
				err := k8sClient.Get(context.Background(), secretLookupKey, sec)
				if err != nil {
					return false
				}
				return string(sec.Data["foo"]) == "1111" &&
					sec.Data["bar"] == nil // must not be defined, it was deleted
			}, timeout, interval).Should(BeTrue())
		}
	}

	refreshintervalZero := func(tc *testCase) {
		const targetProp = "targetProperty"
		const secretVal = "someValue"
		fakeProvider.WithGetSecret([]byte(secretVal), nil)
		tc.externalSecret.Spec.RefreshInterval = &metav1.Duration{Duration: 0}
		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			// check values
			Expect(string(secret.Data[targetProp])).To(Equal(secretVal))

			// update provider secret
			newValue := "NEW VALUE"
			sec := &v1.Secret{}
			fakeProvider.WithGetSecret([]byte(newValue), nil)
			secretLookupKey := types.NamespacedName{
				Name:      ExternalSecretTargetSecretName,
				Namespace: ExternalSecretNamespace,
			}
			Consistently(func() bool {
				err := k8sClient.Get(context.Background(), secretLookupKey, sec)
				if err != nil {
					return false
				}
				v := sec.Data[targetProp]
				return string(v) == secretVal
			}, time.Second*10, time.Second).Should(BeTrue())
		}
	}

	deletionPolicyDelete := func(tc *testCase) {
		expVal := []byte("1234")
		// set initial value
		fakeProvider.WithGetAllSecrets(map[string][]byte{
			"foo": expVal,
			"bar": expVal,
		}, nil)
		tc.externalSecret.Spec.Data = nil
		tc.externalSecret.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{
			{
				Find: &esv1.ExternalSecretFind{
					Tags: map[string]string{},
				},
			},
		}
		tc.externalSecret.Spec.Target.DeletionPolicy = esv1.DeletionPolicyDelete
		tc.externalSecret.Spec.RefreshInterval = &metav1.Duration{Duration: time.Second}
		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			Expect(secret.Data["foo"]).To(Equal(expVal))

			// update provider secret
			fakeProvider.WithGetAllSecrets(map[string][]byte{
				"foo": expVal,
			}, nil)
			sec := &v1.Secret{}
			secretLookupKey := types.NamespacedName{
				Name:      ExternalSecretTargetSecretName,
				Namespace: ExternalSecretNamespace,
			}
			Eventually(func() bool {
				By("checking secret value for foo=1234 and bar=nil")
				err := k8sClient.Get(context.Background(), secretLookupKey, sec)
				if err != nil {
					return false
				}
				return bytes.Equal(sec.Data["foo"], expVal) && sec.Data["bar"] == nil
			}, time.Second*10, time.Second).Should(BeTrue())

			// return specific delete err to indicate deletion
			fakeProvider.WithGetAllSecrets(map[string][]byte{}, esv1.NoSecretErr)
			Eventually(func() bool {
				By("checking that secret has been deleted")
				err := k8sClient.Get(context.Background(), secretLookupKey, sec)
				return apierrors.IsNotFound(err)
			}, time.Second*10, time.Second).Should(BeTrue())
		}
	}

	deletionPolicyRetain := func(tc *testCase) {
		expVal := []byte("1234")
		// set initial value
		fakeProvider.WithGetAllSecrets(map[string][]byte{
			"foo": expVal,
			"bar": expVal,
		}, nil)
		tc.externalSecret.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{
			{
				Find: &esv1.ExternalSecretFind{
					Tags: map[string]string{},
				},
			},
		}
		tc.externalSecret.Spec.Target.DeletionPolicy = esv1.DeletionPolicyRetain
		tc.externalSecret.Spec.RefreshInterval = &metav1.Duration{Duration: time.Second}
		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			Expect(secret.Data["foo"]).To(Equal(expVal))

			sec := &v1.Secret{}
			secretLookupKey := types.NamespacedName{
				Name:      ExternalSecretTargetSecretName,
				Namespace: ExternalSecretNamespace,
			}
			// return specific delete err to indicate deletion
			// however this should not trigger a delete
			fakeProvider.WithGetAllSecrets(map[string][]byte{}, esv1.NoSecretErr)
			Consistently(func() bool {
				By("checking that secret has not been deleted")
				err := k8sClient.Get(context.Background(), secretLookupKey, sec)
				if err != nil {
					GinkgoLogr.Error(err, "failed getting a secret")
					return false
				}
				if got := sec.Data["foo"]; !bytes.Equal(got, expVal) {
					GinkgoLogr.Info("received an unexpected secret value", "got", got, "expected", expVal)
					return false
				}
				return true
			}, time.Second*10, time.Second).Should(BeTrue())
		}
	}

	deletionPolicyRetainEmptyData := func(tc *testCase) {
		// set initial value
		fakeProvider.WithGetAllSecrets(make(map[string][]byte), nil)
		tc.externalSecret.Spec.Data = make([]esv1.ExternalSecretData, 0)
		tc.externalSecret.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{
			{
				Find: &esv1.ExternalSecretFind{
					Tags: map[string]string{
						"non-existing-key": "non-existing-value",
					},
				},
			},
		}
		tc.externalSecret.Spec.Target.DeletionPolicy = esv1.DeletionPolicyRetain
		tc.externalSecret.Spec.RefreshInterval = &metav1.Duration{Duration: time.Second}
		tc.checkCondition = func(es *esv1.ExternalSecret) bool {
			expected := []esv1.ExternalSecretStatusCondition{
				{
					Type:    esv1.ExternalSecretReady,
					Status:  v1.ConditionTrue,
					Reason:  esv1.ConditionReasonSecretSynced,
					Message: msgSyncedRetain,
				},
			}

			opts := cmpopts.IgnoreFields(esv1.ExternalSecretStatusCondition{}, "LastTransitionTime")
			if diff := cmp.Diff(expected, es.Status.Conditions, opts); diff != "" {
				GinkgoLogr.Info("(-got, +want)\n%s", "diff", diff)
				return false
			}
			return true
		}
	}

	// merge with existing secret using creationPolicy=Merge
	// if provider secret gets deleted only the managed field should get deleted
	deletionPolicyMerge := func(tc *testCase) {
		const secretVal = "someValue"
		tc.externalSecret.Spec.RefreshInterval = &metav1.Duration{Duration: time.Second}
		tc.externalSecret.Spec.Target.CreationPolicy = esv1.CreatePolicyMerge
		tc.externalSecret.Spec.Target.DeletionPolicy = esv1.DeletionPolicyMerge

		// create secret beforehand
		Expect(k8sClient.Create(context.Background(), &v1.Secret{
			Name:      ExternalSecretTargetSecretName,
			Namespace: ExternalSecretNamespace,
			Data: map[string][]byte{
				existingKey: []byte(existingVal),
			},
		}, client.FieldOwner(FakeManager))).To(Succeed())

		fakeProvider.WithGetSecret([]byte(secretVal), nil)
		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			// check value
			Expect(string(secret.Data[existingKey])).To(Equal(existingVal))
			Expect(string(secret.Data[targetProp])).To(Equal(secretVal))

			sec := &v1.Secret{}
			secretLookupKey := types.NamespacedName{
				Name:      ExternalSecretTargetSecretName,
				Namespace: ExternalSecretNamespace,
			}
			// return specific delete err to indicate deletion
			// however this should not trigger a delete
			// instead expect that only the pre-existing value exists
			fakeProvider.WithGetSecret(nil, esv1.NoSecretErr)
			Eventually(func() bool {
				By("checking that secret has not been deleted and pre-existing key exists")
				err := k8sClient.Get(context.Background(), secretLookupKey, sec)
				return !apierrors.IsNotFound(err) &&
					len(sec.Data) == 1 &&
					bytes.Equal(sec.Data[existingKey], []byte(existingVal))
			}, time.Second*30, time.Second).Should(BeTrue())

		}
	}

	// orphan the secret after the external secret has been deleted
	createSecretPolicyOrphan := func(tc *testCase) {
		const secretVal = "someValue"
		tc.externalSecret.Spec.RefreshInterval = &metav1.Duration{Duration: time.Second}
		tc.externalSecret.Spec.Target.CreationPolicy = esv1.CreatePolicyOrphan

		fakeProvider.WithGetSecret([]byte(secretVal), nil)
		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			// check value
			Expect(string(secret.Data[targetProp])).To(Equal(secretVal))

			sec := &v1.Secret{}
			secretLookupKey := types.NamespacedName{
				Name:      ExternalSecretTargetSecretName,
				Namespace: ExternalSecretNamespace,
			}
			err := k8sClient.Delete(context.Background(), tc.externalSecret)
			Expect(err).ToNot(HaveOccurred())
			Consistently(func() bool {
				By("checking that secret has not been deleted")
				err := k8sClient.Get(context.Background(), secretLookupKey, sec)
				return !apierrors.IsNotFound(err)
			}, time.Second*15, time.Second).Should(BeTrue())
		}
	}

	// with rewrite all keys from a dataFrom operation
	// should be put with new rewriting into the secret
	syncAndRewriteWithDataFrom := func(tc *testCase) {
		tc.externalSecret.Spec.Data = nil
		tc.externalSecret.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{
			{
				Extract: &esv1.ExternalSecretDataRemoteRef{
					Key: remoteKey,
				},
				Rewrite: []esv1.ExternalSecretRewrite{{
					Regexp: &esv1.ExternalSecretRewriteRegexp{
						Source: "(.*)",
						Target: "new-$1",
					},
				}},
			},
			{
				Extract: &esv1.ExternalSecretDataRemoteRef{
					Key: remoteKey,
				},
				Rewrite: []esv1.ExternalSecretRewrite{{
					Regexp: &esv1.ExternalSecretRewriteRegexp{
						Source: "(.*)",
						Target: "old-$1",
					},
				}},
			},
		}
		fakeProvider.WithGetSecretMap(map[string][]byte{
			"foo": []byte(FooValue),
			"bar": []byte(BarValue),
		}, nil)
		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			// check values
			Expect(string(secret.Data["new-foo"])).To(Equal(FooValue))
			Expect(string(secret.Data["new-bar"])).To(Equal(BarValue))
			Expect(string(secret.Data["old-foo"])).To(Equal(FooValue))
			Expect(string(secret.Data["old-bar"])).To(Equal(BarValue))
		}
	}
	// with rewrite keys from dataFrom
	// should error if keys are not compliant
	invalidExtractKeysErrCondition := func(tc *testCase) {
		tc.externalSecret.Spec.Data = nil
		tc.externalSecret.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{
			{
				Extract: &esv1.ExternalSecretDataRemoteRef{
					Key: remoteKey,
				},
				Rewrite: []esv1.ExternalSecretRewrite{{
					Regexp: &esv1.ExternalSecretRewriteRegexp{
						Source: "(.*)",
						Target: "$1",
					},
				}},
			},
		}
		fakeProvider.WithGetSecretMap(map[string][]byte{
			"foo/bar": []byte(FooValue),
			"bar/foo": []byte(BarValue),
		}, nil)
		tc.checkCondition = func(es *esv1.ExternalSecret) bool {
			cond := esv1.GetExternalSecretCondition(es.Status, esv1.ExternalSecretReady)
			if cond == nil || cond.Status != v1.ConditionFalse || cond.Reason != esv1.ConditionReasonSecretSyncedError {
				return false
			}
			return true
		}
		tc.checkCondition = func(es *esv1.ExternalSecret) bool {
			cond := esv1.GetExternalSecretCondition(es.Status, esv1.ExternalSecretReady)
			if cond == nil || cond.Status != v1.ConditionFalse || cond.Reason != esv1.ConditionReasonSecretSyncedError {
				return false
			}
			return true
		}
		tc.checkExternalSecret = func(_ *esv1.ExternalSecret) {
			Eventually(func() bool {
				Expect(testSyncCallsError.WithLabelValues(ExternalSecretName, ExternalSecretNamespace).Write(&metric)).To(Succeed())
				Expect(testExternalSecretReconcileDuration.WithLabelValues(ExternalSecretName, ExternalSecretNamespace).Write(&metricDuration)).To(Succeed())
				return metric.GetCounter().GetValue() >= 2.0 && metricDuration.GetGauge().GetValue() > 0.0
			}, timeout, interval).Should(BeTrue())
			Expect(externalSecretConditionShouldBe(ExternalSecretName, ExternalSecretNamespace, esv1.ExternalSecretReady, v1.ConditionFalse, 1.0)).To(BeTrue())
			Expect(externalSecretConditionShouldBeGone(ExternalSecretName, ExternalSecretNamespace, esv1.ExternalSecretReady, v1.ConditionTrue)).To(BeTrue())
		}

	}

	// with rewrite keys from dataFrom
	// should error if keys are not compliant
	invalidFindKeysErrCondition := func(tc *testCase) {
		tc.externalSecret.Spec.Data = nil
		tc.externalSecret.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{
			{
				Find: &esv1.ExternalSecretFind{
					Name: &esv1.FindName{
						RegExp: ".*",
					},
				},
				Rewrite: []esv1.ExternalSecretRewrite{{
					Regexp: &esv1.ExternalSecretRewriteRegexp{
						Source: "(.*)",
						Target: "$1",
					},
				}},
			},
		}
		fakeProvider.WithGetAllSecrets(map[string][]byte{
			"foo/bar": []byte(FooValue),
			"bar/foo": []byte(BarValue),
		}, nil)
		tc.checkCondition = func(es *esv1.ExternalSecret) bool {
			cond := esv1.GetExternalSecretCondition(es.Status, esv1.ExternalSecretReady)
			if cond == nil || cond.Status != v1.ConditionFalse || cond.Reason != esv1.ConditionReasonSecretSyncedError {
				return false
			}
			return true
		}
		tc.checkCondition = func(es *esv1.ExternalSecret) bool {
			cond := esv1.GetExternalSecretCondition(es.Status, esv1.ExternalSecretReady)
			if cond == nil || cond.Status != v1.ConditionFalse || cond.Reason != esv1.ConditionReasonSecretSyncedError {
				return false
			}
			return true
		}
		tc.checkExternalSecret = func(_ *esv1.ExternalSecret) {
			Eventually(func() bool {
				Expect(testSyncCallsError.WithLabelValues(ExternalSecretName, ExternalSecretNamespace).Write(&metric)).To(Succeed())
				Expect(testExternalSecretReconcileDuration.WithLabelValues(ExternalSecretName, ExternalSecretNamespace).Write(&metricDuration)).To(Succeed())
				return metric.GetCounter().GetValue() >= 2.0 && metricDuration.GetGauge().GetValue() > 0.0
			}, timeout, interval).Should(BeTrue())
			Expect(externalSecretConditionShouldBe(ExternalSecretName, ExternalSecretNamespace, esv1.ExternalSecretReady, v1.ConditionFalse, 1.0)).To(BeTrue())
			Expect(externalSecretConditionShouldBeGone(ExternalSecretName, ExternalSecretNamespace, esv1.ExternalSecretReady, v1.ConditionTrue)).To(BeTrue())
		}

	}

	// with dataFrom all properties from the specified secret
	// should be put into the secret
	syncWithDataFrom := func(tc *testCase) {
		tc.externalSecret.Spec.Data = nil
		tc.externalSecret.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{
			{
				Extract: &esv1.ExternalSecretDataRemoteRef{
					Key: remoteKey,
				},
			},
		}
		fakeProvider.WithGetSecretMap(map[string][]byte{
			"foo": []byte(FooValue),
			"bar": []byte(BarValue),
		}, nil)
		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			// check values
			Expect(string(secret.Data["foo"])).To(Equal(FooValue))
			Expect(string(secret.Data["bar"])).To(Equal(BarValue))
		}
	}
	// with dataFrom.Find the change is on the called method GetAllSecrets
	// all keys should be put into the secret
	syncAndRewriteDataFromFind := func(tc *testCase) {
		tc.externalSecret.Spec.Data = nil
		tc.externalSecret.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{
			{
				Find: &esv1.ExternalSecretFind{
					Name: &esv1.FindName{
						RegExp: "foobar",
					},
				},
				Rewrite: []esv1.ExternalSecretRewrite{
					{
						Regexp: &esv1.ExternalSecretRewriteRegexp{
							Source: "(.*)",
							Target: "new-$1",
						},
					},
				},
			},
		}
		fakeProvider.WithGetAllSecrets(map[string][]byte{
			"foo": []byte(FooValue),
			"bar": []byte(BarValue),
		}, nil)
		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			// check values
			Expect(string(secret.Data["new-foo"])).To(Equal(FooValue))
			Expect(string(secret.Data["new-bar"])).To(Equal(BarValue))
		}
	}

	// with dataFrom.Find the change is on the called method GetAllSecrets
	// all keys should be put into the secret
	syncDataFromFind := func(tc *testCase) {
		tc.externalSecret.Spec.Data = nil
		tc.externalSecret.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{
			{
				Find: &esv1.ExternalSecretFind{
					Name: &esv1.FindName{
						RegExp: "foobar",
					},
				},
			},
		}
		fakeProvider.WithGetAllSecrets(map[string][]byte{
			"foo": []byte(FooValue),
			"bar": []byte(BarValue),
		}, nil)
		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			// check values
			Expect(string(secret.Data["foo"])).To(Equal(FooValue))
			Expect(string(secret.Data["bar"])).To(Equal(BarValue))
		}
	}

	// with dataFrom and using a template
	// should be put into the secret
	syncWithDataFromTemplate := func(tc *testCase) {
		tc.externalSecret.Spec.Data = nil
		tc.externalSecret.Spec.Target = esv1.ExternalSecretTarget{
			Name: ExternalSecretTargetSecretName,
			Template: &esv1.ExternalSecretTemplate{
				Type: v1.SecretTypeTLS,
			},
		}

		tc.externalSecret.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{
			{
				Extract: &esv1.ExternalSecretDataRemoteRef{
					Key: remoteKey,
				},
			},
		}
		fakeProvider.WithGetSecretMap(map[string][]byte{
			"tls.crt": []byte(FooValue),
			"tls.key": []byte(BarValue),
		}, nil)
		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			Expect(secret.Type).To(Equal(v1.SecretTypeTLS))
			// check values
			Expect(string(secret.Data["tls.crt"])).To(Equal(FooValue))
			Expect(string(secret.Data["tls.key"])).To(Equal(BarValue))
		}
	}

	// when a provider errors in a GetSecret call
	// a error condition must be set.
	providerErrCondition := func(tc *testCase) {
		const secretVal = "foobar"
		fakeProvider.WithGetSecret(nil, errors.New("boom"))
		tc.externalSecret.Spec.RefreshInterval = &metav1.Duration{Duration: time.Millisecond * 100}
		tc.checkCondition = func(es *esv1.ExternalSecret) bool {
			cond := esv1.GetExternalSecretCondition(es.Status, esv1.ExternalSecretReady)
			if cond == nil || cond.Status != v1.ConditionFalse || cond.Reason != esv1.ConditionReasonSecretSyncedError {
				return false
			}
			return true
		}
		tc.checkExternalSecret = func(es *esv1.ExternalSecret) {
			Eventually(func() bool {
				Expect(testSyncCallsError.WithLabelValues(ExternalSecretName, ExternalSecretNamespace).Write(&metric)).To(Succeed())
				Expect(testExternalSecretReconcileDuration.WithLabelValues(ExternalSecretName, ExternalSecretNamespace).Write(&metricDuration)).To(Succeed())
				return metric.GetCounter().GetValue() >= 2.0 && metricDuration.GetGauge().GetValue() > 0.0
			}, timeout, interval).Should(BeTrue())
			Expect(externalSecretConditionShouldBe(ExternalSecretName, ExternalSecretNamespace, esv1.ExternalSecretReady, v1.ConditionFalse, 1.0)).To(BeTrue())
			Expect(externalSecretConditionShouldBeGone(ExternalSecretName, ExternalSecretNamespace, esv1.ExternalSecretReady, v1.ConditionTrue)).To(BeTrue())

			// es condition should reflect recovered provider error
			fakeProvider.WithGetSecret([]byte(secretVal), nil)
			esKey := types.NamespacedName{Name: ExternalSecretName, Namespace: ExternalSecretNamespace}
			Eventually(func() bool {
				err := k8sClient.Get(context.Background(), esKey, es)
				if err != nil {
					return false
				}
				// condition must now be true!
				cond := esv1.GetExternalSecretCondition(es.Status, esv1.ExternalSecretReady)
				if cond == nil || cond.Status != v1.ConditionTrue {
					return false
				}
				return true
			}, timeout, interval).Should(BeTrue())
		}
	}

	// When a ExternalSecret references an non-existing SecretStore
	// a error condition must be set.
	storeMissingErrCondition := func(tc *testCase) {
		tc.externalSecret.Spec.SecretStoreRef.Name = "nonexistent"
		tc.checkCondition = func(es *esv1.ExternalSecret) bool {
			cond := esv1.GetExternalSecretCondition(es.Status, esv1.ExternalSecretReady)
			if cond == nil || cond.Status != v1.ConditionFalse || cond.Reason != esv1.ConditionReasonSecretSyncedError {
				return false
			}
			return true
		}
		tc.checkExternalSecret = func(_ *esv1.ExternalSecret) {
			Eventually(func() bool {
				Expect(testSyncCallsError.WithLabelValues(ExternalSecretName, ExternalSecretNamespace).Write(&metric)).To(Succeed())
				Expect(testExternalSecretReconcileDuration.WithLabelValues(ExternalSecretName, ExternalSecretNamespace).Write(&metricDuration)).To(Succeed())
				return metric.GetCounter().GetValue() >= 2.0 && metricDuration.GetGauge().GetValue() > 0.0
			}, timeout, interval).Should(BeTrue())
			Expect(externalSecretConditionShouldBe(ExternalSecretName, ExternalSecretNamespace, esv1.ExternalSecretReady, v1.ConditionFalse, 1.0)).To(BeTrue())
			Expect(externalSecretConditionShouldBeGone(ExternalSecretName, ExternalSecretNamespace, esv1.ExternalSecretReady, v1.ConditionTrue)).To(BeTrue())
		}
	}

	// when the provider constructor errors (e.g. invalid configuration)
	// a SecretSyncedError status condition must be set
	storeConstructErrCondition := func(tc *testCase) {
		fakeProvider.WithNew(func(context.Context, esv1.GenericStore, client.Client,
			string) (esv1.SecretsClient, error) {
			return nil, errors.New("artificial constructor error")
		})
		tc.checkCondition = func(es *esv1.ExternalSecret) bool {
			// condition must be false
			cond := esv1.GetExternalSecretCondition(es.Status, esv1.ExternalSecretReady)
			if cond == nil || cond.Status != v1.ConditionFalse || cond.Reason != esv1.ConditionReasonSecretSyncedError {
				return false
			}
			return true
		}
		tc.checkExternalSecret = func(_ *esv1.ExternalSecret) {
			Eventually(func() bool {
				Expect(testSyncCallsError.WithLabelValues(ExternalSecretName, ExternalSecretNamespace).Write(&metric)).To(Succeed())
				Expect(testExternalSecretReconcileDuration.WithLabelValues(ExternalSecretName, ExternalSecretNamespace).Write(&metricDuration)).To(Succeed())
				return metric.GetCounter().GetValue() >= 2.0 && metricDuration.GetGauge().GetValue() > 0.0
			}, timeout, interval).Should(BeTrue())
			Expect(externalSecretConditionShouldBe(ExternalSecretName, ExternalSecretNamespace, esv1.ExternalSecretReady, v1.ConditionFalse, 1.0)).To(BeTrue())
			Expect(externalSecretConditionShouldBeGone(ExternalSecretName, ExternalSecretNamespace, esv1.ExternalSecretReady, v1.ConditionTrue)).To(BeTrue())
		}
	}

	// when a SecretStore has a controller field set which we don't care about
	// the externalSecret must not be touched
	ignoreMismatchController := func(tc *testCase) {
		tc.secretStore.GetSpec().Controller = "nop"
		tc.checkCondition = func(es *esv1.ExternalSecret) bool {
			cond := esv1.GetExternalSecretCondition(es.Status, esv1.ExternalSecretReady)
			return cond == nil
		}
		tc.checkExternalSecret = func(_ *esv1.ExternalSecret) {
			// Condition True and False should be 0, since the Condition was not created
			Eventually(func() float64 {
				Expect(
					testExternalSecretCondition.WithLabelValues(ExternalSecretName, ExternalSecretNamespace, string(esv1.ExternalSecretReady), string(v1.ConditionTrue)).Write(&metric),
				).To(Succeed())
				return metric.GetGauge().GetValue()
			}, timeout, interval).Should(Equal(0.0))

			Eventually(func() float64 {
				Expect(
					testExternalSecretCondition.WithLabelValues(ExternalSecretName, ExternalSecretNamespace, string(esv1.ExternalSecretReady), string(v1.ConditionFalse)).Write(&metric),
				).To(Succeed())
				return metric.GetGauge().GetValue()
			}, timeout, interval).Should(Equal(0.0))

			Expect(externalSecretConditionShouldBe(ExternalSecretName, ExternalSecretNamespace, esv1.ExternalSecretReady, v1.ConditionFalse, 0.0)).To(BeTrue())
			Consistently(func() []string {
				es := &esv1.ExternalSecret{}
				Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: ExternalSecretName, Namespace: ExternalSecretNamespace}, es)).To(Succeed())
				return es.Finalizers
			}, time.Second, interval).ShouldNot(ContainElement(ExternalSecretFinalizer))
			Expect(externalSecretConditionShouldBeGone(ExternalSecretName, ExternalSecretNamespace, esv1.ExternalSecretReady, v1.ConditionTrue)).To(BeTrue())
		}
	}

	ignoreClusterSecretStoreWhenDisabled := func(tc *testCase) {
		tc.externalSecret.Spec.SecretStoreRef.Kind = esv1.ClusterSecretStoreKind

		skip, err := shouldSkipUnmanagedStore(
			context.Background(), tc.externalSecret.Namespace,
			&Reconciler{ClusterSecretStoreEnabled: false}, tc.externalSecret,
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(skip).To(BeTrue())

		tc.checkCondition = func(es *esv1.ExternalSecret) bool {
			cond := esv1.GetExternalSecretCondition(es.Status, esv1.ExternalSecretReady)
			return cond == nil
		}
	}

	// When the ownership is set to owner, and we delete a dependent child kind=secret
	// it should be recreated without waiting for refresh interval
	checkDeletion := func(tc *testCase) {
		const secretVal = "someValue"
		fakeProvider.WithGetSecret([]byte(secretVal), nil)
		tc.externalSecret.Spec.RefreshInterval = &metav1.Duration{Duration: time.Minute * 10}
		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {

			// check values
			oldUID := secret.UID
			Expect(oldUID).NotTo(BeEmpty())

			// delete the related config
			Expect(k8sClient.Delete(context.TODO(), secret))

			var newSecret v1.Secret
			secretLookupKey := types.NamespacedName{
				Name:      ExternalSecretTargetSecretName,
				Namespace: ExternalSecretNamespace,
			}
			Eventually(func() bool {
				err := k8sClient.Get(context.Background(), secretLookupKey, &newSecret)
				if err != nil {
					return false
				}
				// new secret should be a new, recreated object with a different UID
				return newSecret.UID != oldUID
			}, timeout, interval).Should(BeTrue())
		}
	}

	// Checks that secret annotation has been written based on the data
	checkSecretDataHashAnnotation := func(tc *testCase) {
		const secretVal = "someValue"
		fakeProvider.WithGetSecret([]byte(secretVal), nil)
		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			expectedHash := esutils.ObjectHash(map[string][]byte{
				targetProp: []byte(secretVal),
			})
			Expect(secret.Annotations[esv1.AnnotationDataHash]).To(Equal(expectedHash))
		}
	}

	// Checks that secret annotation has been written based on the all the data for merge keys
	checkMergeSecretDataHashAnnotation := func(tc *testCase) {
		const secretVal = "someValue"
		tc.externalSecret.Spec.Target.CreationPolicy = esv1.CreatePolicyMerge

		// create secret beforehand
		Expect(k8sClient.Create(context.Background(), &v1.Secret{
			Name:      ExternalSecretTargetSecretName,
			Namespace: ExternalSecretNamespace,
			Data: map[string][]byte{
				existingKey: []byte(existingVal),
			},
		}, client.FieldOwner(FakeManager))).To(Succeed())

		fakeProvider.WithGetSecret([]byte(secretVal), nil)
		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			expectedHash := esutils.ObjectHash(map[string][]byte{
				existingKey: []byte(existingVal),
				targetProp:  []byte(secretVal),
			})
			Expect(secret.Annotations[esv1.AnnotationDataHash]).To(Equal(expectedHash))
		}
	}

	// When we amend the created kind=secret, refresh operation should be run again regardless of refresh interval
	checkSecretDataHashAnnotationChange := func(tc *testCase) {
		fakeData := map[string][]byte{
			"targetProperty": []byte(FooValue),
		}
		fakeProvider.WithGetSecretMap(fakeData, nil)
		tc.externalSecret.Spec.RefreshInterval = &metav1.Duration{Duration: time.Minute * 10}
		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			oldHash := secret.Annotations[esv1.AnnotationDataHash]
			oldResourceVersion := secret.ResourceVersion
			Expect(oldHash).NotTo(BeEmpty())

			cleanSecret := secret.DeepCopy()
			secret.Data["new"] = []byte("value")
			secret.ObjectMeta.Annotations[esv1.AnnotationDataHash] = "thisiswronghash"
			Expect(k8sClient.Patch(context.Background(), secret, client.MergeFrom(cleanSecret))).To(Succeed())

			var refreshedSecret v1.Secret
			secretLookupKey := types.NamespacedName{
				Name:      ExternalSecretTargetSecretName,
				Namespace: ExternalSecretNamespace,
			}
			Eventually(func() bool {
				err := k8sClient.Get(context.Background(), secretLookupKey, &refreshedSecret)
				if err != nil {
					return false
				}
				// refreshed secret should have a different generation (sign that it was updated), but since
				// the secret source is the same (not changed), the hash should be reverted to an old value
				return refreshedSecret.ResourceVersion != oldResourceVersion && refreshedSecret.Annotations[esv1.AnnotationDataHash] == oldHash
			}, timeout, interval).Should(BeTrue())
		}
	}

	// When we update the template, remaining keys should not be preserved
	templateShouldRewrite := func(tc *testCase) {
		const secretVal = "someValue"
		fakeProvider.WithGetSecret([]byte(secretVal), nil)
		tc.externalSecret.Spec.RefreshInterval = &metav1.Duration{Duration: time.Minute * 10}
		tc.externalSecret.Spec.Target.Template = &esv1.ExternalSecretTemplate{
			Data: map[string]string{
				"key": `{{.targetProperty}}-foo`,
			},
		}
		tc.checkSecret = func(es *esv1.ExternalSecret, secret *v1.Secret) {
			Expect(secret.Data["key"]).To(Equal([]byte("someValue-foo")))
			newEs := es.DeepCopy()
			newEs.Spec.Target.Template.Data = map[string]string{
				"new": "foo",
			}
			Expect(k8sClient.Patch(context.Background(), newEs, client.MergeFrom(es))).To(Succeed())

			var refreshedSecret v1.Secret
			secretLookupKey := types.NamespacedName{
				Name:      ExternalSecretTargetSecretName,
				Namespace: ExternalSecretNamespace,
			}
			Eventually(func() bool {
				err := k8sClient.Get(context.Background(), secretLookupKey, &refreshedSecret)
				if err != nil {
					return false
				}
				// ensure new data value exist
				return string(refreshedSecret.Data["new"]) == "foo"
			}, time.Second*10, time.Millisecond*200).Should(BeTrue())
		}
	}
	// When we update the template, remaining keys should not be preserved
	templateShouldMerge := func(tc *testCase) {
		const secretVal = "someValue"
		fakeProvider.WithGetSecret([]byte(secretVal), nil)
		tc.externalSecret.Spec.RefreshInterval = &metav1.Duration{Duration: time.Minute * 10}
		tc.externalSecret.Spec.Target.Template = &esv1.ExternalSecretTemplate{
			MergePolicy: esv1.MergePolicyMerge,
			Data: map[string]string{
				"key": `{{.targetProperty}}-foo`,
			},
		}
		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			Expect(secret.Data["key"]).To(Equal([]byte("someValue-foo")))
			Expect(string(secret.Data[targetProp])).To(Equal(secretVal))
		}
	}
	failWhenFetchedSecretContainsNullBytes := func(tc *testCase) {
		tc.externalSecret.Spec.Data[0].RemoteRef.NullBytePolicy = esv1.ExternalSecretNullBytePolicyFail
		fakeProvider.WithGetSecret([]byte(nullByteSecretVal), nil)
		tc.checkCondition = func(es *esv1.ExternalSecret) bool {
			cond := esv1.GetExternalSecretCondition(es.Status, esv1.ExternalSecretReady)
			if cond == nil || cond.Status != v1.ConditionFalse || cond.Reason != esv1.ConditionReasonSecretSyncedError {
				return false
			}
			return true
		}
		tc.checkExternalSecret = func(_ *esv1.ExternalSecret) {
			secretLookupKey := types.NamespacedName{
				Name:      tc.targetSecretName,
				Namespace: ExternalSecretNamespace,
			}
			Consistently(func() bool {
				err := k8sClient.Get(context.Background(), secretLookupKey, &v1.Secret{})
				return apierrors.IsNotFound(err)
			}, time.Second, interval).Should(BeTrue())
		}
	}
	failWhenExtractedSecretContainsNullBytes := func(tc *testCase) {
		tc.externalSecret.Spec.Data = nil
		tc.externalSecret.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{
			{
				Extract: &esv1.ExternalSecretDataRemoteRef{
					Key:            remoteKey,
					NullBytePolicy: esv1.ExternalSecretNullBytePolicyFail,
				},
			},
		}
		fakeProvider.WithGetSecretMap(map[string][]byte{
			"payload": []byte(nullByteSecretVal),
		}, nil)
		tc.checkCondition = func(es *esv1.ExternalSecret) bool {
			cond := esv1.GetExternalSecretCondition(es.Status, esv1.ExternalSecretReady)
			if cond == nil || cond.Status != v1.ConditionFalse || cond.Reason != esv1.ConditionReasonSecretSyncedError {
				return false
			}
			return true
		}
		tc.checkExternalSecret = func(_ *esv1.ExternalSecret) {
			secretLookupKey := types.NamespacedName{
				Name:      tc.targetSecretName,
				Namespace: ExternalSecretNamespace,
			}
			Consistently(func() bool {
				err := k8sClient.Get(context.Background(), secretLookupKey, &v1.Secret{})
				return apierrors.IsNotFound(err)
			}, time.Second, interval).Should(BeTrue())
		}
	}
	failWhenFoundSecretContainsNullBytes := func(tc *testCase) {
		tc.externalSecret.Spec.Data = nil
		tc.externalSecret.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{
			{
				Find: &esv1.ExternalSecretFind{
					Name: &esv1.FindName{
						RegExp: "foobar",
					},
					NullBytePolicy: esv1.ExternalSecretNullBytePolicyFail,
				},
			},
		}
		fakeProvider.WithGetAllSecrets(map[string][]byte{
			"payload": []byte(nullByteSecretVal),
		}, nil)
		tc.checkCondition = func(es *esv1.ExternalSecret) bool {
			cond := esv1.GetExternalSecretCondition(es.Status, esv1.ExternalSecretReady)
			if cond == nil || cond.Status != v1.ConditionFalse || cond.Reason != esv1.ConditionReasonSecretSyncedError {
				return false
			}
			return true
		}
		tc.checkExternalSecret = func(_ *esv1.ExternalSecret) {
			secretLookupKey := types.NamespacedName{
				Name:      tc.targetSecretName,
				Namespace: ExternalSecretNamespace,
			}
			Consistently(func() bool {
				err := k8sClient.Get(context.Background(), secretLookupKey, &v1.Secret{})
				return apierrors.IsNotFound(err)
			}, time.Second, interval).Should(BeTrue())
		}
	}
	useClusterSecretStore := func(tc *testCase) {
		tc.secretStore = &esv1.ClusterSecretStore{
			Name: ExternalSecretStore,
			Spec: esv1.SecretStoreSpec{
				Provider: &esv1.SecretStoreProvider{
					AWS: &esv1.AWSProvider{
						Service: esv1.AWSServiceSecretsManager,
					},
				},
			},
		}
		tc.externalSecret.Spec.SecretStoreRef.Kind = esv1.ClusterSecretStoreKind
		fakeProvider.WithGetSecret([]byte(secretVal), nil)
	}

	// Secret is created when ClusterSecretStore has no conditions
	noConditionsSecretCreated := func(tc *testCase) {
		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			Expect(string(secret.Data[targetProp])).To(Equal(secretVal))
		}
	}

	// Secret is not created when ClusterSecretStore has a single non-matching string condition
	noSecretCreatedWhenNamespaceDoesntMatchStringCondition := func(tc *testCase) {
		tc.secretStore.GetSpec().Conditions = []esv1.ClusterSecretStoreCondition{
			{
				Namespaces: []string{"some-other-ns"},
			},
		}

		tc.checkCondition = func(es *esv1.ExternalSecret) bool {
			cond := esv1.GetExternalSecretCondition(es.Status, esv1.ExternalSecretReady)
			if cond == nil || cond.Status != v1.ConditionFalse || cond.Reason != esv1.ConditionReasonSecretSyncedError {
				return false
			}
			return true
		}
	}

	// Secret is not created when ClusterSecretStore has a single non-matching string condition with multiple names
	noSecretCreatedWhenNamespaceDoesntMatchStringConditionWithMultipleNames := func(tc *testCase) {
		tc.secretStore.GetSpec().Conditions = []esv1.ClusterSecretStoreCondition{
			{
				Namespaces: []string{"some-other-ns", "another-ns"},
			},
		}

		tc.checkCondition = func(es *esv1.ExternalSecret) bool {
			cond := esv1.GetExternalSecretCondition(es.Status, esv1.ExternalSecretReady)
			if cond == nil || cond.Status != v1.ConditionFalse || cond.Reason != esv1.ConditionReasonSecretSyncedError {
				return false
			}
			return true
		}
	}

	// Secret is not created when ClusterSecretStore has a multiple non-matching string condition
	noSecretCreatedWhenNamespaceDoesntMatchMultipleStringCondition := func(tc *testCase) {
		tc.secretStore.GetSpec().Conditions = []esv1.ClusterSecretStoreCondition{
			{
				Namespaces: []string{"some-other-ns"},
			},
			{
				Namespaces: []string{"another-ns"},
			},
		}

		tc.checkCondition = func(es *esv1.ExternalSecret) bool {
			cond := esv1.GetExternalSecretCondition(es.Status, esv1.ExternalSecretReady)
			if cond == nil || cond.Status != v1.ConditionFalse || cond.Reason != esv1.ConditionReasonSecretSyncedError {
				return false
			}
			return true
		}
	}

	// Secret is created when ClusterSecretStore has a single matching string condition
	secretCreatedWhenNamespaceMatchesSingleStringCondition := func(tc *testCase) {
		tc.secretStore.GetSpec().Conditions = []esv1.ClusterSecretStoreCondition{
			{
				Namespaces: []string{ExternalSecretNamespace},
			},
		}

		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			Expect(string(secret.Data[targetProp])).To(Equal(secretVal))
		}
	}
	// Secret is created when ClusterSecretStore has a multiple string conditions, one matching
	secretCreatedWhenNamespaceMatchesMultipleStringConditions := func(tc *testCase) {
		tc.secretStore.GetSpec().Conditions = []esv1.ClusterSecretStoreCondition{
			{
				Namespaces: []string{ExternalSecretNamespace, "some-other-ns"},
			},
		}

		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			Expect(string(secret.Data[targetProp])).To(Equal(secretVal))
		}
	}

	// Secret is not created when ClusterSecretStore has a single non-matching label condition
	noSecretCreatedWhenNamespaceDoesntMatchLabelCondition := func(tc *testCase) {
		tc.secretStore.GetSpec().Conditions = []esv1.ClusterSecretStoreCondition{
			{
				NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"some-label-key": "some-label-value"}},
			},
		}

		tc.checkCondition = func(es *esv1.ExternalSecret) bool {
			cond := esv1.GetExternalSecretCondition(es.Status, esv1.ExternalSecretReady)
			if cond == nil || cond.Status != v1.ConditionFalse || cond.Reason != esv1.ConditionReasonSecretSyncedError {
				return false
			}
			return true
		}
	}

	// Secret is created when ClusterSecretStore has a single matching label condition
	secretCreatedWhenNamespaceMatchOnlyLabelCondition := func(tc *testCase) {
		tc.secretStore.GetSpec().Conditions = []esv1.ClusterSecretStoreCondition{
			{
				NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{NamespaceLabelKey: NamespaceLabelValue}},
			},
		}

		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			Expect(string(secret.Data[targetProp])).To(Equal(secretVal))
		}
	}

	// Secret is not created when ClusterSecretStore has a partially matching label condition
	noSecretCreatedWhenNamespacePartiallyMatchLabelCondition := func(tc *testCase) {
		tc.secretStore.GetSpec().Conditions = []esv1.ClusterSecretStoreCondition{
			{
				NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{NamespaceLabelKey: NamespaceLabelValue, "some-label-key": "some-label-value"}},
			},
		}

		tc.checkCondition = func(es *esv1.ExternalSecret) bool {
			cond := esv1.GetExternalSecretCondition(es.Status, esv1.ExternalSecretReady)
			if cond == nil || cond.Status != v1.ConditionFalse || cond.Reason != esv1.ConditionReasonSecretSyncedError {
				return false
			}
			return true
		}
	}

	// Secret is created when ClusterSecretStore has at least one matching label condition
	secretCreatedWhenNamespaceMatchOneLabelCondition := func(tc *testCase) {
		tc.secretStore.GetSpec().Conditions = []esv1.ClusterSecretStoreCondition{
			{
				NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{NamespaceLabelKey: NamespaceLabelValue}},
			},
			{
				NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"some-label-key": "some-label-value"}},
			},
		}

		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			Expect(string(secret.Data[targetProp])).To(Equal(secretVal))
		}
	}

	// Secret is created when ClusterSecretStore has multiple matching conditions
	secretCreatedWhenNamespaceMatchMultipleConditions := func(tc *testCase) {
		tc.secretStore.GetSpec().Conditions = []esv1.ClusterSecretStoreCondition{
			{
				NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{NamespaceLabelKey: NamespaceLabelValue}},
			},
			{
				Namespaces: []string{ExternalSecretNamespace},
			},
		}

		tc.checkSecret = func(_ *esv1.ExternalSecret, secret *v1.Secret) {
			Expect(string(secret.Data[targetProp])).To(Equal(secretVal))
		}
	}

	// Secret is not created when ClusterSecretStore has multiple non-matching conditions
	noSecretCreatedWhenNamespaceMatchMultipleNonMatchingConditions := func(tc *testCase) {
		tc.secretStore.GetSpec().Conditions = []esv1.ClusterSecretStoreCondition{
			{
				NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"some-label-key": "some-label-value"}},
			},
			{
				Namespaces: []string{"some-other-ns"},
			},
		}

		tc.checkCondition = func(es *esv1.ExternalSecret) bool {
			cond := esv1.GetExternalSecretCondition(es.Status, esv1.ExternalSecretReady)
			if cond == nil || cond.Status != v1.ConditionFalse || cond.Reason != esv1.ConditionReasonSecretSyncedError {
				return false
			}
			return true
		}
	}

	// A manifest target keeps the metadata a real API server maintains. The fake client used
	// by the unit tests accepts an update carrying uid, resourceVersion, creationTimestamp
	// and managedFields without checking any of them, so only a real API server can show
	// that sending the retained metadata back is actually accepted.
	syncManifestTargetKeepsLiveMetadata := func(tc *testCase) {
		tc.externalSecret.Spec.RefreshInterval = &metav1.Duration{Duration: time.Second}
		tc.externalSecret.Spec.Target.CreationPolicy = esv1.CreatePolicyOwner
		tc.externalSecret.Spec.Target.Manifest = &esv1.ManifestReference{
			APIVersion: "v1",
			Kind:       "ConfigMap",
		}
		fakeProvider.WithGetSecret([]byte(secretVal), nil)

		tc.checkExternalSecret = func(es *esv1.ExternalSecret) {
			ctx := context.Background()
			cmKey := types.NamespacedName{Name: ExternalSecretTargetSecretName, Namespace: ExternalSecretNamespace}
			cm := &v1.ConfigMap{}
			Eventually(func() error {
				return k8sClient.Get(ctx, cmKey, cm)
			}, timeout, interval).Should(Succeed())
			Expect(cm.Data[targetProp]).To(Equal(secretVal))
			Expect(cm.OwnerReferences).To(HaveLen(1))
			Expect(cm.OwnerReferences[0].Name).To(Equal(es.Name))

			By("another controller adding metadata to the live target")
			cm.Finalizers = append(cm.Finalizers, "unrelated.example.io/cleanup")
			cm.Labels["other-controller"] = "keep"
			Expect(k8sClient.Update(ctx, cm)).To(Succeed())

			By("the next sync keeping that metadata while rotating the content")
			fakeProvider.WithGetSecret([]byte("rotated"), nil)
			Eventually(func() string {
				if err := k8sClient.Get(ctx, cmKey, cm); err != nil {
					return ""
				}
				return cm.Data[targetProp]
			}, timeout, interval).Should(Equal("rotated"))
			Expect(cm.Finalizers).To(ContainElement("unrelated.example.io/cleanup"))
			Expect(cm.Labels).To(HaveKeyWithValue("other-controller", "keep"))
			Expect(cm.OwnerReferences).To(HaveLen(1))
			Expect(cm.OwnerReferences[0].Name).To(Equal(es.Name))

			By("releasing the finalizer so the target does not linger")
			cm.Finalizers = nil
			Expect(k8sClient.Update(ctx, cm)).To(Succeed())
		}
	}

	DescribeTable(
		"When reconciling an ExternalSecret",
		func(tweaks ...testTweaks) {
			tc := makeDefaultTestcase()
			for _, tweak := range tweaks {
				tweak(tc)
			}
			ctx := context.Background()
			By("creating a secret store and external secret")
			Expect(k8sClient.Create(ctx, tc.secretStore)).To(Succeed())
			Expect(k8sClient.Create(ctx, tc.externalSecret)).Should(Succeed())
			esKey := types.NamespacedName{Name: ExternalSecretName, Namespace: ExternalSecretNamespace}
			createdES := &esv1.ExternalSecret{}
			By("checking the es condition")
			Eventually(func() bool {
				err := k8sClient.Get(ctx, esKey, createdES)
				if err != nil {
					return false
				}
				return tc.checkCondition(createdES)
			}, timeout, interval).Should(BeTrue())
			tc.checkExternalSecret(createdES)

			// this must be optional so we can test faulty es configuration
			if tc.checkSecret != nil {
				syncedSecret := &v1.Secret{}
				secretLookupKey := types.NamespacedName{
					Name:      tc.targetSecretName,
					Namespace: ExternalSecretNamespace,
				}
				if createdES.Spec.Target.Name == "" {
					secretLookupKey = types.NamespacedName{
						Name:      ExternalSecretName,
						Namespace: ExternalSecretNamespace,
					}
				}
				Eventually(func() bool {
					err := k8sClient.Get(ctx, secretLookupKey, syncedSecret)
					return err == nil
				}, timeout, interval).Should(BeTrue())
				tc.checkSecret(createdES, syncedSecret)
			}
		},
		Entry("should recreate deleted secret", checkDeletion),
		Entry("should create proper hash annotation for the external secret", checkSecretDataHashAnnotation),
		Entry("should create proper hash annotation for the external secret with creationPolicy=Merge", checkMergeSecretDataHashAnnotation),
		Entry("es deletes orphaned secrets", deleteOrphanedSecrets),
		Entry("should refresh when the hash annotation doesn't correspond to secret data", checkSecretDataHashAnnotationChange),
		Entry("should use external secret name if target secret name isn't defined", syncWithoutTargetName),
		Entry("should sync to target secrets with naming bigger than 63 characters", syncBigNames),
		Entry("should expose the secret as a provisioned service binding secret", syncBindingSecret),
		Entry("should not expose a provisioned service when no secret is synced", skipBindingSecret),
		Entry("should set labels and annotations from the ExternalSecret", syncLabelsAnnotations),
		Entry("should merge labels and annotations to the ones owned by other entity", mergeLabelsAnnotations),
		Entry("should removed outdated labels and annotations", removeOutdatedLabelsAnnotations),
		Entry("should set prometheus counters", checkPrometheusCounters),
		Entry("should merge with existing secret using creationPolicy=Merge", mergeWithSecret),
		Entry("should kick reconciliation when secret changes using creationPolicy=Merge", mergeWithSecretUpdate),
		Entry("should error if secret doesn't exist when using creationPolicy=Merge", mergeWithSecretErr),
		Entry("should not resolve conflicts with creationPolicy=Merge", mergeWithConflict),
		Entry("should not update unchanged secret using creationPolicy=Merge", mergeWithSecretNoChange),
		Entry("should not delete pre-existing secret with creationPolicy=Orphan", createSecretPolicyOrphan),
		Entry("should sync cluster generator ref", syncWithClusterGeneratorRef),
		Entry("should sync with generatorRef", syncWithGeneratorRef),
		Entry("should not process generatorRef with mismatching controller field", ignoreMismatchControllerForGeneratorRef),
		Entry("should sync with multiple secret stores via sourceRef", syncWithMultipleSecretStores),
		Entry("should sync with template", syncWithTemplate),
		Entry("should sync with template engine v2", syncWithTemplateV2),
		Entry("should sync template with correct value precedence", syncWithTemplatePrecedence),
		Entry("should sync template from keys and values", syncTemplateFromKeysAndValues),
		Entry("should sync template from literal", syncTemplateFromLiteral),
		Entry("should fail when fetched secret data contains null bytes and remoteRef.nullBytePolicy=Fail", failWhenFetchedSecretContainsNullBytes),
		Entry("should fail when extracted secret data contains null bytes and extract.nullBytePolicy=Fail", failWhenExtractedSecretContainsNullBytes),
		Entry("should fail when found secret data contains null bytes and find.nullBytePolicy=Fail", failWhenFoundSecretContainsNullBytes),
		Entry("should update template if ExternalSecret is updated", templateShouldRewrite),
		Entry("should keep data with templates if MergePolicy=Merge", templateShouldMerge),
		Entry("should refresh secret from template", refreshWithTemplate),
		Entry("should be able to use only metadata from template", onlyMetadataFromTemplate),
		Entry("should refresh secret value when provider secret changes", refreshSecretValue),
		Entry("should refresh secret map when provider secret changes", refreshSecretValueMap),
		Entry("should refresh secret map when provider secret changes when using a template", refreshSecretValueMapTemplate),
		Entry("should not refresh secret value when provider secret changes but refreshInterval is zero", refreshintervalZero),
		Entry("should fetch secret using dataFrom", syncWithDataFrom),
		Entry("should rewrite secret using dataFrom", syncAndRewriteWithDataFrom),
		Entry("should not automatically convert from extract if rewrite is used", invalidExtractKeysErrCondition),
		Entry("should fetch secret using dataFrom.find", syncDataFromFind),
		Entry("should rewrite secret using dataFrom.find", syncAndRewriteDataFromFind),
		Entry("should not automatically convert from find if rewrite is used", invalidFindKeysErrCondition),
		Entry("should fetch secret using dataFrom and a template", syncWithDataFromTemplate),
		Entry("should set error condition when provider errors", providerErrCondition),
		Entry("should set an error condition when store does not exist", storeMissingErrCondition),
		Entry("should set an error condition when store provider constructor fails", storeConstructErrCondition),
		Entry("should not process store with mismatching controller field", ignoreMismatchController),
		Entry("should not process cluster secret store when it is disabled", ignoreClusterSecretStoreWhenDisabled),
		Entry("should eventually delete target secret with deletionPolicy=Delete", deletionPolicyDelete),
		Entry("should not delete target secret with deletionPolicy=Retain", deletionPolicyRetain),
		Entry("should update the status properly even if the deletionPolicy is Retain and the data is empty", deletionPolicyRetainEmptyData),
		Entry("should not delete pre-existing secret with deletionPolicy=Merge", deletionPolicyMerge),
		Entry("secret is created when there are no conditions for the cluster secret store", useClusterSecretStore, noConditionsSecretCreated),
		Entry(
			"secret is not created when the condition for the cluster secret store states a different namespace single string condition",
			useClusterSecretStore,
			noSecretCreatedWhenNamespaceDoesntMatchStringCondition,
		),
		Entry(
			"secret is not created when the condition for the cluster secret store states a different namespace single string condition with multiple names",
			useClusterSecretStore,
			noSecretCreatedWhenNamespaceDoesntMatchStringConditionWithMultipleNames,
		),
		Entry(
			"secret is not created when the condition for the cluster secret store states a different namespace multiple string conditions",
			useClusterSecretStore,
			noSecretCreatedWhenNamespaceDoesntMatchMultipleStringCondition,
		),
		Entry(
			"secret is created when the condition for the cluster secret store has only one matching namespace by string condition",
			useClusterSecretStore,
			secretCreatedWhenNamespaceMatchesSingleStringCondition,
		),
		Entry(
			"secret is created when the condition for the cluster secret store has one matching namespace of multiple namespaces by string condition",
			useClusterSecretStore,
			secretCreatedWhenNamespaceMatchesMultipleStringConditions,
		),
		Entry(
			"secret is not created when the condition for the cluster secret store states a non-matching label condition",
			useClusterSecretStore,
			noSecretCreatedWhenNamespaceDoesntMatchLabelCondition,
		),
		Entry("secret is created when the condition for the cluster secret store states a single matching label condition", useClusterSecretStore, secretCreatedWhenNamespaceMatchOnlyLabelCondition),
		Entry(
			"secret is not created when the condition for the cluster secret store states a partially-matching label condition",
			useClusterSecretStore,
			noSecretCreatedWhenNamespacePartiallyMatchLabelCondition,
		),
		Entry("secret is created when one of the label conditions for the cluster secret store matches", useClusterSecretStore, secretCreatedWhenNamespaceMatchOneLabelCondition),
		Entry("secret is created when the namespaces matches multiple cluster secret store conditions", useClusterSecretStore, secretCreatedWhenNamespaceMatchMultipleConditions),
		Entry(
			"secret is not created when the namespaces doesn't match any of multiple cluster secret store conditions",
			useClusterSecretStore,
			noSecretCreatedWhenNamespaceMatchMultipleNonMatchingConditions,
		),
		Entry("manifest target keeps metadata maintained by the API server", syncManifestTargetKeepsLiveMetadata),
	)

	It("prevents CreateOrMerge from retargeting a service account token Secret", func() {
		ctx := context.Background()
		fakeProvider.WithGetSecret([]byte(secretVal), nil)

		tc := makeDefaultTestcase()
		tc.externalSecret.Spec.Target.CreationPolicy = esv1.CreatePolicyCreateOrMerge
		tc.externalSecret.Annotations = map[string]string{
			v1.ServiceAccountNameKey: "higher-priv-workload",
		}

		secretKey := types.NamespacedName{
			Name:      ExternalSecretTargetSecretName,
			Namespace: ExternalSecretNamespace,
		}
		existingSecret := &v1.Secret{
			Name:      secretKey.Name,
			Namespace: secretKey.Namespace,
			Annotations: map[string]string{
				v1.ServiceAccountNameKey: "current-workload",
			},
			Type: v1.SecretTypeServiceAccountToken,
			Data: map[string][]byte{
				targetProp: []byte(secretVal),
			},
		}

		By("creating a service account token Secret for the current workload")
		Expect(k8sClient.Create(ctx, tc.secretStore)).To(Succeed())
		Expect(k8sClient.Create(ctx, existingSecret)).To(Succeed())

		// This is an integration check for the controller's final candidate guard.
		// The candidate keeps the existing type, so without the guard Kubernetes
		// would accept the update and replace the service account annotation.
		By("attempting to retarget the Secret to a higher-privileged workload")
		Expect(k8sClient.Create(ctx, tc.externalSecret)).To(Succeed())

		esKey := types.NamespacedName{Name: ExternalSecretName, Namespace: ExternalSecretNamespace}
		reconciledES := &esv1.ExternalSecret{}
		Eventually(func() bool {
			if err := k8sClient.Get(ctx, esKey, reconciledES); err != nil {
				return false
			}
			condition := esv1.GetExternalSecretCondition(reconciledES.Status, esv1.ExternalSecretReady)
			return condition != nil &&
				condition.Status == v1.ConditionFalse &&
				condition.Reason == esv1.ConditionReasonSecretSyncedError
		}, timeout, interval).Should(BeTrue())

		By("preserving the current workload annotation")
		persistedSecret := &v1.Secret{}
		Expect(k8sClient.Get(ctx, secretKey, persistedSecret)).To(Succeed())
		Expect(persistedSecret.Type).To(Equal(v1.SecretTypeServiceAccountToken))
		Expect(persistedSecret.Annotations).To(HaveKeyWithValue(v1.ServiceAccountNameKey, "current-workload"))
	})

	// Only a real API server enforces delete preconditions; the fake client ignores them.
	DescribeTable("refuses to delete a target changed after the ownership check", func(replaceTarget bool) {
		ctx := context.Background()
		const (
			racedESName  = "raced-es"
			racedTarget  = "raced-configmap"
			replacedBy   = "someone-else"
			replacedData = "data-we-must-not-delete"
		)
		targetKey := types.NamespacedName{Name: racedTarget, Namespace: ExternalSecretNamespace}

		es := &esv1.ExternalSecret{
			Name: racedESName, Namespace: ExternalSecretNamespace,
			Spec: esv1.ExternalSecretSpec{
				Target: esv1.ExternalSecretTarget{
					Name:           racedTarget,
					CreationPolicy: esv1.CreatePolicyOwner,
					DeletionPolicy: esv1.DeletionPolicyDelete,
					Manifest:       &esv1.ManifestReference{APIVersion: "v1", Kind: "ConfigMap"},
				},
			},
		}

		By("creating a target this ExternalSecret controls")
		owned := &v1.ConfigMap{
			Name: racedTarget, Namespace: ExternalSecretNamespace,
			Data: map[string]string{"owner": racedESName},
		}
		owned.OwnerReferences = []metav1.OwnerReference{{
			APIVersion: esv1.SchemeGroupVersion.String(), Kind: esv1.ExtSecretKind,
			Name: racedESName, UID: "a-stale-external-secret-uid", Controller: new(true),
		}}
		Expect(k8sClient.Create(ctx, owned)).To(Succeed())

		By("changing the target between the ownership read and the delete")
		realClient, err := client.NewWithWatch(cfg, client.Options{Scheme: scheme.Scheme})
		Expect(err).ToNot(HaveOccurred())

		swapped := false
		racingClient := interceptor.NewClient(realClient, interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if err := c.Get(ctx, key, obj, opts...); err != nil {
					return err
				}
				if key.Name != racedTarget || swapped {
					return nil
				}
				swapped = true
				changed := &v1.ConfigMap{
					Name: racedTarget, Namespace: ExternalSecretNamespace,
					Data: map[string]string{"owner": replacedBy, "keep": replacedData},
				}
				if replaceTarget {
					Expect(c.Delete(ctx, &v1.ConfigMap{Name: racedTarget, Namespace: ExternalSecretNamespace})).To(Succeed())
					Expect(c.Create(ctx, changed)).To(Succeed())
				} else {
					changed.UID = obj.GetUID()
					changed.ResourceVersion = obj.GetResourceVersion()
					Expect(c.Update(ctx, changed)).To(Succeed())
				}
				return nil
			},
		})

		r := &Reconciler{
			Client: racingClient, Scheme: scheme.Scheme,
			recorder: record.NewFakeRecorder(10), AllowGenericTargets: true,
		}
		err = r.deleteGenericResource(ctx, logr.Discard(), es)

		By("reporting the conflict the API server raised rather than deleting")
		Expect(swapped).To(BeTrue(), "the race was never triggered, so nothing was tested")
		Expect(err).To(HaveOccurred())
		Expect(apierrors.IsConflict(err)).To(BeTrue(), "expected a delete precondition conflict, got: %v", err)

		By("leaving the replacement untouched")
		survivor := &v1.ConfigMap{}
		Expect(k8sClient.Get(ctx, targetKey, survivor)).To(Succeed())
		Expect(survivor.Data).To(HaveKeyWithValue("owner", replacedBy))
		Expect(survivor.Data).To(HaveKeyWithValue("keep", replacedData))
		Expect(survivor.OwnerReferences).To(BeEmpty())
		if !replaceTarget {
			Expect(survivor.UID).To(Equal(owned.UID), "ownership changed without replacing the target")
		}
	},
		Entry("target was replaced", true),
		Entry("ownership changed without replacing the target", false),
	)

	// Regression coverage for issue #6640: refreshPolicy CreatedOnce tracks its
	// "once" on the ExternalSecret's own status, not on whether the target Secret
	// already exists. Recreating the ExternalSecret object therefore re-syncs and
	// overwrites the existing target Secret unless target.immutable is set.
	Context("RefreshPolicy=CreatedOnce recreation (issue #6640)", func() {
		It("overwrites an existing target Secret when the ExternalSecret is recreated without immutable", func() {
			ctx := context.Background()
			const firstVal = "created-once-first"
			const secondVal = "created-once-second"

			tc := makeDefaultTestcase()
			tc.externalSecret.Spec.RefreshPolicy = esv1.RefreshPolicyCreatedOnce
			tc.externalSecret.Spec.Target.CreationPolicy = esv1.CreatePolicyOrphan
			fakeProvider.WithGetSecret([]byte(firstVal), nil)

			By("creating the secret store and external secret")
			Expect(k8sClient.Create(ctx, tc.secretStore)).To(Succeed())
			Expect(k8sClient.Create(ctx, tc.externalSecret)).To(Succeed())

			secretKey := types.NamespacedName{Name: ExternalSecretTargetSecretName, Namespace: ExternalSecretNamespace}
			esKey := types.NamespacedName{Name: ExternalSecretName, Namespace: ExternalSecretNamespace}

			By("waiting for the target secret to be created with the first value")
			Eventually(func() string {
				sec := &v1.Secret{}
				if err := k8sClient.Get(ctx, secretKey, sec); err != nil {
					return ""
				}
				return string(sec.Data[targetProp])
			}, timeout, interval).Should(Equal(firstVal))

			By("changing the provider value; CreatedOnce must not refresh the live ExternalSecret")
			fakeProvider.WithGetSecret([]byte(secondVal), nil)
			Consistently(func() string {
				sec := &v1.Secret{}
				if err := k8sClient.Get(ctx, secretKey, sec); err != nil {
					return ""
				}
				return string(sec.Data[targetProp])
			}, time.Second*3, interval).Should(Equal(firstVal))

			By("deleting the ExternalSecret; creationPolicy=Orphan keeps the target secret")
			Expect(k8sClient.Delete(ctx, tc.externalSecret)).To(Succeed())
			Eventually(func() bool {
				return apierrors.IsNotFound(k8sClient.Get(ctx, esKey, &esv1.ExternalSecret{}))
			}, timeout, interval).Should(BeTrue())
			sec := &v1.Secret{}
			Expect(k8sClient.Get(ctx, secretKey, sec)).To(Succeed())
			Expect(string(sec.Data[targetProp])).To(Equal(firstVal))

			By("recreating an identical ExternalSecret")
			recreated := makeDefaultTestcase().externalSecret
			recreated.Spec.RefreshPolicy = esv1.RefreshPolicyCreatedOnce
			recreated.Spec.Target.CreationPolicy = esv1.CreatePolicyOrphan
			Expect(k8sClient.Create(ctx, recreated)).To(Succeed())

			By("observing the pre-existing target secret is overwritten with the new value")
			Eventually(func() string {
				s := &v1.Secret{}
				if err := k8sClient.Get(ctx, secretKey, s); err != nil {
					return ""
				}
				return string(s.Data[targetProp])
			}, timeout, interval).Should(Equal(secondVal))
		})

		It("preserves an existing target Secret when the ExternalSecret is recreated with target.immutable", func() {
			ctx := context.Background()
			const firstVal = "immutable-first"
			const secondVal = "immutable-second"

			tc := makeDefaultTestcase()
			tc.externalSecret.Spec.RefreshPolicy = esv1.RefreshPolicyCreatedOnce
			tc.externalSecret.Spec.Target.CreationPolicy = esv1.CreatePolicyOrphan
			tc.externalSecret.Spec.Target.Immutable = true
			fakeProvider.WithGetSecret([]byte(firstVal), nil)

			By("creating the secret store and immutable external secret")
			Expect(k8sClient.Create(ctx, tc.secretStore)).To(Succeed())
			Expect(k8sClient.Create(ctx, tc.externalSecret)).To(Succeed())

			secretKey := types.NamespacedName{Name: ExternalSecretTargetSecretName, Namespace: ExternalSecretNamespace}
			esKey := types.NamespacedName{Name: ExternalSecretName, Namespace: ExternalSecretNamespace}

			By("waiting for the immutable target secret to be created")
			Eventually(func() string {
				sec := &v1.Secret{}
				if err := k8sClient.Get(ctx, secretKey, sec); err != nil {
					return ""
				}
				return string(sec.Data[targetProp])
			}, timeout, interval).Should(Equal(firstVal))
			sec := &v1.Secret{}
			Expect(k8sClient.Get(ctx, secretKey, sec)).To(Succeed())
			Expect(sec.Immutable).ToNot(BeNil())
			Expect(*sec.Immutable).To(BeTrue())

			By("changing the provider value and deleting the ExternalSecret")
			fakeProvider.WithGetSecret([]byte(secondVal), nil)
			Expect(k8sClient.Delete(ctx, tc.externalSecret)).To(Succeed())
			Eventually(func() bool {
				return apierrors.IsNotFound(k8sClient.Get(ctx, esKey, &esv1.ExternalSecret{}))
			}, timeout, interval).Should(BeTrue())

			By("recreating the identical immutable ExternalSecret")
			recreated := makeDefaultTestcase().externalSecret
			recreated.Spec.RefreshPolicy = esv1.RefreshPolicyCreatedOnce
			recreated.Spec.Target.CreationPolicy = esv1.CreatePolicyOrphan
			recreated.Spec.Target.Immutable = true
			Expect(k8sClient.Create(ctx, recreated)).To(Succeed())

			By("waiting for the recreated ExternalSecret to reconcile to Ready")
			Eventually(func() bool {
				es := &esv1.ExternalSecret{}
				if err := k8sClient.Get(ctx, esKey, es); err != nil {
					return false
				}
				cond := esv1.GetExternalSecretCondition(es.Status, esv1.ExternalSecretReady)
				return cond != nil && cond.Status == v1.ConditionTrue
			}, timeout, interval).Should(BeTrue())

			By("confirming the pre-existing secret data is preserved despite the changed provider value")
			Consistently(func() string {
				s := &v1.Secret{}
				if err := k8sClient.Get(ctx, secretKey, s); err != nil {
					return ""
				}
				return string(s.Data[targetProp])
			}, time.Second*5, interval).Should(Equal(firstVal))
		})

		It("recreates a deleted target Secret even with target.immutable set (creationPolicy Owner)", func() {
			// immutable only blocks overwriting an EXISTING Secret's data; a
			// deleted Secret no longer exists, so the controller creates a fresh
			// one on the next reconcile (the by-label Secret watch enqueues it).
			ctx := context.Background()
			const val = "immutable-recreate"

			tc := makeDefaultTestcase()
			tc.externalSecret.Spec.RefreshPolicy = esv1.RefreshPolicyCreatedOnce
			tc.externalSecret.Spec.Target.CreationPolicy = esv1.CreatePolicyOwner
			tc.externalSecret.Spec.Target.Immutable = true
			fakeProvider.WithGetSecret([]byte(val), nil)

			Expect(k8sClient.Create(ctx, tc.secretStore)).To(Succeed())
			Expect(k8sClient.Create(ctx, tc.externalSecret)).To(Succeed())

			secretKey := types.NamespacedName{Name: ExternalSecretTargetSecretName, Namespace: ExternalSecretNamespace}

			By("waiting for the immutable target secret to be created")
			secret := &v1.Secret{}
			Eventually(func() bool {
				if err := k8sClient.Get(ctx, secretKey, secret); err != nil {
					return false
				}
				return secret.UID != "" && string(secret.Data[targetProp]) == val
			}, timeout, interval).Should(BeTrue())
			Expect(secret.Immutable).ToNot(BeNil())
			Expect(*secret.Immutable).To(BeTrue())
			oldUID := secret.UID

			By("deleting the target secret")
			Expect(k8sClient.Delete(ctx, secret)).To(Succeed())

			By("observing the controller recreates it as a new object")
			Eventually(func() bool {
				recreated := &v1.Secret{}
				if err := k8sClient.Get(ctx, secretKey, recreated); err != nil {
					return false
				}
				return recreated.UID != "" && recreated.UID != oldUID
			}, timeout, interval).Should(BeTrue())
		})

		It("does not recreate a deleted target Secret with creationPolicy Orphan and refreshPolicy CreatedOnce", func() {
			// With Orphan the controller treats a missing Secret as valid, and
			// CreatedOnce never triggers another refresh, so a deleted Secret is
			// not recreated. immutable is irrelevant to this outcome.
			ctx := context.Background()
			const val = "orphan-created-once"

			tc := makeDefaultTestcase()
			tc.externalSecret.Spec.RefreshPolicy = esv1.RefreshPolicyCreatedOnce
			tc.externalSecret.Spec.Target.CreationPolicy = esv1.CreatePolicyOrphan
			tc.externalSecret.Spec.Target.Immutable = true
			fakeProvider.WithGetSecret([]byte(val), nil)

			Expect(k8sClient.Create(ctx, tc.secretStore)).To(Succeed())
			Expect(k8sClient.Create(ctx, tc.externalSecret)).To(Succeed())

			secretKey := types.NamespacedName{Name: ExternalSecretTargetSecretName, Namespace: ExternalSecretNamespace}

			By("waiting for the target secret to be created")
			secret := &v1.Secret{}
			Eventually(func() bool {
				if err := k8sClient.Get(ctx, secretKey, secret); err != nil {
					return false
				}
				return secret.UID != "" && string(secret.Data[targetProp]) == val
			}, timeout, interval).Should(BeTrue())

			By("deleting the target secret")
			Expect(k8sClient.Delete(ctx, secret)).To(Succeed())
			Eventually(func() bool {
				return apierrors.IsNotFound(k8sClient.Get(ctx, secretKey, &v1.Secret{}))
			}, timeout, interval).Should(BeTrue())

			By("confirming the controller leaves it deleted")
			Consistently(func() bool {
				return apierrors.IsNotFound(k8sClient.Get(ctx, secretKey, &v1.Secret{}))
			}, time.Second*5, interval).Should(BeTrue())
		})

		It("with Orphan + Periodic + immutable: creates, recreates on delete, and keeps the Secret if the ExternalSecret is deleted", func() {
			// Orphan keeps the Secret when the ExternalSecret goes away (no
			// ownerReference), Periodic re-triggers a sync so a deleted Secret is
			// recreated at the next interval, and immutable stops the periodic
			// re-sync from rewriting the live value once it exists.
			ctx := context.Background()
			const val = "orphan-periodic-immutable"

			tc := makeDefaultTestcase()
			tc.externalSecret.Spec.RefreshPolicy = esv1.RefreshPolicyPeriodic
			tc.externalSecret.Spec.RefreshInterval = &metav1.Duration{Duration: time.Second}
			tc.externalSecret.Spec.Target.CreationPolicy = esv1.CreatePolicyOrphan
			tc.externalSecret.Spec.Target.Immutable = true
			fakeProvider.WithGetSecret([]byte(val), nil)

			Expect(k8sClient.Create(ctx, tc.secretStore)).To(Succeed())
			Expect(k8sClient.Create(ctx, tc.externalSecret)).To(Succeed())

			secretKey := types.NamespacedName{Name: ExternalSecretTargetSecretName, Namespace: ExternalSecretNamespace}
			esKey := types.NamespacedName{Name: ExternalSecretName, Namespace: ExternalSecretNamespace}

			By("creating and populating an immutable target secret")
			secret := &v1.Secret{}
			Eventually(func() bool {
				if err := k8sClient.Get(ctx, secretKey, secret); err != nil {
					return false
				}
				return secret.UID != "" && string(secret.Data[targetProp]) == val
			}, timeout, interval).Should(BeTrue())
			Expect(secret.Immutable).ToNot(BeNil())
			Expect(*secret.Immutable).To(BeTrue())
			oldUID := secret.UID

			By("recreating and repopulating it after the target secret is deleted")
			Expect(k8sClient.Delete(ctx, secret)).To(Succeed())
			Eventually(func() bool {
				recreated := &v1.Secret{}
				if err := k8sClient.Get(ctx, secretKey, recreated); err != nil {
					return false
				}
				return recreated.UID != "" && recreated.UID != oldUID &&
					string(recreated.Data[targetProp]) == val &&
					recreated.Immutable != nil && *recreated.Immutable
			}, timeout, interval).Should(BeTrue())

			By("keeping the target secret after the ExternalSecret is deleted")
			Expect(k8sClient.Delete(ctx, tc.externalSecret)).To(Succeed())
			Eventually(func() bool {
				return apierrors.IsNotFound(k8sClient.Get(ctx, esKey, &esv1.ExternalSecret{}))
			}, timeout, interval).Should(BeTrue())
			Consistently(func() bool {
				return k8sClient.Get(ctx, secretKey, &v1.Secret{}) == nil
			}, time.Second*5, interval).Should(BeTrue())
		})
	})

	Context("creationPolicy=CreateOrMerge", func() {
		It("merges into an existing Secret and preserves foreign keys", func() {
			ctx := context.Background()
			const foreignKey = "owned-elsewhere"
			const foreignVal = "keepme"
			const val = "from-provider"

			// a Secret created by another party, with a key ESO does not manage
			Expect(k8sClient.Create(ctx, &v1.Secret{
				Name: ExternalSecretTargetSecretName, Namespace: ExternalSecretNamespace,
				Data: map[string][]byte{foreignKey: []byte(foreignVal)},
			})).To(Succeed())

			tc := makeDefaultTestcase()
			tc.externalSecret.Spec.Target.CreationPolicy = esv1.CreatePolicyCreateOrMerge
			fakeProvider.WithGetSecret([]byte(val), nil)

			Expect(k8sClient.Create(ctx, tc.secretStore)).To(Succeed())
			Expect(k8sClient.Create(ctx, tc.externalSecret)).To(Succeed())

			secretKey := types.NamespacedName{Name: ExternalSecretTargetSecretName, Namespace: ExternalSecretNamespace}
			By("merging the provider key while keeping the foreign key")
			Eventually(func() bool {
				s := &v1.Secret{}
				if err := k8sClient.Get(ctx, secretKey, s); err != nil {
					return false
				}
				return string(s.Data[targetProp]) == val && string(s.Data[foreignKey]) == foreignVal
			}, timeout, interval).Should(BeTrue())
		})

		It("creates when missing, recreates a deleted target immediately under CreatedOnce, and retains on ES delete", func() {
			ctx := context.Background()
			const val = "createormerge-val"

			tc := makeDefaultTestcase()
			tc.externalSecret.Spec.RefreshPolicy = esv1.RefreshPolicyCreatedOnce
			tc.externalSecret.Spec.Target.CreationPolicy = esv1.CreatePolicyCreateOrMerge
			// no RefreshInterval: recreation must not depend on it
			fakeProvider.WithGetSecret([]byte(val), nil)

			Expect(k8sClient.Create(ctx, tc.secretStore)).To(Succeed())
			Expect(k8sClient.Create(ctx, tc.externalSecret)).To(Succeed())

			secretKey := types.NamespacedName{Name: ExternalSecretTargetSecretName, Namespace: ExternalSecretNamespace}
			esKey := types.NamespacedName{Name: ExternalSecretName, Namespace: ExternalSecretNamespace}

			By("creating and populating the target secret")
			secret := &v1.Secret{}
			Eventually(func() bool {
				if err := k8sClient.Get(ctx, secretKey, secret); err != nil {
					return false
				}
				return secret.UID != "" && string(secret.Data[targetProp]) == val
			}, timeout, interval).Should(BeTrue())
			oldUID := secret.UID

			By("recreating it immediately after the target secret is deleted")
			Expect(k8sClient.Delete(ctx, secret)).To(Succeed())
			Eventually(func() bool {
				r := &v1.Secret{}
				if err := k8sClient.Get(ctx, secretKey, r); err != nil {
					return false
				}
				return r.UID != "" && r.UID != oldUID && string(r.Data[targetProp]) == val
			}, timeout, interval).Should(BeTrue())

			By("keeping the target secret after the ExternalSecret is deleted")
			Expect(k8sClient.Delete(ctx, tc.externalSecret)).To(Succeed())
			Eventually(func() bool {
				return apierrors.IsNotFound(k8sClient.Get(ctx, esKey, &esv1.ExternalSecret{}))
			}, timeout, interval).Should(BeTrue())
			Consistently(func() bool {
				return k8sClient.Get(ctx, secretKey, &v1.Secret{}) == nil
			}, time.Second*5, interval).Should(BeTrue())
		})

		It("with immutable, creates and freezes the Secret and recreates it after deletion", func() {
			ctx := context.Background()
			const val = "createormerge-immutable"

			tc := makeDefaultTestcase()
			tc.externalSecret.Spec.RefreshPolicy = esv1.RefreshPolicyCreatedOnce
			tc.externalSecret.Spec.Target.CreationPolicy = esv1.CreatePolicyCreateOrMerge
			tc.externalSecret.Spec.Target.Immutable = true
			fakeProvider.WithGetSecret([]byte(val), nil)

			Expect(k8sClient.Create(ctx, tc.secretStore)).To(Succeed())
			Expect(k8sClient.Create(ctx, tc.externalSecret)).To(Succeed())

			secretKey := types.NamespacedName{Name: ExternalSecretTargetSecretName, Namespace: ExternalSecretNamespace}

			By("creating a populated, immutable target secret")
			secret := &v1.Secret{}
			Eventually(func() bool {
				if err := k8sClient.Get(ctx, secretKey, secret); err != nil {
					return false
				}
				return secret.UID != "" && string(secret.Data[targetProp]) == val
			}, timeout, interval).Should(BeTrue())
			Expect(secret.Immutable).ToNot(BeNil())
			Expect(*secret.Immutable).To(BeTrue())
			oldUID := secret.UID

			By("recreating a fresh immutable secret after deletion")
			Expect(k8sClient.Delete(ctx, secret)).To(Succeed())
			Eventually(func() bool {
				r := &v1.Secret{}
				if err := k8sClient.Get(ctx, secretKey, r); err != nil {
					return false
				}
				return r.UID != "" && r.UID != oldUID && string(r.Data[targetProp]) == val &&
					r.Immutable != nil && *r.Immutable
			}, timeout, interval).Should(BeTrue())
		})
	})
})

var _ = Describe("ExternalSecret refresh logic", func() {
	Context("secret refresh", func() {
		It("should refresh when resource version does not match", func() {
			Expect(shouldRefresh(&esv1.ExternalSecret{
				Spec: esv1.ExternalSecretSpec{
					RefreshInterval: &metav1.Duration{Duration: time.Minute},
				},
				Status: esv1.ExternalSecretStatus{
					SyncedResourceVersion: "some resource version",
				},
			})).To(BeTrue())
		})
		It("should refresh when labels change", func() {
			es := &esv1.ExternalSecret{
				Generation: 1,
				Labels: map[string]string{
					"foo": "bar",
				},
				Spec: esv1.ExternalSecretSpec{
					RefreshInterval: &metav1.Duration{Duration: time.Minute},
				},
				Status: esv1.ExternalSecretStatus{
					RefreshTime: metav1.Now(),
				},
			}
			es.Status.SyncedResourceVersion = ctrlutil.GetResourceVersion(es.ObjectMeta)
			// this should not refresh, rv matches object
			Expect(shouldRefresh(es)).To(BeFalse())

			// change labels without changing the syncedResourceVersion and expect refresh
			es.ObjectMeta.Labels["new"] = "w00t"
			Expect(shouldRefresh(es)).To(BeTrue())
		})

		It("should refresh when annotations change", func() {
			es := &esv1.ExternalSecret{
				Generation: 1,
				Annotations: map[string]string{
					"foo": "bar",
				},
				Spec: esv1.ExternalSecretSpec{
					RefreshInterval: &metav1.Duration{Duration: time.Minute},
				},
				Status: esv1.ExternalSecretStatus{
					RefreshTime: metav1.Now(),
				},
			}
			es.Status.SyncedResourceVersion = ctrlutil.GetResourceVersion(es.ObjectMeta)
			// this should not refresh, rv matches object
			Expect(shouldRefresh(es)).To(BeFalse())

			// change annotations without changing the syncedResourceVersion and expect refresh
			es.ObjectMeta.Annotations["new"] = "w00t"
			Expect(shouldRefresh(es)).To(BeTrue())
		})

		It("should refresh when generation has changed", func() {
			es := &esv1.ExternalSecret{
				Generation: 1,
				Spec: esv1.ExternalSecretSpec{
					RefreshInterval: &metav1.Duration{Duration: time.Minute},
				},
				Status: esv1.ExternalSecretStatus{
					RefreshTime: metav1.Now(),
				},
			}
			es.Status.SyncedResourceVersion = ctrlutil.GetResourceVersion(es.ObjectMeta)
			Expect(shouldRefresh(es)).To(BeFalse())

			// update gen -> refresh
			es.ObjectMeta.Generation = 2
			Expect(shouldRefresh(es)).To(BeTrue())
		})

		It("should skip refresh when refreshInterval is 0", func() {
			es := &esv1.ExternalSecret{
				Generation: 1,
				Spec: esv1.ExternalSecretSpec{
					RefreshInterval: &metav1.Duration{Duration: 0},
				},
				Status: esv1.ExternalSecretStatus{},
			}
			// resource version matches
			es.Status.SyncedResourceVersion = ctrlutil.GetResourceVersion(es.ObjectMeta)
			Expect(shouldRefresh(es)).To(BeFalse())
		})

		It("should refresh when refresh interval has passed", func() {
			es := &esv1.ExternalSecret{
				Generation: 1,
				Spec: esv1.ExternalSecretSpec{
					RefreshInterval: &metav1.Duration{Duration: time.Second},
				},
				Status: esv1.ExternalSecretStatus{
					RefreshTime: metav1.NewTime(metav1.Now().Add(-time.Second * 5)),
				},
			}
			// resource version matches
			es.Status.SyncedResourceVersion = ctrlutil.GetResourceVersion(es.ObjectMeta)
			Expect(shouldRefresh(es)).To(BeTrue())
		})

		It("should refresh when no refresh time was set", func() {
			es := &esv1.ExternalSecret{
				Generation: 1,
				Spec: esv1.ExternalSecretSpec{
					RefreshInterval: &metav1.Duration{Duration: time.Second},
				},
				Status: esv1.ExternalSecretStatus{},
			}
			// resource version matches
			es.Status.SyncedResourceVersion = ctrlutil.GetResourceVersion(es.ObjectMeta)
			Expect(shouldRefresh(es)).To(BeTrue())
		})

	})
	Context("objectmeta hash", func() {
		It("should produce different hashes for different k/v pairs", func() {
			h1 := ctrlutil.HashMeta(metav1.ObjectMeta{
				Generation: 1,
				Annotations: map[string]string{
					"foo": "bar",
				},
			})
			h2 := ctrlutil.HashMeta(metav1.ObjectMeta{
				Generation: 1,
				Annotations: map[string]string{
					"foo": "bing",
				},
			})
			Expect(h1).ToNot(Equal(h2))
		})

		It("should produce different hashes for different generations but same label/annotations", func() {
			h1 := ctrlutil.HashMeta(metav1.ObjectMeta{
				Generation: 1,
				Annotations: map[string]string{
					"foo": "bar",
				},
				Labels: map[string]string{
					"foo": "bar",
				},
			})
			h2 := ctrlutil.HashMeta(metav1.ObjectMeta{
				Generation: 2,
				Annotations: map[string]string{
					"foo": "bar",
				},
				Labels: map[string]string{
					"foo": "bar",
				},
			})
			Expect(h1).To(Equal(h2))
		})

		It("should produce the same hash for the same k/v pairs", func() {
			h1 := ctrlutil.HashMeta(metav1.ObjectMeta{
				Generation: 1,
			})
			h2 := ctrlutil.HashMeta(metav1.ObjectMeta{
				Generation: 1,
			})
			Expect(h1).To(Equal(h2))

			h1 = ctrlutil.HashMeta(metav1.ObjectMeta{
				Generation: 1,
				Annotations: map[string]string{
					"foo": "bar",
				},
			})
			h2 = ctrlutil.HashMeta(metav1.ObjectMeta{
				Generation: 1,
				Annotations: map[string]string{
					"foo": "bar",
				},
			})
			Expect(h1).To(Equal(h2))
		})
	})
})

var _ = Describe("ExternalSecret update predicate", func() {
	It("should ignore status-only updates", func() {
		oldES := &esv1.ExternalSecret{
			Name:       "foo",
			Namespace:  "default",
			Generation: 1,
			Status: esv1.ExternalSecretStatus{
				RefreshTime: metav1.Now(),
			},
		}
		newES := oldES.DeepCopy()
		newES.Status.RefreshTime = metav1.NewTime(time.Now().Add(time.Minute))

		Expect(shouldEnqueueExternalSecretUpdate(oldES, newES)).To(BeFalse())
	})

	It("should enqueue when generation changes", func() {
		oldES := &esv1.ExternalSecret{
			Name:       "foo",
			Namespace:  "default",
			Generation: 1,
		}
		newES := oldES.DeepCopy()
		newES.Generation = 2

		Expect(shouldEnqueueExternalSecretUpdate(oldES, newES)).To(BeTrue())
	})

	It("should enqueue when labels change", func() {
		oldES := &esv1.ExternalSecret{
			Name:       "foo",
			Namespace:  "default",
			Generation: 1,
			Labels: map[string]string{
				"app": "a",
			},
		}
		newES := oldES.DeepCopy()
		newES.Labels["app"] = "b"

		Expect(shouldEnqueueExternalSecretUpdate(oldES, newES)).To(BeTrue())
	})

	It("should enqueue when annotations change", func() {
		oldES := &esv1.ExternalSecret{
			Name:       "foo",
			Namespace:  "default",
			Generation: 1,
			Annotations: map[string]string{
				"note": "a",
			},
		}
		newES := oldES.DeepCopy()
		newES.Annotations["note"] = "b"

		Expect(shouldEnqueueExternalSecretUpdate(oldES, newES)).To(BeTrue())
	})

	It("should enqueue when deletion timestamp changes", func() {
		oldES := &esv1.ExternalSecret{
			Name:       "foo",
			Namespace:  "default",
			Generation: 1,
		}
		newES := oldES.DeepCopy()
		now := metav1.Now()
		newES.DeletionTimestamp = &now

		Expect(shouldEnqueueExternalSecretUpdate(oldES, newES)).To(BeTrue())
	})

	It("should enqueue when finalizers change", func() {
		oldES := &esv1.ExternalSecret{
			Name:       "foo",
			Namespace:  "default",
			Generation: 1,
			Finalizers: []string{"external-secrets.io/finalizer"},
		}
		newES := oldES.DeepCopy()
		newES.Finalizers = nil

		Expect(shouldEnqueueExternalSecretUpdate(oldES, newES)).To(BeTrue())
	})
})

var _ = Describe("ExternalSecret refresh policy", func() {
	Context("RefreshPolicy=CreatedOnce", func() {
		It("should refresh when SyncedResourceVersion is empty", func() {
			es := &esv1.ExternalSecret{
				Spec: esv1.ExternalSecretSpec{
					RefreshPolicy: esv1.RefreshPolicyCreatedOnce,
				},
				Status: esv1.ExternalSecretStatus{
					SyncedResourceVersion: "",
				},
			}
			Expect(shouldRefresh(es)).To(BeTrue())
		})

		It("should refresh when RefreshTime is zero", func() {
			es := &esv1.ExternalSecret{
				Spec: esv1.ExternalSecretSpec{
					RefreshPolicy: esv1.RefreshPolicyCreatedOnce,
				},
				Status: esv1.ExternalSecretStatus{
					SyncedResourceVersion: "some-version",
					RefreshTime:           metav1.Time{},
				},
			}
			Expect(shouldRefresh(es)).To(BeTrue())
		})

		It("should not refresh when already synced", func() {
			es := &esv1.ExternalSecret{
				Spec: esv1.ExternalSecretSpec{
					RefreshPolicy: esv1.RefreshPolicyCreatedOnce,
				},
				Status: esv1.ExternalSecretStatus{
					SyncedResourceVersion: "some-version",
					RefreshTime:           metav1.Now(),
				},
			}
			Expect(shouldRefresh(es)).To(BeFalse())
		})
	})

	Context("RefreshPolicy=OnChange", func() {
		It("should refresh when SyncedResourceVersion is empty", func() {
			es := &esv1.ExternalSecret{
				Spec: esv1.ExternalSecretSpec{
					RefreshPolicy: esv1.RefreshPolicyOnChange,
				},
				Status: esv1.ExternalSecretStatus{
					SyncedResourceVersion: "",
				},
			}
			Expect(shouldRefresh(es)).To(BeTrue())
		})

		It("should refresh when RefreshTime is zero", func() {
			es := &esv1.ExternalSecret{
				Spec: esv1.ExternalSecretSpec{
					RefreshPolicy: esv1.RefreshPolicyOnChange,
				},
				Status: esv1.ExternalSecretStatus{
					RefreshTime: metav1.Time{},
				},
			}
			Expect(shouldRefresh(es)).To(BeTrue())
		})

		It("should refresh when resource version changes", func() {
			es := &esv1.ExternalSecret{
				Generation: 1,
				Annotations: map[string]string{
					"foo": "bar",
				},
				Spec: esv1.ExternalSecretSpec{
					RefreshPolicy: esv1.RefreshPolicyOnChange,
				},
				Status: esv1.ExternalSecretStatus{
					RefreshTime:           metav1.Now(),
					SyncedResourceVersion: "old-version",
				},
			}
			// The temp annotation is added in the shouldRefresh function
			Expect(shouldRefresh(es)).To(BeTrue())
		})

		It("should not refresh when resource version matches", func() {
			es := &esv1.ExternalSecret{
				Generation: 1,
				Spec: esv1.ExternalSecretSpec{
					RefreshPolicy: esv1.RefreshPolicyOnChange,
				},
				Status: esv1.ExternalSecretStatus{
					RefreshTime: metav1.Now(),
				},
			}
			// Set the synced resource version to match the current resource version
			es.Status.SyncedResourceVersion = ctrlutil.GetResourceVersion(es.ObjectMeta)
			Expect(shouldRefresh(es)).To(BeFalse())
		})

		It("should refresh when annotations change", func() {
			es := &esv1.ExternalSecret{
				Generation: 1,
				Annotations: map[string]string{
					"foo": "bar",
				},
				Spec: esv1.ExternalSecretSpec{
					RefreshPolicy: esv1.RefreshPolicyOnChange,
				},
				Status: esv1.ExternalSecretStatus{
					RefreshTime: metav1.Now(),
				},
			}
			// Set the synced resource version to match the current resource version
			es.Status.SyncedResourceVersion = ctrlutil.GetResourceVersion(es.ObjectMeta)
			Expect(shouldRefresh(es)).To(BeFalse())

			es.Annotations["foo"] = "bar1"
			Expect(shouldRefresh(es)).To(BeTrue())
		})

		It("should refresh when spec changes", func() {
			es := &esv1.ExternalSecret{
				Generation: 1,
				Spec: esv1.ExternalSecretSpec{
					RefreshPolicy: esv1.RefreshPolicyOnChange,
					Data: []esv1.ExternalSecretData{
						{
							SecretKey: "key1",
							RemoteRef: esv1.ExternalSecretDataRemoteRef{
								Key: "remote-key1",
							},
						},
					},
				},
				Status: esv1.ExternalSecretStatus{
					RefreshTime: metav1.Now(),
				},
			}
			// Set the synced resource version to match the current resource version
			es.Status.SyncedResourceVersion = ctrlutil.GetResourceVersion(es.ObjectMeta)

			// Initially should not refresh
			Expect(shouldRefresh(es)).To(BeFalse())

			// Update the spec by adding a new data item
			es.ObjectMeta.Generation = 2
			es.Spec.Data = append(es.Spec.Data, esv1.ExternalSecretData{
				SecretKey: "key2",
				RemoteRef: esv1.ExternalSecretDataRemoteRef{
					Key: "remote-key2",
				},
			})

			// The temp annotation is added in the shouldRefresh function to track spec hash
			Expect(shouldRefresh(es)).To(BeTrue())
		})
	})

	Context("Default refresh policy (Periodic)", func() {
		It("should behave like Periodic when RefreshPolicy is not set", func() {
			es := &esv1.ExternalSecret{
				Generation: 1,
				Spec: esv1.ExternalSecretSpec{
					// No RefreshPolicy set, should default to Periodic behavior
					RefreshInterval: &metav1.Duration{Duration: time.Minute},
				},
				Status: esv1.ExternalSecretStatus{
					RefreshTime: metav1.Now(),
				},
			}
			es.Status.SyncedResourceVersion = ctrlutil.GetResourceVersion(es.ObjectMeta)
			Expect(shouldRefresh(es)).To(BeFalse())

			// When refresh interval has passed
			es.Status.RefreshTime = metav1.NewTime(metav1.Now().Add(-time.Minute * 2))
			Expect(shouldRefresh(es)).To(BeTrue())
		})
	})

	Context("RefreshPolicy=Periodic", func() {
		It("should not refresh when refreshInterval is 0 and already synced", func() {
			es := &esv1.ExternalSecret{
				Generation: 1,
				Spec: esv1.ExternalSecretSpec{
					RefreshPolicy:   esv1.RefreshPolicyPeriodic,
					RefreshInterval: &metav1.Duration{Duration: 0},
				},
				Status: esv1.ExternalSecretStatus{
					SyncedResourceVersion: "some-version",
				},
			}
			// Set the synced resource version to match the current resource version
			es.Status.SyncedResourceVersion = ctrlutil.GetResourceVersion(es.ObjectMeta)
			Expect(shouldRefresh(es)).To(BeFalse())
		})

		It("should refresh when resource version changes", func() {
			es := &esv1.ExternalSecret{
				Generation: 2,
				Spec: esv1.ExternalSecretSpec{
					RefreshPolicy:   esv1.RefreshPolicyPeriodic,
					RefreshInterval: &metav1.Duration{Duration: time.Minute},
				},
				Status: esv1.ExternalSecretStatus{
					RefreshTime:           metav1.Now(),
					SyncedResourceVersion: "old-version",
				},
			}
			Expect(shouldRefresh(es)).To(BeTrue())
		})

		It("should refresh when refresh interval has passed", func() {
			es := &esv1.ExternalSecret{
				Generation: 1,
				Spec: esv1.ExternalSecretSpec{
					RefreshPolicy:   esv1.RefreshPolicyPeriodic,
					RefreshInterval: &metav1.Duration{Duration: time.Second},
				},
				Status: esv1.ExternalSecretStatus{
					RefreshTime: metav1.NewTime(metav1.Now().Add(-time.Second * 5)),
				},
			}
			// Resource version matches
			es.Status.SyncedResourceVersion = ctrlutil.GetResourceVersion(es.ObjectMeta)
			Expect(shouldRefresh(es)).To(BeTrue())
		})

		It("should refresh when no refresh time was set", func() {
			es := &esv1.ExternalSecret{
				Generation: 1,
				Spec: esv1.ExternalSecretSpec{
					RefreshPolicy:   esv1.RefreshPolicyPeriodic,
					RefreshInterval: &metav1.Duration{Duration: time.Second},
				},
				Status: esv1.ExternalSecretStatus{},
			}
			// Resource version matches
			es.Status.SyncedResourceVersion = ctrlutil.GetResourceVersion(es.ObjectMeta)
			Expect(shouldRefresh(es)).To(BeTrue())
		})

		It("should refresh when refresh time is in the future", func() {
			es := &esv1.ExternalSecret{
				Generation: 1,
				Spec: esv1.ExternalSecretSpec{
					RefreshPolicy:   esv1.RefreshPolicyPeriodic,
					RefreshInterval: &metav1.Duration{Duration: time.Second},
				},
				Status: esv1.ExternalSecretStatus{
					RefreshTime: metav1.NewTime(time.Now().Add(time.Hour)), // Future time
				},
			}
			// Resource version matches
			es.Status.SyncedResourceVersion = ctrlutil.GetResourceVersion(es.ObjectMeta)
			Expect(shouldRefresh(es)).To(BeTrue())
		})

		It("should refresh when refreshInterval not 0 and spec changes", func() {
			es := &esv1.ExternalSecret{
				Generation: 1,
				Spec: esv1.ExternalSecretSpec{
					RefreshPolicy:   esv1.RefreshPolicyPeriodic,
					RefreshInterval: &metav1.Duration{Duration: 10 * time.Second},
					Data: []esv1.ExternalSecretData{
						{
							SecretKey: "key1",
							RemoteRef: esv1.ExternalSecretDataRemoteRef{
								Key: "remote-key1",
							},
						},
					},
				},
				Status: esv1.ExternalSecretStatus{
					SyncedResourceVersion: "some-version",
					RefreshTime:           metav1.NewTime(metav1.Now().Add(-time.Second * 5)),
				},
			}
			es.Status.SyncedResourceVersion = ctrlutil.GetResourceVersion(es.ObjectMeta)
			Expect(shouldRefresh(es)).To(BeFalse())

			// Update the spec by adding a new data item
			es.ObjectMeta.Generation = 2
			es.Spec.Data = append(es.Spec.Data, esv1.ExternalSecretData{
				SecretKey: "key2",
				RemoteRef: esv1.ExternalSecretDataRemoteRef{
					Key: "remote-key2",
				},
			})

			Expect(shouldRefresh(es)).To(BeTrue())
		})

		It("should not refresh when refreshInterval is 0 even if spec changes", func() {
			es := &esv1.ExternalSecret{
				Generation: 1,
				Spec: esv1.ExternalSecretSpec{
					RefreshPolicy:   esv1.RefreshPolicyPeriodic,
					RefreshInterval: &metav1.Duration{Duration: 0},
					Data: []esv1.ExternalSecretData{
						{
							SecretKey: "key1",
							RemoteRef: esv1.ExternalSecretDataRemoteRef{
								Key: "remote-key1",
							},
						},
					},
				},
				Status: esv1.ExternalSecretStatus{
					SyncedResourceVersion: "some-version",
					RefreshTime:           metav1.Now(),
				},
			}
			// Set the synced resource version to match the current resource version
			es.Status.SyncedResourceVersion = ctrlutil.GetResourceVersion(es.ObjectMeta)
			Expect(shouldRefresh(es)).To(BeFalse())

			// Update the spec by adding a new data item
			es.ObjectMeta.Generation = 2
			es.Spec.Data = append(es.Spec.Data, esv1.ExternalSecretData{
				SecretKey: "key2",
				RemoteRef: esv1.ExternalSecretDataRemoteRef{
					Key: "remote-key2",
				},
			})

			// Should still not refresh because interval is 0
			Expect(shouldRefresh(es)).To(BeFalse())
		})

		It("should not refresh when refreshInterval is 0 even if labels or annotations change", func() {
			es := &esv1.ExternalSecret{
				Generation: 1,
				Labels: map[string]string{
					"original-label": "value",
				},
				Annotations: map[string]string{
					"original-annotation": "value",
				},
				Spec: esv1.ExternalSecretSpec{
					RefreshPolicy:   esv1.RefreshPolicyPeriodic,
					RefreshInterval: &metav1.Duration{Duration: 0},
				},
				Status: esv1.ExternalSecretStatus{
					SyncedResourceVersion: "some-version",
					RefreshTime:           metav1.Now(),
				},
			}
			// Set the synced resource version to match the current resource version
			es.Status.SyncedResourceVersion = ctrlutil.GetResourceVersion(es.ObjectMeta)
			Expect(shouldRefresh(es)).To(BeFalse())

			// Update labels and annotations
			es.ObjectMeta.Labels["new-label"] = "new-value"
			es.ObjectMeta.Annotations["new-annotation"] = "new-value"

			// Should still not refresh because interval is 0
			Expect(shouldRefresh(es)).To(BeFalse())
		})
	})
})

func externalSecretConditionShouldBe(name, ns string, ct esv1.ExternalSecretConditionType, cs v1.ConditionStatus, v float64) bool {
	return Eventually(func() float64 {
		Expect(testExternalSecretCondition.WithLabelValues(name, ns, string(ct), string(cs)).Write(&metric)).To(Succeed())
		return metric.GetGauge().GetValue()
	}, timeout, interval).Should(Equal(v))
}

// externalSecretConditionShouldBeGone asserts no status_condition series exists
// for the given labels. It scans the collected metrics instead of calling
// WithLabelValues, which would create the series at 0 and make the check pass
// unconditionally, mirroring how esmetrics_test.go verifies single-series emit.
func externalSecretConditionShouldBeGone(name, ns string, ct esv1.ExternalSecretConditionType, cs v1.ConditionStatus) bool {
	return Eventually(func() int {
		ch := make(chan prometheus.Metric)
		go func() {
			testExternalSecretCondition.Collect(ch)
			close(ch)
		}()
		count := 0
		for m := range ch {
			var dm dto.Metric
			if err := m.Write(&dm); err != nil {
				continue
			}
			got := map[string]string{}
			for _, lp := range dm.GetLabel() {
				got[lp.GetName()] = lp.GetValue()
			}
			if got["name"] == name && got["namespace"] == ns &&
				got["condition"] == string(ct) && got["status"] == string(cs) {
				count++
			}
		}
		return count
	}, timeout, interval).Should(Equal(0))
}

func init() {
	fakeProvider = fake.New()
	esv1.ForceRegister(fakeProvider, &esv1.SecretStoreProvider{
		AWS: &esv1.AWSProvider{
			Service: esv1.AWSServiceSecretsManager,
		},
	}, esv1.MaintenanceStatusMaintained)

	ctrlmetrics.SetUpLabelNames(false)
	esmetrics.SetUpMetrics()
	testSyncCallsTotal = esmetrics.GetCounterVec(esmetrics.SyncCallsKey)
	testSyncCallsError = esmetrics.GetCounterVec(esmetrics.SyncCallsErrorKey)
	testExternalSecretCondition = esmetrics.GetGaugeVec(esmetrics.ExternalSecretStatusConditionKey)
	testExternalSecretReconcileDuration = esmetrics.GetGaugeVec(esmetrics.ExternalSecretReconcileDurationKey)
}
