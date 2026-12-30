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

package validatingclient

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	ctrlutil "github.com/external-secrets/external-secrets/pkg/controllers/util"
)

var (
	secretGVK    = corev1.SchemeGroupVersion.WithKind("Secret")
	configMapGVK = corev1.SchemeGroupVersion.WithKind("ConfigMap")
)

// TestEveryMethodAppliesTheRules sends the same objects through Create, Update and Patch, as a
// typed and as an unstructured value, and expects one verdict from all six.
func TestEveryMethodAppliesTheRules(t *testing.T) {
	want := Identity{GroupVersionKind: secretGVK, Namespace: "ns", Name: "target"}
	tests := []struct {
		name        string
		gvk         schema.GroupVersionKind
		secretType  corev1.SecretType
		annotations map[string]string
		namespace   string
		objectName  string
		wantErr     error
	}{
		{
			name: "opaque Secret that names a service account", gvk: secretGVK, secretType: corev1.SecretTypeOpaque,
			annotations: map[string]string{corev1.ServiceAccountNameKey: "admin"}, namespace: "ns", objectName: "target",
		},
		{name: "service account token that names no service account", gvk: secretGVK, secretType: corev1.SecretTypeServiceAccountToken, namespace: "ns", objectName: "target"},
		{
			name: "service account token that names a service account", gvk: secretGVK, secretType: corev1.SecretTypeServiceAccountToken,
			annotations: map[string]string{corev1.ServiceAccountNameKey: "admin"}, namespace: "ns", objectName: "target",
			wantErr: ErrServiceAccountTokenSecret,
		},
		{name: "bootstrap token", gvk: secretGVK, secretType: corev1.SecretTypeBootstrapToken, namespace: "ns", objectName: "target", wantErr: ErrBootstrapTokenSecret},
		{name: "another name", gvk: secretGVK, namespace: "ns", objectName: "other", wantErr: ErrIdentity},
		{name: "another namespace", gvk: secretGVK, namespace: "kube-system", objectName: "target", wantErr: ErrIdentity},
		{name: "another kind", gvk: configMapGVK, namespace: "ns", objectName: "target", wantErr: ErrIdentity},
	}

	for _, tt := range tests {
		meta := metav1.ObjectMeta{Namespace: tt.namespace, Name: tt.objectName, Annotations: tt.annotations}
		var typed client.Object = &corev1.Secret{ObjectMeta: meta, Type: tt.secretType}
		if tt.gvk == configMapGVK {
			typed = &corev1.ConfigMap{ObjectMeta: meta}
		}
		content, err := runtime.DefaultUnstructuredConverter.ToUnstructured(typed)
		require.NoError(t, err)
		generic := &unstructured.Unstructured{Object: content}
		generic.SetGroupVersionKind(tt.gvk)

		for holder, obj := range map[string]client.Object{"typed": typed, "unstructured": generic} {
			writes := 0
			count := func() error { writes++; return nil }
			c := New(fakeclient.NewClientBuilder().WithScheme(scheme.Scheme).WithInterceptorFuncs(interceptor.Funcs{
				Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error { return count() },
				Update: func(context.Context, client.WithWatch, client.Object, ...client.UpdateOption) error { return count() },
				Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
					return count()
				},
			}).Build())

			methods := map[string]func() error{
				"Create": func() error { return c.Create(context.Background(), obj, want) },
				"Update": func() error { return c.Update(context.Background(), obj, want) },
				"Patch":  func() error { return c.Patch(context.Background(), obj, client.Merge, want) },
			}
			for method, call := range methods {
				t.Run(tt.name+"/"+holder+"/"+method, func(t *testing.T) {
					writes = 0
					err := call()
					if tt.wantErr == nil {
						require.NoError(t, err)
						assert.Equal(t, 1, writes)
						return
					}
					require.ErrorIs(t, err, tt.wantErr)
					assert.Equal(t, tt.wantErr.Error(), ctrlutil.SafeMessage(err), "the rule is what the controller publishes")
					assert.Zero(t, writes, "a rejected object must not reach the API")
				})
			}
		}
	}
}

// TestSecretRulesNeedTheCoreSecretKind checks that a field named type on another kind is no rule.
func TestSecretRulesNeedTheCoreSecretKind(t *testing.T) {
	custom := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "example.io/v1", "kind": "Secret", "type": string(corev1.SecretTypeBootstrapToken),
		"metadata": map[string]any{"namespace": "ns", "name": "target"},
	}}
	c := New(fakeclient.NewClientBuilder().WithScheme(scheme.Scheme).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error { return nil },
	}).Build())

	require.NoError(t, c.Create(context.Background(), custom, Identity{GroupVersionKind: custom.GroupVersionKind(), Namespace: "ns", Name: "target"}))
}

// TestAPIErrorsKeepTheirKindAndLoseTheirText checks that a caller can still branch on an API
// error, and that the text the API server wrote is not what the controller publishes.
func TestAPIErrorsKeepTheirKindAndLoseTheirText(t *testing.T) {
	const canary = "value-quoted-by-the-api-server"
	c := New(fakeclient.NewClientBuilder().WithScheme(scheme.Scheme).WithInterceptorFuncs(interceptor.Funcs{
		Update: func(context.Context, client.WithWatch, client.Object, ...client.UpdateOption) error {
			return apierrors.NewConflict(schema.GroupResource{Resource: "secrets"}, canary, nil)
		},
	}).Build())
	secret := &corev1.Secret{Namespace: "ns", Name: "target"}

	err := c.Update(context.Background(), secret, Identity{GroupVersionKind: secretGVK, Namespace: "ns", Name: "target"})

	require.True(t, apierrors.IsConflict(err))
	assert.NotContains(t, err.Error(), canary)
	assert.NotContains(t, ctrlutil.SafeMessage(err), canary)
}

// TestMetadataOnlyValueGetsTheIdentityRule checks the value the controller patches a label
// with: it carries no Secret type, and it must still be the declared target.
func TestMetadataOnlyValueGetsTheIdentityRule(t *testing.T) {
	c := New(fakeclient.NewClientBuilder().WithScheme(scheme.Scheme).WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
			return nil
		},
	}).Build())
	partial := &metav1.PartialObjectMetadata{}
	partial.SetGroupVersionKind(secretGVK)
	partial.SetNamespace("ns")
	partial.SetName("target")

	require.NoError(t, c.Patch(context.Background(), partial, client.Merge, Identity{GroupVersionKind: secretGVK, Namespace: "ns", Name: "target"}))
	require.ErrorIs(t, c.Patch(context.Background(), partial, client.Merge, Identity{GroupVersionKind: secretGVK, Namespace: "ns", Name: "other"}), ErrIdentity)
}
