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
	"context"
	"errors"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
)

// TestReconcileNamespaceTerminatingIsNotAFailure covers a namespace deleted while a reconcile
// is about to create the target: the API server rejects the create, and nothing is wrong.
func TestReconcileNamespaceTerminatingIsNotAFailure(t *testing.T) {
	_ = esv1.AddToScheme(scheme.Scheme)

	const (
		namespace = "ns"
		esName    = "es"
		storeName = "test-store"
	)

	// The error the NamespaceLifecycle admission plugin returns for a create in a terminating namespace.
	terminating := apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "target",
		errors.New("unable to create new content in namespace ns because it is being terminated"))
	terminating.ErrStatus.Details.Causes = []metav1.StatusCause{{Type: v1.NamespaceTerminatingCause}}

	for _, tt := range []struct {
		name     string
		manifest *esv1.ManifestReference
	}{
		{name: "secret"},
		{name: "generic target", manifest: &esv1.ManifestReference{APIVersion: "v1", Kind: "ConfigMap"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			es := &esv1.ExternalSecret{
				Name: esName, Namespace: namespace, UID: "es-uid",
				Spec: esv1.ExternalSecretSpec{
					RefreshInterval: &metav1.Duration{Duration: time.Hour},
					SecretStoreRef:  esv1.SecretStoreRef{Name: storeName, Kind: esv1.SecretStoreKind},
					Data: []esv1.ExternalSecretData{{
						SecretKey: "key",
						RemoteRef: esv1.ExternalSecretDataRemoteRef{Key: "remote-key"},
					}},
					Target: esv1.ExternalSecretTarget{
						Name:           "target",
						CreationPolicy: esv1.CreatePolicyOwner,
						Manifest:       tt.manifest,
					},
				},
			}
			store := &esv1.SecretStore{
				Name: storeName, Namespace: namespace,
				Spec: esv1.SecretStoreSpec{Provider: &esv1.SecretStoreProvider{
					AWS: &esv1.AWSProvider{Service: esv1.AWSServiceSecretsManager},
				}},
			}

			fakeProvider.Reset()
			defer fakeProvider.Reset()
			fakeProvider.WithGetSecret([]byte("value"), nil)

			creates := 0
			fakeClient := fakeclient.NewClientBuilder().WithScheme(scheme.Scheme).
				WithObjects(es, store).
				WithStatusSubresource(&esv1.ExternalSecret{}).
				WithInterceptorFuncs(interceptor.Funcs{
					Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error {
						creates++
						return terminating
					},
				}).Build()
			r := &Reconciler{
				Renderer: testRenderer,
				Client:   fakeClient, SecretClient: fakeClient, Scheme: scheme.Scheme,
				Log: logr.Discard(), recorder: record.NewFakeRecorder(100),
				AllowGenericTargets: true,
				informerManager:     noopInformerManager{},
				RequeueInterval:     time.Hour,
			}

			result, err := r.Reconcile(context.Background(), ctrl.Request{
				Name: esName, Namespace: namespace,
			})
			require.NoError(t, err)
			assert.Equal(t, ctrl.Result{}, result)
			assert.Equal(t, 1, creates, "the target create must have been attempted")

			synced := &esv1.ExternalSecret{}
			require.NoError(t, r.Get(context.Background(),
				types.NamespacedName{Name: esName, Namespace: namespace}, synced))
			assert.Nil(t, esv1.GetExternalSecretCondition(synced.Status, esv1.ExternalSecretReady),
				"a terminating namespace must not be reported as a failed sync")
		})
	}
}
