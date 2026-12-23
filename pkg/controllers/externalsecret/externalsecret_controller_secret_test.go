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
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	genv1alpha1 "github.com/external-secrets/external-secrets/apis/generators/v1alpha1"
	"github.com/external-secrets/external-secrets/runtime/template/v2/render"
)

// countingRenderer counts the sessions that did something, and their calls.
type countingRenderer struct {
	render.Renderer
	used, calls, closed int
}

func (c *countingRenderer) Open(ctx context.Context) render.Session {
	return &countingSession{Session: c.Renderer.Open(ctx), renderer: c}
}

type countingSession struct {
	render.Session
	renderer *countingRenderer
	called   bool
}

func (s *countingSession) call() {
	if !s.called {
		s.called = true
		s.renderer.used++
	}
	s.renderer.calls++
}

func (s *countingSession) RewriteKeys(keys []string, rewrites []render.KeyRewrite) (render.RewrittenKeys, error) {
	s.call()
	return s.Session.RewriteKeys(keys, rewrites)
}

func (s *countingSession) MergeSecretMap(secretMap map[string][]byte, merge render.MergeRewrite) (render.MergedSecretMap, error) {
	s.call()
	return s.Session.MergeSecretMap(secretMap, merge)
}

func (s *countingSession) Close() {
	s.renderer.closed++
	s.Session.Close()
}

// TestProviderDataIsFetchedBeforeAnyRewrite checks that every dataFrom entry is fetched before
// the keys of any entry are rewritten, and that one session rewrites them all.
func TestProviderDataIsFetchedBeforeAnyRewrite(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, genv1alpha1.AddToScheme(scheme))
	generator := func(name string, data map[string]string) *genv1alpha1.Fake {
		gen := &genv1alpha1.Fake{Spec: genv1alpha1.FakeSpec{Data: data}}
		gen.SetName(name)
		gen.SetNamespace("team-a")
		return gen
	}
	kube := fakeclient.NewClientBuilder().WithScheme(scheme).WithObjects(
		generator("first", map[string]string{"db-user": "admin", "db-json": `{"host":"db"}`}),
		generator("second", map[string]string{"api-token": "t0ken"}),
	).Build()
	from := func(name string, rewrites ...esv1.ExternalSecretRewrite) esv1.ExternalSecretDataFromRemoteRef {
		return esv1.ExternalSecretDataFromRemoteRef{
			SourceRef: &esv1.StoreGeneratorSourceRef{GeneratorRef: &esv1.GeneratorRef{
				APIVersion: genv1alpha1.SchemeGroupVersion.String(), Kind: "Fake", Name: name,
			}},
			Rewrite: rewrites,
		}
	}
	strip := func(prefix string) esv1.ExternalSecretRewrite {
		return esv1.ExternalSecretRewrite{Regexp: &esv1.ExternalSecretRewriteRegexp{Source: "^" + prefix, Target: ""}}
	}
	upper := esv1.ExternalSecretRewrite{Transform: &esv1.ExternalSecretRewriteTransform{Template: "{{ .value | upper }}"}}

	for name, tt := range map[string]struct {
		dataFrom  []esv1.ExternalSecretDataFromRemoteRef
		want      map[string][]byte
		wantErr   string
		wantUsed  int
		wantCalls int
	}{
		"one session rewrites every entry": {
			dataFrom:  []esv1.ExternalSecretDataFromRemoteRef{from("first", strip("db-"), upper), from("second", strip("api-"))},
			want:      map[string][]byte{"USER": []byte("admin"), "JSON": []byte(`{"host":"db"}`), "token": []byte("t0ken")},
			wantUsed:  1,
			wantCalls: 2,
		},
		"an object without rewrites calls no session": {
			dataFrom: []esv1.ExternalSecretDataFromRemoteRef{from("first"), from("second")},
			want:     map[string][]byte{"db-user": []byte("admin"), "db-json": []byte(`{"host":"db"}`), "api-token": []byte("t0ken")},
		},
		"a failing fetch comes before the first rewrite": {
			dataFrom: []esv1.ExternalSecretDataFromRemoteRef{from("first", strip("db-")), from("missing")},
			wantErr:  "spec.dataFrom[1].sourceRef.generatorRef",
		},
		"a failing rewrite names its entry and its operation": {
			dataFrom:  []esv1.ExternalSecretDataFromRemoteRef{from("first"), from("second", strip("api-"), strip("("))},
			wantErr:   "error processing spec.dataFrom[1].sourceRef.generatorRef, err: error applying rewrite to keys: failed rewrite operation[1]: regexp rewrite failed",
			wantUsed:  1,
			wantCalls: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			renderer := &countingRenderer{Renderer: testRenderer}
			r := &Reconciler{Renderer: renderer, Client: kube, Scheme: scheme, Log: logr.Discard()}
			es := &esv1.ExternalSecret{Spec: esv1.ExternalSecretSpec{DataFrom: tt.dataFrom}}
			es.SetNamespace("team-a")

			got, err := r.GetProviderSecretData(t.Context(), es)
			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.want, got)
			}
			assert.Equal(t, tt.wantUsed, renderer.used, "sessions that evaluated something")
			assert.Equal(t, tt.wantCalls, renderer.calls, "calls on a session")
			assert.LessOrEqual(t, renderer.closed, 1, "at most one session is opened and closed")
		})
	}
}
