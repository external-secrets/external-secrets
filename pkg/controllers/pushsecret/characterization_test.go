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
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/scheme"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esapi "github.com/external-secrets/external-secrets/apis/externalsecrets/v1alpha1"
	"github.com/external-secrets/external-secrets/pkg/controllers/templating"
	"github.com/external-secrets/external-secrets/runtime/template/v2/render"
)

// The characterization tests record what a PushSecret evaluates today: the template applied to
// a copy of the source Secret, then the key filter and the rewrites of each dataTo entry.
// The spec of a case is the YAML a user writes under spec.

func characterizationSource() *v1.Secret {
	return &v1.Secret{
		Name: "source", Namespace: "default", Labels: map[string]string{"source": "label"},
		Type: v1.SecretTypeOpaque,
		Data: map[string][]byte{
			"db-user": []byte("admin"),
			"db-pass": []byte("s3cr3t"),
			"tls.crt": []byte("certificate"),
		},
	}
}

func characterizationReconciler() *Reconciler {
	templates := &v1.ConfigMap{
		Name: "tpl", Namespace: "default",
		Data: map[string]string{"dsn": `{{ index . "db-user" }}:{{ index . "db-pass" }}`},
	}
	return &Reconciler{
		Renderer: testRenderer,
		Client:   fakeclient.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(templates).Build(),
		Log:      logr.Discard(),
	}
}

func characterizationPS(t *testing.T, spec string) *esapi.PushSecret {
	t.Helper()
	ps := &esapi.PushSecret{Name: "ps", Namespace: "default"}
	require.NoError(t, yaml.UnmarshalStrict([]byte(spec), &ps.Spec))
	return ps
}

func TestCharacterizePushSecretTemplate(t *testing.T) {
	tests := []struct {
		name    string
		spec    string // YAML of spec
		want    string // JSON of the templated copy: type, data (as text), labels and annotations
		wantErr bool
	}{
		{
			name: "no template leaves the source Secret as it is",
			spec: `{}`,
			want: `{"type":"Opaque","data":{"db-user":"admin","db-pass":"s3cr3t","tls.crt":"certificate"},"labels":{"source":"label"},"annotations":null}`,
		},
		{
			name: "a template adds keys to the source data and sets the type and the metadata",
			spec: `
template:
  type: example.io/dsn
  metadata:
    labels:
      user: '{{ index . "db-user" }}'
    annotations:
      static: annotation
  data:
    dsn: 'postgres://{{ index . "db-user" }}:{{ index . "db-pass" }}@db'
    db-user: 'templated-{{ index . "db-user" }}'
`,
			want: `{"type":"example.io/dsn","data":{"dsn":"postgres://admin:s3cr3t@db","db-user":"templated-admin","db-pass":"s3cr3t","tls.crt":"certificate"},
				"labels":{"source":"label","user":"admin"},"annotations":{"static":"annotation"}}`,
		},
		{
			name: "a template without a type clears the type",
			spec: `
template:
  templateFrom:
    - target: Data
      configMap:
        name: tpl
        items:
          - key: dsn
            templateAs: Values
    - target: Annotations
      literal: 'pushed-by: {{ index . "db-user" }}'
`,
			want: `{"type":"","data":{"dsn":"admin:s3cr3t","db-user":"admin","db-pass":"s3cr3t","tls.crt":"certificate"},
				"labels":{"source":"label"},"annotations":{"pushed-by":"admin"}}`,
		},
		{name: "a missing key fails", spec: "template:\n  data:\n    key: '{{ .missing }}'\n", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			payload, err := characterizationPayload(t, characterizationReconciler(), characterizationPS(t, tt.spec), nil)
			if tt.wantErr {
				require.ErrorIs(t, err, errTemplate)
				return
			}
			require.NoError(t, err)

			secret := payload.Secret()
			data := map[string]string{}
			for k, v := range secret.Data {
				data[k] = string(v)
			}
			got, err := json.Marshal(map[string]any{"type": secret.Type, "data": data, "labels": secret.Labels, "annotations": secret.Annotations})
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, string(got))
		})
	}
}

// characterizationPayload runs what a reconcile runs for one source Secret: Load, then pushPayload.
func characterizationPayload(t *testing.T, r *Reconciler, ps *esapi.PushSecret, stores map[esapi.PushSecretStoreRef]esv1.GenericStore) (*PushPayload, error) {
	t.Helper()
	loaded, err := templating.Load(t.Context(), templating.KubeReader{Client: r.Client},
		templating.Spec{Template: ps.Spec.Template, Namespace: ps.Namespace, Path: "spec.template"})
	require.NoError(t, err)
	return r.pushPayload(t.Context(), ps, characterizationSource(), loaded, stores)
}

// countingRenderer counts the sessions that it opens and the calls that they receive.
type countingRenderer struct {
	render.Renderer
	opened, calls int
}

func (c *countingRenderer) Open(ctx context.Context) render.Session {
	c.opened++
	return &countingSession{Session: c.Renderer.Open(ctx), renderer: c}
}

type countingSession struct {
	render.Session
	renderer *countingRenderer
}

func (s *countingSession) RenderSecret(data map[string][]byte, templates []render.Template) (render.TemplatedData, render.TemplatedLabels, render.TemplatedAnnotations, error) {
	s.renderer.calls++
	return s.Session.RenderSecret(data, templates)
}

func (s *countingSession) FilterKeys(keys []string, regexp string) (render.FilteredKeys, error) {
	s.renderer.calls++
	return s.Session.FilterKeys(keys, regexp)
}

func (s *countingSession) RewriteKeys(keys []string, rewrites []render.KeyRewrite) (render.RewrittenKeys, error) {
	s.renderer.calls++
	return s.Session.RewriteKeys(keys, rewrites)
}

// TestPushPayloadEvaluatesEveryStoreInOneSession checks that one source Secret takes one
// session for its templates and for the key filters and rewrites of every store, and that a
// failure for any store leaves nothing to push to the others.
func TestPushPayloadEvaluatesEveryStoreInOneSession(t *testing.T) {
	store := func(name string) (esapi.PushSecretStoreRef, esv1.GenericStore) {
		return esapi.PushSecretStoreRef{Name: name, Kind: esv1.SecretStoreKind}, &esv1.SecretStore{Name: name, Namespace: "default"}
	}
	stores := map[esapi.PushSecretStoreRef]esv1.GenericStore{}
	for _, name := range []string{"vault", "aws"} {
		ref, s := store(name)
		stores[ref] = s
	}
	const template = "template:\n  data:\n    db-dsn: '{{ index . \"db-user\" }}@db'\n"

	for name, tt := range map[string]struct {
		spec      string
		want      map[string][]string // per store: "source key -> remote key"
		wantErr   string
		wantCalls int
	}{
		"templates, filters and rewrites of two stores": {
			spec: template + `
dataTo:
  - storeRef: {name: vault}
    match: {regexp: "^db-"}
    rewrite:
      - regexp: {source: "^db-", target: "app/"}
  - storeRef: {name: aws}
    match: {regexp: "^tls"}
`,
			want: map[string][]string{
				"vault": {"db-dsn -> app/dsn", "db-pass -> app/pass", "db-user -> app/user"},
				"aws":   {"tls.crt -> tls.crt"},
			},
			wantCalls: 4, // one render, two filters, one rewrite
		},
		"a spec without template, filter and rewrite calls no session": {
			spec: `data: [{match: {secretKey: db-user, remoteRef: {remoteKey: user}}}]`,
			want: map[string][]string{"vault": {"db-user -> user"}, "aws": {"db-user -> user"}},
		},
		"a key filter that fails for one store leaves nothing to push": {
			spec:    "dataTo:\n  - storeRef: {name: vault}\n  - storeRef: {name: aws}\n    match: {regexp: \"(\"}\n",
			wantErr: "failed to expand dataTo: dataTo[0]: match failed",
		},
	} {
		t.Run(name, func(t *testing.T) {
			renderer := &countingRenderer{Renderer: testRenderer}
			r := characterizationReconciler()
			r.Renderer = renderer

			payload, err := characterizationPayload(t, r, characterizationPS(t, tt.spec), stores)
			assert.Equal(t, 1, renderer.opened, "one session per source Secret")
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				assert.Nil(t, payload)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantCalls, renderer.calls)

			got := map[string][]string{}
			for _, store := range payload.Stores() {
				for _, entry := range store.Entries {
					got[store.Name] = append(got[store.Name], fmt.Sprintf("%s -> %s", entry.GetSecretKey(), entry.GetRemoteKey()))
				}
			}
			assert.Equal(t, tt.want, got)

			// The payload hands out copies: a writer or a provider cannot change what the next store receives.
			payload.Secret().Data["db-user"][0] = 'X'
			payload.PushSecret().Spec.UpdatePolicy = "changed"
			assert.Equal(t, "admin", string(payload.Secret().Data["db-user"]))
			assert.Empty(t, payload.PushSecret().Spec.UpdatePolicy)
		})
	}
}

// talkativeRenderer breaks the contract of a renderer: the errors of its sessions hold text.
type talkativeRenderer struct{}

func (talkativeRenderer) Open(context.Context) render.Session { return talkativeSession{} }

type talkativeSession struct{ render.Session }

func (talkativeSession) RenderSecret(map[string][]byte, []render.Template) (render.TemplatedData, render.TemplatedLabels, render.TemplatedAnnotations, error) {
	return nil, nil, nil, errors.New("render of s3cr3t")
}

func (talkativeSession) FilterKeys([]string, string) (render.FilteredKeys, error) {
	return nil, errors.New("filter of s3cr3t")
}

func (talkativeSession) RewriteKeys([]string, []render.KeyRewrite) (render.RewrittenKeys, error) {
	return nil, errors.New("rewrite of s3cr3t")
}

func (talkativeSession) Close() {}

// TestPushPayloadErrorsShowNoSecret checks that the value of db-pass, s3cr3t, is in no error
// of pushPayload: not when a function quotes it, and not when a renderer returns it.
func TestPushPayloadErrorsShowNoSecret(t *testing.T) {
	stores := map[esapi.PushSecretStoreRef]esv1.GenericStore{
		{Name: "vault", Kind: esv1.SecretStoreKind}: &esv1.SecretStore{Name: "vault", Namespace: "default"},
	}
	const template = "template:\n  data:\n    out: '{{ index . \"db-user\" }}'\n"

	for name, tt := range map[string]struct {
		renderer render.Renderer
		spec     string
		want     string
	}{
		"a function quotes the data of the source Secret": {
			renderer: testRenderer,
			spec:     "template:\n  data:\n    out: '{{ mustToDate \"2006-01-02\" (index . \"db-pass\") }}'\n",
			want:     `could not render template: template execution failed at spec.template.data["out"]`,
		},
		"a renderer returns it from a render": {
			renderer: talkativeRenderer{},
			spec:     template,
			want:     "could not render template: templating failed",
		},
		"a renderer returns it from a key filter": {
			renderer: talkativeRenderer{},
			spec:     "dataTo:\n  - storeRef: {name: vault}\n    match: {regexp: \"^db-\"}\n",
			want:     "failed to expand dataTo: dataTo[0]: match failed: templating failed",
		},
		"a renderer returns it from a rewrite": {
			renderer: talkativeRenderer{},
			spec:     "dataTo:\n  - storeRef: {name: vault}\n    rewrite:\n      - regexp: {source: \"^db-\", target: \"app/\"}\n",
			want:     "failed to expand dataTo: dataTo[0]: rewrite failed: templating failed",
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := characterizationReconciler()
			r.Renderer = tt.renderer

			_, err := characterizationPayload(t, r, characterizationPS(t, tt.spec), stores)
			require.EqualError(t, err, tt.want)
			// A logger may print an error with any verb, and every error it wraps.
			for cause := err; cause != nil; cause = errors.Unwrap(cause) {
				assert.NotContains(t, fmt.Sprintf("%v %+v %#v", cause, cause, cause), "s3cr3t")
			}
		})
	}
}

func TestCharacterizePushSecretDataTo(t *testing.T) {
	tests := []struct {
		name    string
		dataTo  string   // YAML of spec.dataTo
		want    []string // "source key -> remote key", in push order
		bundle  string   // JSON of the keys bundled under each remote key, as text
		wantErr bool
	}{
		{
			name:   "no match pushes every key under its own name, sorted",
			dataTo: `[{storeRef: {name: vault}}]`,
			want:   []string{"db-pass -> db-pass", "db-user -> db-user", "tls.crt -> tls.crt"},
		},
		{
			name:   "match filters the keys",
			dataTo: `[{storeRef: {name: vault}, match: {regexp: "^db-"}}]`,
			want:   []string{"db-pass -> db-pass", "db-user -> db-user"},
		},
		{
			name: "rewrites apply in order, each on the output of the previous one",
			dataTo: `
- storeRef: {name: vault}
  match: {regexp: "^db-"}
  rewrite:
    - transform: {template: "{{ .value | upper }}"}
    - regexp: {source: "^DB-", target: "prod/"}
`,
			want: []string{"db-pass -> prod/PASS", "db-user -> prod/USER"},
		},
		{
			name: "the same rewrites in the other order give another result",
			dataTo: `
- storeRef: {name: vault}
  match: {regexp: "^db-"}
  rewrite:
    - regexp: {source: "^DB-", target: "prod/"}
    - transform: {template: "{{ .value | upper }}"}
`,
			want: []string{"db-pass -> DB-PASS", "db-user -> DB-USER"},
		},
		{
			name: "a transform that reads a missing key still renders",
			dataTo: `
- storeRef: {name: vault}
  match: {regexp: "^tls"}
  rewrite:
    - transform: {template: "{{ .value }}{{ .missing }}"}
`,
			want: []string{"tls.crt -> tls.crt<no value>"},
		},
		{
			name: "conversionStrategy converts the keys before the match, and the entry keeps the source key",
			dataTo: `
- storeRef: {name: vault}
  conversionStrategy: ReverseUnicode
  match: {regexp: "crt$"}
`,
			want: []string{"tls.crt -> tls.crt"},
		},
		{
			name:   "remoteKey bundles the matched keys under one remote key",
			dataTo: `[{storeRef: {name: vault}, match: {regexp: "^db-"}, remoteKey: app/db}]`,
			want:   []string{" -> app/db"},
			bundle: `{"app/db":{"db-pass":"s3cr3t","db-user":"admin"}}`,
		},
		{
			name: "several entries add up",
			dataTo: `
- storeRef: {name: vault}
  match: {regexp: "^db-user$"}
- storeRef: {name: vault}
  match: {regexp: "^tls"}
  rewrite:
    - regexp: {source: "\\.", target: "-"}
`,
			want: []string{"db-user -> db-user", "tls.crt -> tls-crt"},
		},
		{name: "a match that matches nothing pushes nothing", dataTo: `[{storeRef: {name: vault}, match: {regexp: "^nothing"}}]`},
		{name: "a match that does not compile fails", dataTo: `[{storeRef: {name: vault}, match: {regexp: "("}}]`, wantErr: true},
		{
			name:    "a rewrite regexp that does not compile fails",
			dataTo:  `[{storeRef: {name: vault}, rewrite: [{regexp: {source: "(", target: "x"}}]}]`,
			wantErr: true,
		},
		{
			name:    "a transform that does not parse fails",
			dataTo:  `[{storeRef: {name: vault}, rewrite: [{transform: {template: "{{ .value"}}]}]`,
			wantErr: true,
		},
		{
			name:    "two source keys rewritten to one remote key fail",
			dataTo:  `[{storeRef: {name: vault}, rewrite: [{regexp: {source: ".*", target: "same"}}]}]`,
			wantErr: true,
		},
		{
			name:    "a rewrite to an empty remote key fails",
			dataTo:  `[{storeRef: {name: vault}, match: {regexp: "^tls"}, rewrite: [{regexp: {source: ".*", target: ""}}]}]`,
			wantErr: true,
		},
		{
			name:    "remoteKey with rewrite fails",
			dataTo:  `[{storeRef: {name: vault}, remoteKey: app/db, rewrite: [{regexp: {source: "a", target: "b"}}]}]`,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var dataTo []esapi.PushSecretDataTo
			require.NoError(t, yaml.UnmarshalStrict([]byte(tt.dataTo), &dataTo))

			session := testRenderer.Open(t.Context())
			defer session.Close()
			entries, overrides, err := characterizationReconciler().expandDataTo(session, characterizationSource(), dataTo)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)

			var got []string
			for _, entry := range entries {
				got = append(got, fmt.Sprintf("%s -> %s", entry.GetSecretKey(), entry.GetRemoteKey()))
			}
			assert.Equal(t, tt.want, got)

			bundles := map[string]map[string]string{}
			for remoteKey, data := range overrides {
				bundles[remoteKey] = map[string]string{}
				for k, v := range data {
					bundles[remoteKey][k] = string(v)
				}
			}
			if tt.bundle == "" {
				assert.Empty(t, bundles)
				return
			}
			gotBundle, err := json.Marshal(bundles)
			require.NoError(t, err)
			assert.JSONEq(t, tt.bundle, string(gotBundle))
			assert.True(t, slices.IsSorted(got))
		})
	}
}
