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

package webhook

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esapi "github.com/external-secrets/external-secrets/apis/externalsecrets/v1alpha1"
	esmeta "github.com/external-secrets/external-secrets/apis/meta/v1"
	"github.com/external-secrets/external-secrets/runtime/esutils"
)

func TestGetTemplateDataCaller(t *testing.T) {
	tests := []struct {
		name     string
		resource metav1.Object
		kind     string
		template string
		want     string
		wantErr  bool
	}{
		{
			name: "resource metadata",
			kind: esv1.ExtSecretKind,
			resource: &esv1.ExternalSecret{
				Name: "payments", Namespace: "apps",
				Labels: map[string]string{"example.com/application": "payments"},
			},
			template: `{{ .caller.kind }}/{{ .caller.name }}/{{ .caller.namespace }}/{{ index .caller.labels "example.com/application" }}`,
			want:     "ExternalSecret/payments/apps/payments",
		},
		{
			name: "push caller metadata",
			kind: esapi.PushSecretKind,
			resource: &esapi.PushSecret{
				Name: "payments", Namespace: "apps",
				Labels: map[string]string{"example.com/application": "payments"},
			},
			template: `{{ .caller.kind }}/{{ .caller.name }}/{{ .caller.namespace }}/{{ index .caller.labels "example.com/application" }}`,
			want:     "PushSecret/payments/apps/payments",
		},
		{
			name: "missing labels",
			kind: esv1.ExtSecretKind,
			resource: &esv1.ExternalSecret{
				Name: "payments", Namespace: "apps",
			},
			template: `{{ index .caller.labels "missing" }}`,
		},
		{
			name:     "missing resource fails on field access",
			template: `{{ .caller.name }}`,
			wantErr:  true,
		},
		{
			name:     "missing resource can be guarded",
			template: `{{ with .caller }}{{ .name }}{{ else }}none{{ end }}`,
			want:     "none",
		},
		{
			name: "annotations are not exposed",
			kind: esv1.ExtSecretKind,
			resource: &esv1.ExternalSecret{
				Annotations: map[string]string{"internal": "not-exposed"},
			},
			template: `{{ index .caller "annotations" | default "absent" }}`,
			want:     "absent",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			if tt.resource != nil {
				ctx = esutils.WithCallerMetadata(ctx, tt.resource, tt.kind)
			}
			webhook := &Webhook{}
			data, err := webhook.GetTemplateData(ctx, nil, nil, false)
			if err != nil {
				t.Fatal(err)
			}
			got, err := ExecuteTemplateString(tt.template, data)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected metadata field access to fail without a requesting resource")
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("template result = %q, error = %v, want %q", got, err, tt.want)
			}
		})
	}
}

func TestWebhookCallerMetadataConcurrentRequests(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		wantKind := "ExternalSecret"
		if r.URL.Query().Get("operation") == "push" {
			wantKind = "PushSecret"
		}
		if r.Header.Get("X-Kind") != wantKind ||
			r.URL.Query().Get("kind") != r.Header.Get("X-Kind") ||
			r.URL.Query().Get("name") != r.Header.Get("X-Name") ||
			r.URL.Query().Get("application") != r.Header.Get("X-Application") ||
			r.Header.Get("X-Namespace") != "apps" ||
			string(body) != r.Header.Get("X-Kind")+"/"+r.Header.Get("X-Application") {
			t.Errorf("inconsistent request context: query=%v headers=%v body=%q", r.URL.Query(), r.Header, body)
		}
		_, _ = w.Write([]byte(r.Header.Get("X-Kind") + "/" + r.Header.Get("X-Name") + "/" + r.Header.Get("X-Application")))
	}))
	defer server.Close()

	webhook := &Webhook{HTTP: server.Client(), Namespace: "apps"}
	provider := &Spec{
		URL:    server.URL + `?operation={{ if .remoteRef.remoteKey }}push{{ else }}read{{ end }}&kind={{ .caller.kind }}&name={{ .caller.name }}&application={{ index .caller.labels "example.com/application" }}`,
		Method: http.MethodPost,
		Headers: map[string]string{
			"X-Kind":        `{{ .caller.kind }}`,
			"X-Name":        `{{ .caller.name }}`,
			"X-Namespace":   `{{ .caller.namespace }}`,
			"X-Application": `{{ index .caller.labels "example.com/application" }}`,
		},
		Body: `{{ .caller.kind }}/{{ index .caller.labels "example.com/application" }}`,
	}
	// Parallel pairs share a client, name, namespace and labels, but differ in kind.
	t.Run("requests", func(t *testing.T) {
		for i := range 10 {
			name := fmt.Sprintf("resource-%d", i)
			application := fmt.Sprintf("application %d&other=value", i)
			tests := []struct {
				kind   string
				caller metav1.Object
			}{
				{
					kind: esv1.ExtSecretKind,
					caller: &esv1.ExternalSecret{
						Name: name, Namespace: "apps",
						Labels: map[string]string{"example.com/application": application},
					},
				},
				{
					kind: esapi.PushSecretKind,
					caller: &esapi.PushSecret{
						Name: name, Namespace: "apps",
						Labels: map[string]string{"example.com/application": application},
					},
				},
			}
			for _, tt := range tests {
				t.Run(tt.kind+"/"+name, func(t *testing.T) {
					t.Parallel()
					testWebhookCallerMetadataRequest(t, webhook, provider, tt.caller, tt.kind)
				})
			}
		}
	})
}

func testWebhookCallerMetadataRequest(t *testing.T, webhook *Webhook, provider *Spec, caller metav1.Object, kind string) {
	t.Helper()

	ctx := esutils.WithCallerMetadata(context.Background(), caller, kind)
	application := caller.GetLabels()["example.com/application"]
	if kind == esapi.PushSecretKind {
		err := webhook.PushWebhookData(ctx, provider, []byte(application), &esapi.PushSecretData{
			Match: esapi.PushSecretMatch{RemoteRef: esapi.PushSecretRemoteRef{RemoteKey: "key"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := webhook.GetWebhookData(ctx, provider, &esv1.ExternalSecretDataRemoteRef{Key: "key"})
	want := kind + "/" + caller.GetName() + "/" + application
	if err != nil || string(got) != want {
		t.Fatalf("response = %q, error = %v, want %q", got, err, want)
	}
}

func TestWebhookCallerMetadataIsOptIn(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		wantBody := ""
		if r.Method == http.MethodPost {
			wantBody = "value"
		}
		if r.URL.RawQuery != "key=key" || string(body) != wantBody {
			t.Errorf("unexpected request URL/body: %s %q", r.URL, body)
		}
		for key, values := range r.Header {
			if strings.Contains(strings.Join(values, " "), "private-context") || strings.HasPrefix(key, "X-") {
				t.Errorf("metadata forwarded without a template: %s=%v", key, values)
			}
		}
		_, _ = w.Write([]byte("value"))
	}))
	defer server.Close()
	webhook := &Webhook{HTTP: server.Client()}
	ctx := esutils.WithCallerMetadata(context.Background(), &esv1.ExternalSecret{
		Name: "private-context", Labels: map[string]string{"application": "private-context"},
	}, esv1.ExtSecretKind)
	got, err := webhook.GetWebhookData(ctx, &Spec{URL: server.URL + "?key={{ .remoteRef.key }}"}, &esv1.ExternalSecretDataRemoteRef{Key: "key"})
	if err != nil || string(got) != "value" {
		t.Fatalf("response = %q, error = %v, want value", got, err)
	}
	ctx = esutils.WithCallerMetadata(context.Background(), &esapi.PushSecret{
		Name: "private-context", Labels: map[string]string{"application": "private-context"},
	}, esapi.PushSecretKind)
	err = webhook.PushWebhookData(ctx, &Spec{URL: server.URL + "?key={{ .remoteRef.remoteKey }}"}, []byte("value"), &esapi.PushSecretData{
		Match: esapi.PushSecretMatch{RemoteRef: esapi.PushSecretRemoteRef{RemoteKey: "key"}},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestGetTemplateDataPreservesCallerAlias(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	credentials := &corev1.Secret{
		Name: "credentials", Namespace: "apps",
		Data: map[string][]byte{"name": []byte("legacy-value")},
	}
	webhook := &Webhook{
		Kube:      fake.NewClientBuilder().WithScheme(scheme).WithObjects(credentials).Build(),
		Namespace: "apps",
	}
	ctx := esutils.WithCallerMetadata(context.Background(), &esv1.ExternalSecret{
		Name: "requester",
	}, esv1.ExtSecretKind)
	data, err := webhook.GetTemplateData(ctx, nil, []Secret{{
		Name: "caller", SecretRef: esmeta.SecretKeySelector{Name: "credentials"},
	}}, false)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ExecuteTemplateString(`{{ .caller.name }}`, data)
	if err != nil || got != "legacy-value" {
		t.Fatalf("template result = %q, error = %v, want legacy-value", got, err)
	}
}
