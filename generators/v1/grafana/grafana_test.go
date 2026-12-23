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

package grafana

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	genv1alpha1 "github.com/external-secrets/external-secrets/apis/generators/v1alpha1"
)

const (
	testNamespace = "default"
	testSecret    = "grafana-admin"
)

func newKube(data map[string][]byte) client.Client {
	return clientfake.NewClientBuilder().WithObjects(&corev1.Secret{
		Name:      testSecret,
		Namespace: testNamespace,
		Data:      data,
	}).Build()
}

func TestResolveURL(t *testing.T) {
	kube := newKube(map[string][]byte{
		"url":    []byte("https://from-secret.example.com"),
		"url-nl": []byte("https://from-secret.example.com\n"),
		"blank":  []byte("   \n"),
	})

	tests := []struct {
		name    string
		gen     *genv1alpha1.Grafana
		want    string
		wantErr string
	}{
		{
			name: "literal url",
			gen:  &genv1alpha1.Grafana{Spec: genv1alpha1.GrafanaSpec{URL: "https://grafana.example.com"}},
			want: "https://grafana.example.com",
		},
		{
			name: "literal url trims space",
			gen:  &genv1alpha1.Grafana{Spec: genv1alpha1.GrafanaSpec{URL: "  https://grafana.example.com\n"}},
			want: "https://grafana.example.com",
		},
		{
			name: "urlFrom",
			gen: &genv1alpha1.Grafana{Spec: genv1alpha1.GrafanaSpec{
				URLFrom: &genv1alpha1.SecretKeySelector{Name: testSecret, Key: "url"},
			}},
			want: "https://from-secret.example.com",
		},
		{
			name: "urlFrom trims trailing newline",
			gen: &genv1alpha1.Grafana{Spec: genv1alpha1.GrafanaSpec{
				URLFrom: &genv1alpha1.SecretKeySelector{Name: testSecret, Key: "url-nl"},
			}},
			want: "https://from-secret.example.com",
		},
		{
			name:    "neither url nor urlFrom",
			gen:     &genv1alpha1.Grafana{},
			wantErr: "exactly one of spec.url or spec.urlFrom must be set",
		},
		{
			name: "both url and urlFrom",
			gen: &genv1alpha1.Grafana{Spec: genv1alpha1.GrafanaSpec{
				URL:     "https://grafana.example.com",
				URLFrom: &genv1alpha1.SecretKeySelector{Name: testSecret, Key: "url"},
			}},
			wantErr: "exactly one of spec.url or spec.urlFrom must be set",
		},
		{
			name: "missing secret",
			gen: &genv1alpha1.Grafana{Spec: genv1alpha1.GrafanaSpec{
				URLFrom: &genv1alpha1.SecretKeySelector{Name: "missing", Key: "url"},
			}},
			wantErr: "cannot get Kubernetes secret",
		},
		{
			name: "missing key",
			gen: &genv1alpha1.Grafana{Spec: genv1alpha1.GrafanaSpec{
				URLFrom: &genv1alpha1.SecretKeySelector{Name: testSecret, Key: "nope"},
			}},
			wantErr: "cannot find secret data for key",
		},
		{
			name: "empty secret value",
			gen: &genv1alpha1.Grafana{Spec: genv1alpha1.GrafanaSpec{
				URLFrom: &genv1alpha1.SecretKeySelector{Name: testSecret, Key: "blank"},
			}},
			wantErr: "is empty",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveURL(context.Background(), tt.gen, kube, testNamespace)
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got nil", tt.wantErr)
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error %q does not contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// fakeGrafana serves the endpoints used by the generator and records token deletions.
func fakeGrafana(t *testing.T) (string, *[]string) {
	t.Helper()
	deleted := &[]string{}
	mux := http.NewServeMux()
	respond := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		}
	}
	mux.HandleFunc("GET /api/serviceaccounts/search", respond(`{"serviceAccounts":[{"id":1,"name":"sa","login":"sa-1-sa"}]}`))
	mux.HandleFunc("POST /api/serviceaccounts/1/tokens", respond(`{"id":7,"name":"t","key":"glsa-new"}`))
	mux.HandleFunc("DELETE /api/serviceaccounts/1/tokens/7", func(w http.ResponseWriter, r *http.Request) {
		*deleted = append(*deleted, r.URL.Path)
		respond(`{"message":"deleted"}`)(w, r)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL, deleted
}

func TestCleanupAfterURLSecretChange(t *testing.T) {
	tests := []struct {
		name        string
		legacyState bool
		wantOld     int
		wantNew     int
	}{
		{name: "uses the instance the token was created on", wantOld: 1},
		{name: "state without url falls back to the secret", legacyState: true, wantNew: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			oldURL, oldDeleted := fakeGrafana(t)
			newURL, newDeleted := fakeGrafana(t)
			spec := &apiextensions.JSON{Raw: []byte(`{"spec":{"urlFrom":{"name":"grafana-admin","key":"url"},` +
				`"auth":{"token":{"name":"grafana-admin","key":"token"}},"serviceAccount":{"name":"sa","role":"Viewer"}}}`)}

			gen := NewGenerator()
			data, state, err := gen.Generate(ctx, spec, newKube(map[string][]byte{"url": []byte(oldURL), "token": []byte("t")}), testNamespace)
			if err != nil {
				t.Fatalf("Generate: %v", err)
			}
			if got := string(data["token"]); got != "glsa-new" {
				t.Fatalf("got token %q", got)
			}
			if tt.legacyState {
				state = &apiextensions.JSON{Raw: []byte(`{"serviceAccount":{"id":1,"login":"sa-1-sa","tokenID":7}}`)}
			}

			if err := gen.Cleanup(ctx, spec, state, newKube(map[string][]byte{"url": []byte(newURL), "token": []byte("t")}), testNamespace); err != nil {
				t.Fatalf("Cleanup: %v", err)
			}
			if len(*oldDeleted) != tt.wantOld || len(*newDeleted) != tt.wantNew {
				t.Fatalf("deletions: old instance %d (want %d), new instance %d (want %d)", len(*oldDeleted), tt.wantOld, len(*newDeleted), tt.wantNew)
			}
		})
	}
}

func TestLiteralURLNotStoredInState(t *testing.T) {
	grafanaURL, _ := fakeGrafana(t)
	spec := &apiextensions.JSON{Raw: []byte(`{"spec":{"url":"` + grafanaURL + `",` +
		`"auth":{"token":{"name":"grafana-admin","key":"token"}},"serviceAccount":{"name":"sa","role":"Viewer"}}}`)}
	_, state, err := NewGenerator().Generate(context.Background(), spec, newKube(map[string][]byte{"token": []byte("t")}), testNamespace)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if strings.Contains(string(state.Raw), grafanaURL) {
		t.Fatalf("unexpected url in state: %s", state.Raw)
	}
}
