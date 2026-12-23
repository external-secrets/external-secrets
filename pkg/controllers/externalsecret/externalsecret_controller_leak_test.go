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
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/external-secrets/external-secrets/runtime/template/v2/render"
)

// leakCanary stands for a secret value. It is one word, so that Go's template parser quotes
// all of it when a template names it.
const leakCanary = "CANARYs3cr3t"

// canaryRenderer is a renderer that breaks its contract: its errors quote a secret.
type canaryRenderer struct{}

func (canaryRenderer) Open(context.Context) render.Session { return canarySession{} }

type canarySession struct{ render.Session }

func (canarySession) RewriteKeys([]string, []render.KeyRewrite) (render.RewrittenKeys, error) {
	return nil, errors.New("rewrite of " + leakCanary)
}

func (canarySession) RenderSecret(map[string][]byte, []render.Template) (render.TemplatedData, render.TemplatedLabels, render.TemplatedAnnotations, error) {
	return nil, nil, nil, errors.New("render of " + leakCanary)
}

func (canarySession) RenderManifest(map[string][]byte, []render.Template) (render.TemplatedManifest, error) {
	return nil, errors.New("render of " + leakCanary)
}

func (canarySession) Close() {}

// TestReconcilePublishesNoSecretWhenItFails puts a secret value where a failure could carry it
// along: in the provider data, in a key that a template generates, in a template from a
// ConfigMap or a Secret, in the argument of a function, in what the API server answers and in
// the error of a renderer. The value must reach no Event, no condition, no log and no error
// that Reconcile returns.
func TestReconcilePublishesNoSecretWhenItFails(t *testing.T) {
	_ = esv1.AddToScheme(scheme.Scheme)
	fakeProvider.Reset()
	defer fakeProvider.Reset()
	fakeProvider.WithGetSecret([]byte(leakCanary), nil)

	literal := func(text string, target string) *esv1.ExternalSecretTemplate {
		return &esv1.ExternalSecretTemplate{TemplateFrom: []esv1.TemplateFrom{{Literal: &text, Target: target}}}
	}
	fromConfigMap := &esv1.ExternalSecretTemplate{TemplateFrom: []esv1.TemplateFrom{{
		ConfigMap: &esv1.TemplateRef{Name: "templates", Items: []esv1.TemplateRefItem{{Key: "broken"}}},
	}}}
	fromSecret := &esv1.ExternalSecretTemplate{TemplateFrom: []esv1.TemplateFrom{{
		Secret: &esv1.TemplateRef{Name: "templates", Items: []esv1.TemplateRefItem{{Key: "broken"}}},
	}}}
	rejected := apierrors.NewInvalid(schema.GroupKind{Kind: "Secret"}, deletionTargetName, field.ErrorList{
		field.Invalid(field.NewPath("data"), leakCanary, "rejected: "+leakCanary),
	})
	manifest := &esv1.ManifestReference{APIVersion: "v1", Kind: "ConfigMap"}

	for _, tt := range []struct {
		name     string
		template *esv1.ExternalSecretTemplate
		manifest *esv1.ManifestReference
		renderer render.Renderer
		rewrite  bool
		reject   bool
		want     string // what ESO says instead
	}{
		{
			// Go quotes the text that it cannot read as a date.
			name:     "a function fails and quotes its argument, the provider data",
			template: &esv1.ExternalSecretTemplate{Data: map[string]string{"out": `{{ mustToDate "2006-01-02" .key }}`}},
			want:     `template execution failed at spec.target.template.data["out"]`,
		},
		{
			name:     "a template generates a key from the provider data, then no YAML",
			template: literal("{{ .key }}: [", ""),
			want:     "the rendered output is not the YAML that its target needs at spec.target.template.templateFrom[0].literal",
		},
		{
			name:     "a Manifest template does the same",
			template: literal("{{ .key }}: [", "spec"),
			manifest: manifest,
			want:     "the rendered output is not the YAML that its target needs at spec.target.template.templateFrom[0].literal",
		},
		{
			name:     "a template from a ConfigMap does not parse",
			template: fromConfigMap,
			want:     `template parsing failed at spec.target.template.templateFrom[0].configMap.items[0]`,
		},
		{
			name:     "a template from a Secret does not parse",
			template: fromSecret,
			want:     `template parsing failed at spec.target.template.templateFrom[0].secret.items[0]`,
		},
		{
			name:   "the API server rejects the Secret and quotes its data",
			reject: true,
			want:   "Kubernetes object validation failed",
		},
		{
			name:     "the API server rejects the Manifest target and quotes its data",
			manifest: manifest,
			reject:   true,
			want:     "Kubernetes object validation failed",
		},
		{
			name:     "a renderer returns the secret in the error of a render",
			template: &esv1.ExternalSecretTemplate{Data: map[string]string{"out": "{{ .key }}"}},
			renderer: canaryRenderer{},
			want:     "templating failed",
		},
		{
			name:     "a renderer returns the secret in the error of a rewrite",
			renderer: canaryRenderer{},
			rewrite:  true,
			want:     "templating failed at spec.dataFrom[0].rewrite",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			es := deletionES(esv1.DeletionPolicyRetain, tt.manifest)
			es.Spec.Target.CreationPolicy = esv1.CreatePolicyOrphan
			es.Spec.Target.Template = tt.template
			if tt.rewrite {
				es.Spec.Data = nil
				es.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{{
					Extract: &esv1.ExternalSecretDataRemoteRef{Key: "remote-key"},
					Rewrite: []esv1.ExternalSecretRewrite{{Regexp: &esv1.ExternalSecretRewriteRegexp{Source: "a", Target: "b"}}},
				}}
				fakeProvider.WithGetSecretMap(map[string][]byte{"key": []byte(leakCanary)}, nil)
			}

			broken := "{{ " + leakCanary + " }}"
			funcs := interceptor.Funcs{}
			if tt.reject {
				funcs.Create = func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error { return rejected }
			}
			fakeClient := fakeclient.NewClientBuilder().WithScheme(scheme.Scheme).
				WithObjects(es, deletionStore(),
					&v1.ConfigMap{Name: "templates", Namespace: deletionNamespace, Data: map[string]string{"broken": broken}},
					&v1.Secret{Name: "templates", Namespace: deletionNamespace, Data: map[string][]byte{"broken": []byte(broken)}}).
				WithStatusSubresource(&esv1.ExternalSecret{}).WithInterceptorFuncs(funcs).Build()

			var logs strings.Builder
			recorder := record.NewFakeRecorder(100)
			r := &Reconciler{
				Renderer: testRenderer,
				Client:   fakeClient, SecretClient: fakeClient, Scheme: scheme.Scheme,
				Log:      funcr.New(func(prefix, args string) { logs.WriteString(prefix + args + "\n") }, funcr.Options{Verbosity: 10}),
				recorder: recorder, AllowGenericTargets: true, informerManager: noopInformerManager{},
				RequeueInterval: time.Hour,
			}
			if tt.renderer != nil {
				r.Renderer = tt.renderer
			}

			_, err := r.Reconcile(context.Background(), ctrl.Request{Name: es.Name, Namespace: es.Namespace})
			require.Error(t, err)

			synced := &esv1.ExternalSecret{}
			require.NoError(t, fakeClient.Get(context.Background(), client.ObjectKeyFromObject(es), synced))
			ready := esv1.GetExternalSecretCondition(synced.Status, esv1.ExternalSecretReady)
			require.NotNil(t, ready)
			assert.Contains(t, ready.Message, tt.want, "ESO says what failed in its own words")

			published := map[string]string{"condition": ready.Message, "log": logs.String()}
			close(recorder.Events)
			for event := range recorder.Events {
				published["events"] += event + "\n"
			}
			// A logger or a caller may print an error with any verb, and every error it wraps.
			for cause := err; cause != nil; cause = errors.Unwrap(cause) {
				published["returned error"] += fmt.Sprintf("%v\n%+v\n%#v\n", cause, cause, cause)
			}
			assert.Contains(t, published["events"], tt.want)
			for where, text := range published {
				assert.NotContains(t, text, leakCanary, where)
			}
			assert.NoError(t, errors.Unwrap(err), "the error that Reconcile returns has no cause")
		})
	}
}
