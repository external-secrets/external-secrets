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
	"fmt"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	genv1alpha1 "github.com/external-secrets/external-secrets/apis/generators/v1alpha1"
	ctrlutil "github.com/external-secrets/external-secrets/pkg/controllers/util"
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

func (s *countingSession) RenderSecret(data map[string][]byte, templates []render.Template) (render.TemplatedData, render.TemplatedLabels, render.TemplatedAnnotations, error) {
	s.call()
	return s.Session.RenderSecret(data, templates)
}

func (s *countingSession) RenderManifest(data map[string][]byte, templates []render.Template) (render.TemplatedManifest, error) {
	s.call()
	return s.Session.RenderManifest(data, templates)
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

			got, err := r.evaluate(t.Context(), es, nil)
			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.want, got.providerData)
			}
			assert.Equal(t, tt.wantUsed, renderer.used, "sessions that evaluated something")
			assert.Equal(t, tt.wantCalls, renderer.calls, "calls on a session")
			assert.LessOrEqual(t, renderer.closed, 1, "at most one session is opened and closed")
		})
	}
}

// TestTemplatesRenderInTheSessionOfTheRewrites checks what one reconcile of a target
// evaluates: the rewrites and the templates in one session, and nothing that it does not need.
func TestTemplatesRenderInTheSessionOfTheRewrites(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, genv1alpha1.AddToScheme(scheme))
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	gen := &genv1alpha1.Fake{Spec: genv1alpha1.FakeSpec{Data: map[string]string{"db-user": "s3cr3t-admin"}}}
	gen.SetName("gen")
	gen.SetNamespace("team-a")
	kube := fakeclient.NewClientBuilder().WithScheme(scheme).WithObjects(gen).Build()

	generated := []esv1.ExternalSecretDataFromRemoteRef{{
		SourceRef: &esv1.StoreGeneratorSourceRef{GeneratorRef: &esv1.GeneratorRef{
			APIVersion: genv1alpha1.SchemeGroupVersion.String(), Kind: "Fake", Name: "gen",
		}},
		Rewrite: []esv1.ExternalSecretRewrite{{Regexp: &esv1.ExternalSecretRewriteRegexp{Source: "^db-", Target: ""}}},
	}}
	inline := func(text string) *esv1.ExternalSecretTemplate {
		return &esv1.ExternalSecretTemplate{
			EngineVersion: esv1.TemplateEngineV2,
			Data:          map[string]string{"k": text},
			Metadata:      esv1.ExternalSecretTemplateMetadata{Labels: map[string]string{"l": "{{ .user | len }}"}},
		}
	}
	fromMissingConfigMap := &esv1.ExternalSecretTemplate{
		EngineVersion: esv1.TemplateEngineV2,
		TemplateFrom:  []esv1.TemplateFrom{{ConfigMap: &esv1.TemplateRef{Name: "missing", Items: []esv1.TemplateRefItem{{Key: "k"}}}}},
	}

	for name, tt := range map[string]struct {
		dataFrom  []esv1.ExternalSecretDataFromRemoteRef
		target    esv1.ExternalSecretTarget
		exists    bool // the target Secret
		want      evaluated
		wantErr   string // what the controller may publish
		wantCalls int
	}{
		"one session evaluates the rewrites, then the templates": {
			dataFrom: generated,
			target:   esv1.ExternalSecretTarget{Template: inline("{{ .user | upper }}")},
			want: evaluated{
				providerData: map[string][]byte{"user": []byte("s3cr3t-admin")},
				data:         map[string][]byte{"k": []byte("S3CR3T-ADMIN")}, labels: map[string]string{"l": "12"}, annotations: map[string]string{},
			},
			wantCalls: 2,
		},
		"a Manifest target renders in the session of the rewrites too": {
			dataFrom: generated,
			target: esv1.ExternalSecretTarget{
				Manifest: &esv1.ManifestReference{APIVersion: "v1", Kind: "ConfigMap"}, Template: inline("{{ .user | upper }}"),
			},
			want: evaluated{
				providerData: map[string][]byte{"user": []byte("s3cr3t-admin")},
				manifest:     render.TemplatedManifest{{Target: "Data", Key: "k", Value: "S3CR3T-ADMIN"}},
			},
			wantCalls: 2,
		},
		"an object without template and without rewrite calls no session": {
			want: evaluated{providerData: map[string][]byte{}},
		},
		"a template that does not parse names its place in the spec and what the parser said": {
			dataFrom:  generated,
			target:    esv1.ExternalSecretTarget{Template: inline("{{ .user | nope }}")},
			wantErr:   `template parsing failed at spec.target.template.data["k"]: function "nope" not defined`,
			wantCalls: 2,
		},
		"a template that fails shows its place and nothing of what it read": {
			dataFrom:  generated,
			target:    esv1.ExternalSecretTarget{Template: inline("{{ .user | mustFromJson }}")},
			wantErr:   `template execution failed at spec.target.template.data["k"]`,
			wantCalls: 2,
		},
		"a source that cannot be read fails before the templates render": {
			dataFrom:  generated,
			target:    esv1.ExternalSecretTarget{Template: fromMissingConfigMap},
			wantErr:   "Kubernetes object not found at spec.target.template.templateFrom[0].configMap.items[0]",
			wantCalls: 1,
		},
		"without provider data, deletionPolicy Delete decides before any template": {
			target: esv1.ExternalSecretTarget{Template: fromMissingConfigMap, DeletionPolicy: esv1.DeletionPolicyDelete},
			want:   evaluated{providerData: map[string][]byte{}},
		},
		"without provider data, deletionPolicy Merge still renders": {
			target:  esv1.ExternalSecretTarget{Template: fromMissingConfigMap, DeletionPolicy: esv1.DeletionPolicyMerge},
			wantErr: "Kubernetes object not found at spec.target.template.templateFrom[0].configMap.items[0]",
		},
		"creationPolicy None writes nothing, so it renders nothing": {
			dataFrom:  generated,
			target:    esv1.ExternalSecretTarget{Template: inline("{{ nope }}"), CreationPolicy: esv1.CreatePolicyNone},
			want:      evaluated{providerData: map[string][]byte{"user": []byte("s3cr3t-admin")}},
			wantCalls: 1,
		},
		"creationPolicy Merge without a Secret to merge into renders nothing": {
			dataFrom:  generated,
			target:    esv1.ExternalSecretTarget{Template: inline("{{ nope }}"), CreationPolicy: esv1.CreatePolicyMerge},
			want:      evaluated{providerData: map[string][]byte{"user": []byte("s3cr3t-admin")}},
			wantCalls: 1,
		},
		"an immutable Secret that exists renders nothing": {
			dataFrom:  generated,
			target:    esv1.ExternalSecretTarget{Template: inline("{{ nope }}"), Immutable: true},
			exists:    true,
			want:      evaluated{providerData: map[string][]byte{"user": []byte("s3cr3t-admin")}},
			wantCalls: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			renderer := &countingRenderer{Renderer: testRenderer}
			r := &Reconciler{Renderer: renderer, Client: kube, Scheme: scheme, Log: logr.Discard()}
			es := &esv1.ExternalSecret{Spec: esv1.ExternalSecretSpec{DataFrom: tt.dataFrom, Target: tt.target}}
			es.SetNamespace("team-a")
			existing := &v1.Secret{}
			if tt.exists {
				existing.UID = "uid"
			}

			spec := r.secretTemplates(es, existing)
			if tt.target.Manifest != nil {
				spec = r.manifestTemplates(es)
			}
			got, err := r.evaluate(t.Context(), es, spec)
			if tt.wantErr != "" {
				require.ErrorIs(t, err, errTemplate)
				assert.Equal(t, tt.wantErr, ctrlutil.SafeMessage(err))
				for _, format := range []string{"%v", "%+v", "%#v"} {
					assert.NotContains(t, fmt.Sprintf(format, err), "s3cr3t", format)
				}
			} else {
				require.NoError(t, err)
				got.loaded = nil // not a result: it only names a failing template
				assert.Equal(t, &tt.want, got)
			}
			assert.Equal(t, tt.wantCalls, renderer.calls, "calls on a session")
			assert.LessOrEqual(t, renderer.used, 1, "one session evaluates everything")
			assert.Equal(t, 1, renderer.closed, "the session is closed when evaluate returns")
		})
	}
}
