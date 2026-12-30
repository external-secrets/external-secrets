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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes/scheme"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/external-secrets/external-secrets/pkg/controllers/externalsecret/validatingclient"
	tpldiag "github.com/external-secrets/external-secrets/runtime/template/diagnostics"
	"github.com/external-secrets/external-secrets/runtime/template/v2/render"
)

func manifestES() *esv1.ExternalSecret {
	return &esv1.ExternalSecret{
		Name: "es", Namespace: "default", UID: "es-uid",
		Spec: esv1.ExternalSecretSpec{Target: esv1.ExternalSecretTarget{
			Name: "target", CreationPolicy: esv1.CreatePolicyOrphan,
			Manifest: &esv1.ManifestReference{APIVersion: "example.io/v1", Kind: "Provider"},
			Template: &esv1.ExternalSecretTemplate{},
		}},
	}
}

func TestBuildManifestPlacesTheValuesInTemplateOrder(t *testing.T) {
	obj, ignored, err := BuildManifest(scheme.Scheme, manifestES(), nil, nil, render.TemplatedManifest{
		// A path of one segment replaces the field, so this one comes before the labels.
		{Target: "metadata", Value: map[string]any{"finalizers": []any{"x"}, "annotations": map[string]any{"note": "kept"}}},
		// A key is one segment of its target, and two spellings of one field reach the same place.
		{Target: "Labels", Key: "team", Value: "first"},
		{Target: "metadata.labels", Key: "team", Value: "second"},
		{Target: "metadata.labels", Value: map[string]any{"tier": "db"}},
		{Target: "spec.config", Key: "app.yaml", Value: map[string]any{"replicas": int64(3)}},
		// Without a key, the entries merge into the map that a path of several segments holds.
		{Target: "spec.config", Value: map[string]any{"mode": "fast"}},
		{Target: "data", Value: map[string]any{"a": "1"}},
		{Target: "Data", Key: "b", Value: "2"},
	})
	require.NoError(t, err)

	assert.Equal(t, []string{"finalizers"}, ignored, "a template sets no metadata but labels and annotations")
	assert.Equal(t, map[string]string{"team": "second", "tier": "db", esv1.LabelManaged: esv1.LabelManagedValue}, obj.GetLabels())
	assert.Equal(t, "kept", obj.GetAnnotations()["note"])
	assert.Empty(t, obj.GetFinalizers())
	assert.Equal(t, map[string]any{"config": map[string]any{"app.yaml": map[string]any{"replicas": int64(3)}, "mode": "fast"}}, obj.Object["spec"])
	assert.Equal(t, map[string]any{"a": "1", "b": "2"}, obj.Object["data"])
	assert.Equal(t, "target", obj.GetName())
	assert.Equal(t, "example.io/v1, Kind=Provider", obj.GroupVersionKind().String())

	hash, err := ManifestContentHash(obj)
	require.NoError(t, err)
	assert.Equal(t, hash, obj.GetAnnotations()[esv1.AnnotationDataHash])
}

func TestBuildManifestNamesTheTemplateOfAValueItCannotPlace(t *testing.T) {
	for name, value := range map[string]render.TemplatedValue{
		"a path through a field that holds text": {Target: "spec.name.first", Value: "x"},
		"a path that does not parse":             {Target: "spec..name", Value: "x"},
		"a key under a field that holds text":    {Target: "spec.name", Key: "first", Value: "x"},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := BuildManifest(scheme.Scheme, manifestES(), nil, nil, render.TemplatedManifest{
				{Target: "spec.name", Value: "text"}, value,
			})
			var failed *render.TemplateError
			require.ErrorAs(t, err, &failed)
			assert.Equal(t, render.TemplateError{Index: 1, Code: tpldiag.Apply}, *failed)
		})
	}
}

func TestManifestWriters(t *testing.T) {
	obj := func() *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "ConfigMap",
			"metadata": map[string]any{"name": "target", "namespace": "default"},
			"data":     map[string]any{"key": "value"},
		}}
	}
	want := validatingclient.Identity{GroupVersionKind: obj().GroupVersionKind(), Namespace: "default", Name: "target"}
	kube := validatingclient.New(fakeclient.NewClientBuilder().WithScheme(scheme.Scheme).Build())

	result, err := ManifestCreateWriter{Client: kube, Want: want, FieldOwner: "owner"}.Write(t.Context(), obj())
	require.NoError(t, err)
	assert.Equal(t, WriteCreated, result)

	changed := obj()
	changed.Object["data"] = map[string]any{"key": "other"}
	result, err = ManifestUpdateWriter{Client: kube, Want: want, FieldOwner: "owner"}.Write(t.Context(), changed)
	require.NoError(t, err)
	assert.Equal(t, WriteUpdated, result)

	// The writers hand their identity to the validating client, which lets no other object through.
	other := obj()
	other.SetName("other")
	result, err = ManifestUpdateWriter{Client: kube, Want: want, FieldOwner: "owner"}.Write(t.Context(), other)
	require.Error(t, err)
	assert.Equal(t, WriteUnchanged, result)
	result, err = ManifestCreateWriter{Client: kube, Want: want, FieldOwner: "owner"}.Write(t.Context(), other)
	require.Error(t, err)
	assert.Equal(t, WriteUnchanged, result)
}
