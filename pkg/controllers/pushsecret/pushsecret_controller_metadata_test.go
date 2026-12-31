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

package pushsecret

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esapi "github.com/external-secrets/external-secrets/apis/externalsecrets/v1alpha1"
	genv1alpha1 "github.com/external-secrets/external-secrets/apis/generators/v1alpha1"
)

func TestReconcileCallerMetadata(t *testing.T) {
	for _, kind := range []string{esv1.SecretStoreKind, esv1.ClusterSecretStoreKind} {
		for _, generator := range []bool{false, true} {
			t.Run(kind+map[bool]string{false: "/secret", true: "/generator"}[generator], func(t *testing.T) {
				testReconcileCallerMetadata(t, kind, generator)
			})
		}
	}
}

func testReconcileCallerMetadata(t *testing.T, kind string, generator bool) {
	t.Helper()
	var mu sync.Mutex
	requests := make(map[string]int)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests[r.Method+" "+r.URL.Path]++
		mu.Unlock()
		if r.Header.Get("X-Name") != "publish" || r.Header.Get("X-Namespace") != "apps" ||
			r.Header.Get("X-Kind") != "PushSecret" ||
			r.Header.Get("X-Application") != "payments" ||
			r.URL.Query().Get("caller") != "publish" {
			t.Errorf("incorrect caller metadata: headers=%v query=%v", r.Header, r.URL.Query())
		}
		if r.URL.Path == "/generate" {
			_, _ = w.Write([]byte(`{"password":"value"}`))
			return
		}
		switch r.Method {
		case http.MethodGet:
			w.WriteHeader(http.StatusNotFound)
		case http.MethodPost:
			body, err := io.ReadAll(r.Body)
			if err != nil || string(body) != "publish/value" {
				t.Errorf("push body = %q, error = %v", body, err)
			}
		case http.MethodDelete:
		default:
			t.Errorf("unexpected request method %s", r.Method)
		}
	}))
	defer server.Close()

	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, esv1.AddToScheme(scheme))
	require.NoError(t, esapi.AddToScheme(scheme))
	require.NoError(t, genv1alpha1.AddToScheme(scheme))
	headers := map[string]string{
		"X-Kind":        `{{ .caller.kind }}`,
		"X-Name":        `{{ .caller.name }}`,
		"X-Namespace":   `{{ .caller.namespace }}`,
		"X-Application": `{{ index .caller.labels "example.com/application" }}`,
	}
	spec := esv1.SecretStoreSpec{Provider: &esv1.SecretStoreProvider{
		Webhook: &esv1.WebhookProvider{
			URL:     server.URL + `/push?caller={{ .caller.name }}`,
			Headers: headers,
			Body:    `{{ .caller.name }}/{{ index .remoteRef "key" }}`,
		},
	}}
	var store client.Object = &esv1.SecretStore{Name: "webhook", Namespace: "apps", Spec: spec}
	if kind == esv1.ClusterSecretStoreKind {
		store = &esv1.ClusterSecretStore{Name: "webhook", Spec: spec}
	}
	ps := &esapi.PushSecret{
		Name: "publish", Namespace: "apps", Finalizers: []string{pushSecretFinalizer},
		Labels: map[string]string{"example.com/application": "payments"},
		Spec: esapi.PushSecretSpec{
			RefreshInterval: &metav1.Duration{Duration: time.Second},
			DeletionPolicy:  esapi.PushSecretDeletionPolicyDelete,
			UpdatePolicy:    esapi.PushSecretUpdatePolicyIfNotExists,
			SecretStoreRefs: []esapi.PushSecretStoreRef{{Name: "webhook", Kind: kind}},
			Selector:        esapi.PushSecretSelector{Secret: &esapi.PushSecretSecret{Name: "source"}},
			Data: []esapi.PushSecretData{{
				Match: esapi.PushSecretMatch{
					SecretKey: "password", RemoteRef: esapi.PushSecretRemoteRef{RemoteKey: "key"},
				},
			}},
		},
	}
	var source client.Object = &corev1.Secret{
		Name: "source", Namespace: "apps",
		Labels: map[string]string{"example.com/application": "not-the-caller"},
		Data:   map[string][]byte{"password": []byte("value")},
	}
	if generator {
		source = &genv1alpha1.Webhook{
			Name: "generator", Namespace: "apps",
			Spec: genv1alpha1.WebhookSpec{
				URL: server.URL + `/generate?caller={{ .caller.name }}`, Headers: headers,
			},
		}
		ps.Spec.Selector = esapi.PushSecretSelector{GeneratorRef: &esv1.GeneratorRef{
			APIVersion: genv1alpha1.SchemeGroupVersion.String(), Kind: "Webhook", Name: "generator",
		}}
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(ps).WithObjects(store, ps, source).Build()
	reconciler := &Reconciler{
		Client: kube, Scheme: scheme, Log: logr.Discard(), recorder: record.NewFakeRecorder(10),
		ClusterSecretStoreEnabled: true,
	}
	ctx := context.Background()
	req := ctrl.Request{Name: ps.Name, Namespace: ps.Namespace}
	_, err := reconciler.Reconcile(ctx, req)
	require.NoError(t, err)
	synced := &esapi.PushSecret{}
	require.NoError(t, kube.Get(ctx, req.NamespacedName, synced))
	condition := GetPushSecretCondition(synced.Status.Conditions, esapi.PushSecretReady)
	require.NotNil(t, condition)
	require.Equal(t, corev1.ConditionTrue, condition.Status)

	require.NoError(t, kube.Delete(ctx, synced))
	_, err = reconciler.Reconcile(ctx, req)
	require.NoError(t, err)
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, 1, requests["GET /push"])
	require.Equal(t, 1, requests["POST /push"])
	require.Equal(t, 1, requests["DELETE /push"])
	require.Equal(t, map[bool]int{false: 0, true: 1}[generator], requests["GET /generate"])
}
