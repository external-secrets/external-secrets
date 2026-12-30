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

package target

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/external-secrets/external-secrets/pkg/controllers/externalsecret/validatingclient"
	"github.com/external-secrets/external-secrets/pkg/controllers/templating"
	ctrlutil "github.com/external-secrets/external-secrets/pkg/controllers/util"
	"github.com/external-secrets/external-secrets/runtime/esutils"
)

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, esv1.AddToScheme(scheme))
	return scheme
}

func externalSecret(change func(*esv1.ExternalSecret)) *esv1.ExternalSecret {
	es := &esv1.ExternalSecret{Name: "es", Namespace: "team-a", UID: "es-uid", Labels: map[string]string{"from": "es"}}
	es.Spec.Target.CreationPolicy = esv1.CreatePolicyOrphan
	if change != nil {
		change(es)
	}
	return es
}

// liveSecret is a Secret that ExternalSecret "es" wrote before: it manages one data key, one
// label and one annotation, and something else added the others.
func liveSecret() *corev1.Secret {
	return &corev1.Secret{
		Name: "es", Namespace: "team-a", UID: "secret-uid",
		Labels:      map[string]string{"managed": "old", "foreign": "label"},
		Annotations: map[string]string{"managed": "old", "foreign": "annotation"},
		ManagedFields: []metav1.ManagedFieldsEntry{{
			Manager: templating.FieldOwner("es"),
			FieldsV1: &metav1.FieldsV1{Raw: []byte(
				`{"f:data":{"f:managed":{}},"f:metadata":{"f:labels":{"f:managed":{}},"f:annotations":{"f:managed":{}}}}`)},
		}},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{"managed": []byte("old"), "foreign": []byte("data")},
	}
}

func TestBuildSecretOnCreate(t *testing.T) {
	es := externalSecret(func(es *esv1.ExternalSecret) {
		es.Spec.Target.Name = "target"
		es.Spec.Target.CreationPolicy = esv1.CreatePolicyOwner
		es.Spec.Target.Immutable = true
		es.Spec.Target.Template = &esv1.ExternalSecretTemplate{Type: corev1.SecretTypeBasicAuth, Data: map[string]string{"k": "unused text"}}
	})

	secret, err := BuildSecret(testScheme(t), es, nil,
		map[string][]byte{"provider": []byte("data")},
		map[string][]byte{"k": []byte("templated")}, map[string]string{"l": "templated"}, map[string]string{"a": "templated"})
	require.NoError(t, err)

	assert.Equal(t, types.NamespacedName{Namespace: "team-a", Name: "target"}, client.ObjectKeyFromObject(secret))
	assert.Equal(t, corev1.SecretTypeBasicAuth, secret.Type)
	assert.True(t, *secret.Immutable)
	assert.Equal(t, map[string][]byte{"k": []byte("templated")}, secret.Data, "a data template keeps provider data out")
	assert.Equal(t, map[string]string{
		"l": "templated", esv1.LabelManaged: esv1.LabelManagedValue, esv1.LabelOwner: esutils.ObjectHash("team-a/es"),
	}, secret.Labels, "a template replaces the labels of the ExternalSecret")
	assert.Equal(t, map[string]string{"a": "templated", esv1.AnnotationDataHash: esutils.ObjectHash(secret.Data)}, secret.Annotations)
	require.Len(t, secret.OwnerReferences, 1)
	assert.Equal(t, "es", secret.OwnerReferences[0].Name)
}

func TestBuildSecretOnUpdate(t *testing.T) {
	for name, tt := range map[string]struct {
		change     func(*esv1.ExternalSecret)
		data       map[string][]byte
		wantData   map[string][]byte
		wantLabels map[string]string
		wantErr    error
		ownedByFoo bool
	}{
		"what the ExternalSecret managed before goes, and the rest of the data too": {
			wantData:   map[string][]byte{"provider": []byte("data")},
			wantLabels: map[string]string{"foreign": "label", "from": "es", esv1.LabelManaged: esv1.LabelManagedValue},
		},
		"a Merge creation policy keeps the keys of others": {
			change:     func(es *esv1.ExternalSecret) { es.Spec.Target.CreationPolicy = esv1.CreatePolicyMerge },
			wantData:   map[string][]byte{"provider": []byte("data"), "foreign": []byte("data")},
			wantLabels: map[string]string{"foreign": "label", "from": "es", esv1.LabelManaged: esv1.LabelManagedValue},
		},
		"a templated key wins over provider data and over an existing key": {
			change: func(es *esv1.ExternalSecret) {
				es.Spec.Target.CreationPolicy = esv1.CreatePolicyCreateOrMerge
				es.Spec.Target.Template = &esv1.ExternalSecretTemplate{MergePolicy: esv1.MergePolicyMerge, Data: map[string]string{"foreign": ""}}
			},
			data:       map[string][]byte{"foreign": []byte("templated"), "provider": []byte("templated")},
			wantData:   map[string][]byte{"foreign": []byte("templated"), "provider": []byte("templated")},
			wantLabels: map[string]string{"foreign": "label", esv1.LabelManaged: esv1.LabelManagedValue},
		},
		"an immutable Secret that exists keeps its content": {
			change:     func(es *esv1.ExternalSecret) { es.Spec.Target.Immutable = true },
			wantData:   map[string][]byte{"managed": []byte("old"), "foreign": []byte("data")},
			wantLabels: map[string]string{"managed": "old", "foreign": "label", esv1.LabelManaged: esv1.LabelManagedValue},
		},
		"a Secret of another ExternalSecret is refused": {
			ownedByFoo: true,
			wantErr:    ErrSecretIsOwned,
		},
	} {
		t.Run(name, func(t *testing.T) {
			existing := liveSecret()
			if tt.ownedByFoo {
				existing.OwnerReferences = []metav1.OwnerReference{{
					APIVersion: esv1.SchemeGroupVersion.String(), Kind: esv1.ExtSecretKind, Name: "foo", Controller: new(true),
				}}
			}
			before := existing.DeepCopy()

			secret, err := BuildSecret(testScheme(t), externalSecret(tt.change), existing, map[string][]byte{"provider": []byte("data")}, tt.data, nil, nil)
			assert.Equal(t, before, existing, "the existing Secret is read, never changed")
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				assert.Nil(t, secret, "no partial object reaches a writer")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantData, secret.Data)
			assert.Equal(t, tt.wantLabels, secret.Labels)
			assert.Equal(t, esutils.ObjectHash(secret.Data), secret.Annotations[esv1.AnnotationDataHash])
			assert.Equal(t, existing.UID, secret.UID)
		})
	}
}

func TestSecretWriters(t *testing.T) {
	want := validatingclient.Identity{GroupVersionKind: corev1.SchemeGroupVersion.WithKind("Secret"), Namespace: "team-a", Name: "es"}
	changedMetadata := func(s *corev1.Secret) { s.Labels["new"] = "label" }
	changedData := func(s *corev1.Secret) { s.Data["new"] = []byte("data") }

	for name, tt := range map[string]struct {
		immutable   bool
		change      []func(*corev1.Secret)
		want        KubernetesWriteResult
		wantErr     error
		wantUpdates int
		wantLabel   bool // the new label reached the API
		wantData    bool // the new key reached the API
	}{
		"an equal Secret sends nothing":                       {want: WriteUnchanged},
		"a changed Secret is sent whole":                      {change: []func(*corev1.Secret){changedMetadata, changedData}, want: WriteUpdated, wantUpdates: 1, wantLabel: true, wantData: true},
		"an immutable Secret gets its metadata in one update": {immutable: true, change: []func(*corev1.Secret){changedMetadata}, want: WriteMetadataOnly, wantUpdates: 1, wantLabel: true},
		"an immutable Secret refuses new data":                {immutable: true, change: []func(*corev1.Secret){changedData}, want: WriteUnchanged, wantErr: ErrSecretImmutable},
		"an immutable Secret gets its metadata, then refuses": {immutable: true, change: []func(*corev1.Secret){changedMetadata, changedData}, want: WriteMetadataOnly, wantErr: ErrSecretImmutable, wantUpdates: 1, wantLabel: true},
		"another object than the declared target is not sent": {change: []func(*corev1.Secret){func(s *corev1.Secret) { s.Name = "other" }}, want: WriteUnchanged, wantErr: validatingclient.ErrIdentity},
	} {
		t.Run(name, func(t *testing.T) {
			live := liveSecret()
			live.ManagedFields = nil
			live.Immutable = &tt.immutable
			updates := 0
			kube := fakeclient.NewClientBuilder().WithObjects(live).WithInterceptorFuncs(interceptor.Funcs{
				Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
					updates++
					return c.Update(ctx, obj, opts...)
				},
			}).Build()
			existing := &corev1.Secret{}
			require.NoError(t, kube.Get(t.Context(), client.ObjectKeyFromObject(live), existing))
			secret := existing.DeepCopy()
			for _, change := range tt.change {
				change(secret)
			}

			got, err := SecretUpdateWriter{Client: validatingclient.New(kube), Want: want, FieldOwner: "owner", Existing: existing}.Write(t.Context(), secret)
			assert.Equal(t, tt.want, got)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				assert.NotEmpty(t, ctrlutil.SafeMessage(err), "the controller may publish why")
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.wantUpdates, updates)

			stored := &corev1.Secret{}
			require.NoError(t, kube.Get(t.Context(), client.ObjectKeyFromObject(live), stored))
			assert.Equal(t, tt.wantLabel, stored.Labels["new"] == "label")
			assert.Equal(t, tt.wantData, stored.Data["new"] != nil)
		})
	}

	t.Run("create", func(t *testing.T) {
		kube := fakeclient.NewClientBuilder().Build()
		writer := SecretCreateWriter{Client: validatingclient.New(kube), Want: want, FieldOwner: "owner"}

		got, err := writer.Write(t.Context(), &corev1.Secret{Namespace: "team-a", Name: "other"})
		require.ErrorIs(t, err, validatingclient.ErrIdentity)
		assert.Equal(t, WriteUnchanged, got)

		got, err = writer.Write(t.Context(), &corev1.Secret{Namespace: "team-a", Name: "es"})
		require.NoError(t, err)
		assert.Equal(t, WriteCreated, got)
		require.NoError(t, kube.Get(t.Context(), types.NamespacedName{Namespace: "team-a", Name: "es"}, &corev1.Secret{}))
	})
}
