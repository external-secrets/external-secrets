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
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/external-secrets/external-secrets/pkg/controllers/externalsecret/target"
	"github.com/external-secrets/external-secrets/pkg/controllers/templating"
	ctrlutil "github.com/external-secrets/external-secrets/pkg/controllers/util"
)

// The characterization tests record what templating writes today, case by case, so that a
// change of the code underneath shows up as a diff of an expectation and not as a surprise.
// The spec of a case is the YAML a user writes under spec.target.

// characterizationData is the provider data of every case.
var characterizationData = map[string][]byte{
	"user":    []byte("admin"),
	"pass":    []byte("s3cr3t"),
	"host":    []byte("db.local"),
	"encoded": []byte("aGVsbG8="), // base64 of "hello"
	"code":    []byte("{{ .pass }}"),
}

// characterizationSources are the objects that templateFrom can name.
func characterizationSources() []client.Object {
	return []client.Object{
		&v1.ConfigMap{
			Name: "tpl", Namespace: "default",
			Data: map[string]string{
				"config.yaml": "user={{ .user }}",
				"entries":     "cm-user: {{ .user }}\ncm-host: {{ .host }}",
				"shared":      "from-configmap",
				"encoded":     "{{ .encoded }}",
				"echo":        "{{ .code }}",
				"label":       "{{ .user }}",
			},
		},
		&v1.Secret{
			Name: "tpl-secret", Namespace: "default",
			Data: map[string][]byte{
				"secret.conf": []byte("pass={{ .pass }}"),
				"entries":     []byte("sec-pass: {{ .pass }}"),
				"shared":      []byte("from-secret"),
			},
		},
	}
}

func characterizationReconciler() *Reconciler {
	_ = esv1.AddToScheme(scheme.Scheme)
	return &Reconciler{
		Renderer: testRenderer,
		Client:   fakeclient.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(characterizationSources()...).Build(),
		Scheme:   scheme.Scheme,
		recorder: record.NewFakeRecorder(100),
	}
}

// characterizationES builds the ExternalSecret of a case from the YAML of its spec.target.
func characterizationES(t *testing.T, target string) *esv1.ExternalSecret {
	t.Helper()
	es := &esv1.ExternalSecret{
		Name: "es", Namespace: "default",
		Labels:      map[string]string{"es-label": "from-es"},
		Annotations: map[string]string{"es-annotation": "from-es"},
	}
	require.NoError(t, yaml.UnmarshalStrict([]byte(target), &es.Spec.Target))
	// The API server applies these defaults before the controller reads the object.
	if es.Spec.Target.Name == "" {
		es.Spec.Target.Name = "target"
	}
	if es.Spec.Target.CreationPolicy == "" {
		es.Spec.Target.CreationPolicy = esv1.CreatePolicyOrphan
	}
	if tpl := es.Spec.Target.Template; tpl != nil {
		if tpl.EngineVersion == "" {
			tpl.EngineVersion = esv1.TemplateEngineV2
		}
		for i := range tpl.TemplateFrom {
			if tpl.TemplateFrom[i].Target == "" {
				tpl.TemplateFrom[i].Target = esv1.TemplateTargetData
			}
			for _, ref := range []*esv1.TemplateRef{tpl.TemplateFrom[i].ConfigMap, tpl.TemplateFrom[i].Secret} {
				for j := range itemsOf(ref) {
					if ref.Items[j].TemplateAs == "" {
						ref.Items[j].TemplateAs = esv1.TemplateScopeValues
					}
				}
			}
		}
	}
	return es
}

func itemsOf(ref *esv1.TemplateRef) []esv1.TemplateRefItem {
	if ref == nil {
		return nil
	}
	return ref.Items
}

// withoutESOKeys drops the keys ESO adds for its own bookkeeping, which no template decides.
func withoutESOKeys(in map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range in {
		if !strings.HasPrefix(k, "reconcile.external-secrets.io/") {
			out[k] = v
		}
	}
	return out
}

func TestCharacterizeSecretTemplate(t *testing.T) {
	tests := []struct {
		name     string
		target   string     // YAML of spec.target
		existing *v1.Secret // the Secret before the reconcile, nil when it does not exist
		want     string     // JSON of the Secret's type, data (as text), labels and annotations
		wantErr  bool
	}{
		{
			name:   "no template copies provider data and the ExternalSecret metadata",
			target: `{}`,
			want: `{"data":{"user":"admin","pass":"s3cr3t","host":"db.local","encoded":"aGVsbG8=","code":"{{ .pass }}"},
				"labels":{"es-label":"from-es"},"annotations":{"es-annotation":"from-es"}}`,
		},
		{
			name: "inline data replaces provider data",
			target: `
template:
  data:
    url: "postgres://{{ .user }}:{{ .pass }}@{{ .host }}/app"
`,
			want: `{"data":{"url":"postgres://admin:s3cr3t@db.local/app"},"labels":{},"annotations":{}}`,
		},
		{
			name: "merge policy Merge keeps provider data, and a template wins on the same key",
			target: `
template:
  mergePolicy: Merge
  data:
    user: "templated-{{ .user }}"
`,
			want: `{"data":{"user":"templated-admin","pass":"s3cr3t","host":"db.local","encoded":"aGVsbG8=","code":"{{ .pass }}"},
				"labels":{},"annotations":{}}`,
		},
		{
			name: "a template with metadata only keeps provider data",
			target: `
template:
  type: kubernetes.io/basic-auth
  metadata:
    labels:
      team: "{{ .user }}"
    annotations:
      host: "{{ .host }}"
`,
			want: `{"type":"kubernetes.io/basic-auth",
				"data":{"user":"admin","pass":"s3cr3t","host":"db.local","encoded":"aGVsbG8=","code":"{{ .pass }}"},
				"labels":{"team":"admin"},"annotations":{"host":"db.local"}}`,
		},
		{
			name: "literal writes keys and values to each target, in any letter case",
			target: `
template:
  templateFrom:
    - literal: "{{ .user }}-key: {{ .pass }}"
    - target: ANNOTATIONS
      literal: "synced-user: {{ .user }}"
    - target: labels
      literal: "synced-host: {{ .host }}"
`,
			want: `{"data":{"admin-key":"s3cr3t"},"labels":{"synced-host":"db.local"},"annotations":{"synced-user":"admin"}}`,
		},
		{
			name: "ConfigMap and Secret items, as values and as keys and values",
			target: `
template:
  templateFrom:
    - configMap:
        name: tpl
        items:
          - key: config.yaml
          - key: entries
            templateAs: KeysAndValues
      secret:
        name: tpl-secret
        items:
          - key: secret.conf
          - key: entries
            templateAs: KeysAndValues
`,
			want: `{"data":{"config.yaml":"user=admin","cm-user":"admin","cm-host":"db.local","secret.conf":"pass=s3cr3t","sec-pass":"s3cr3t"},
				"labels":{},"annotations":{}}`,
		},
		{
			name: "in one entry the ConfigMap comes first, then the Secret, then the literal",
			target: `
template:
  templateFrom:
    - configMap:
        name: tpl
        items:
          - key: shared
      secret:
        name: tpl-secret
        items:
          - key: shared
`,
			want: `{"data":{"shared":"from-secret"},"labels":{},"annotations":{}}`,
		},
		{
			name: "the literal of an entry wins over its Secret",
			target: `
template:
  templateFrom:
    - secret:
        name: tpl-secret
        items:
          - key: shared
      literal: "shared: from-literal"
`,
			want: `{"data":{"shared":"from-literal"},"labels":{},"annotations":{}}`,
		},
		{
			name: "a later entry wins over an earlier one, and inline data wins over both",
			target: `
template:
  data:
    inline: from-inline
  templateFrom:
    - literal: "shared: first\ninline: from-literal"
    - configMap:
        name: tpl
        items:
          - key: shared
`,
			want: `{"data":{"shared":"from-configmap","inline":"from-inline"},"labels":{},"annotations":{}}`,
		},
		{
			name: "valuesDecodingStrategy decodes each rendered value",
			target: `
template:
  templateFrom:
    - valuesDecodingStrategy: Base64
      literal: "decoded: {{ .encoded }}"
      configMap:
        name: tpl
        items:
          - key: encoded
`,
			want: `{"data":{"decoded":"hello","encoded":"hello"},"labels":{},"annotations":{}}`,
		},
		{
			name: "ConfigMap item to the labels, and any templateFrom entry keeps provider data out",
			target: `
template:
  templateFrom:
    - target: Labels
      configMap:
        name: tpl
        items:
          - key: label
`,
			want: `{"data":{},"labels":{"label":"admin"},"annotations":{}}`,
		},
		{
			name: "provider data that holds template syntax stays literal",
			target: `
template:
  data:
    echo: "{{ .code }}"
  templateFrom:
    - configMap:
        name: tpl
        items:
          - key: echo
`,
			want: `{"data":{"echo":"{{ .pass }}"},"labels":{},"annotations":{}}`,
		},
		{
			name: "creation policy Merge keeps existing keys, and a template wins on the same key",
			target: `
creationPolicy: Merge
template:
  data:
    user: "{{ .user }}"
`,
			existing: &v1.Secret{
				Labels: map[string]string{"kept": "label"},
				Type:   v1.SecretTypeOpaque,
				Data:   map[string][]byte{"user": []byte("old"), "kept": []byte("old")},
			},
			want: `{"type":"Opaque","data":{"user":"admin","kept":"old"},"labels":{"kept":"label"},"annotations":{}}`,
		},
		{
			name:   "other creation policies drop existing keys",
			target: `{}`,
			existing: &v1.Secret{
				Type: v1.SecretTypeOpaque,
				Data: map[string][]byte{"dropped": []byte("old")},
			},
			want: `{"type":"Opaque","data":{"user":"admin","pass":"s3cr3t","host":"db.local","encoded":"aGVsbG8=","code":"{{ .pass }}"},
				"labels":{"es-label":"from-es"},"annotations":{"es-annotation":"from-es"}}`,
		},
		{
			name: "static template metadata and finalizers",
			target: `
template:
  metadata:
    labels:
      static: label
    finalizers:
      - example.com/finalizer
  data:
    key: value
`,
			want: `{"data":{"key":"value"},"labels":{"static":"label"},"annotations":{},"finalizers":["example.com/finalizer"]}`,
		},
		{
			name:   "a literal turns numbers and booleans into text",
			target: "template:\n  templateFrom:\n    - literal: \"port: 5432\\nenabled: true\"\n",
			want:   `{"data":{"port":"5432","enabled":"true"},"labels":{},"annotations":{}}`,
		},
		{name: "a missing key fails", target: "template:\n  data:\n    key: \"{{ .missing }}\"\n", wantErr: true},
		{name: "a template that does not parse fails", target: "template:\n  data:\n    key: \"{{ .user\"\n", wantErr: true},
		{name: "an unknown function fails", target: "template:\n  data:\n    key: \"{{ nope .user }}\"\n", wantErr: true},
		{name: "a literal that is no YAML map fails", target: "template:\n  templateFrom:\n    - literal: \"- a\\n- b\"\n", wantErr: true},
		{
			name:    "a value that does not decode fails",
			target:  "template:\n  templateFrom:\n    - valuesDecodingStrategy: Base64\n      literal: \"key: '%%%'\"\n",
			wantErr: true,
		},
		{
			name:    "a missing ConfigMap fails",
			target:  "template:\n  templateFrom:\n    - configMap:\n        name: absent\n        items:\n          - key: a\n",
			wantErr: true,
		},
		{
			name:    "a missing ConfigMap key fails",
			target:  "template:\n  templateFrom:\n    - configMap:\n        name: tpl\n        items:\n          - key: absent\n",
			wantErr: true,
		},
		{name: "a path target fails", target: "template:\n  templateFrom:\n    - target: spec.foo\n      literal: \"a: b\"\n", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			es := characterizationES(t, tt.target)
			secret := &v1.Secret{}
			if tt.existing != nil {
				secret = tt.existing.DeepCopy()
			}

			// The old path and the new one run side by side until the old one goes.
			err := characterizationReconciler().ApplyTemplate(context.Background(), es, secret, characterizationData)
			built, buildErr := characterizationBuildSecret(t, es, tt.existing)
			if tt.wantErr {
				require.Error(t, err)
				require.Error(t, buildErr)
				return
			}
			require.NoError(t, err)
			require.NoError(t, buildErr)

			for path, secret := range map[string]*v1.Secret{"ApplyTemplate": secret, "BuildSecret": built} {
				data := map[string]string{}
				for k, v := range secret.Data {
					data[k] = string(v)
				}
				got, err := json.Marshal(map[string]any{
					"type": secret.Type, "data": data, "finalizers": secret.Finalizers,
					"labels": withoutESOKeys(secret.Labels), "annotations": withoutESOKeys(secret.Annotations),
				})
				require.NoError(t, err)
				assert.JSONEq(t, withDefaults(t, tt.want, `{"type":"","finalizers":null}`), string(got), path)
			}
		})
	}
}

// characterizationBuildSecret runs the three calls that replace ApplyTemplate in a reconcile:
// Load, RenderSecret and BuildSecret.
func characterizationBuildSecret(t *testing.T, es *esv1.ExternalSecret, existing *v1.Secret) (*v1.Secret, error) {
	t.Helper()
	r := characterizationReconciler()
	loaded, err := templating.Load(t.Context(), templating.KubeReader{Client: r.Client},
		templating.Spec{Template: es.Spec.Target.Template, Namespace: es.Namespace, Path: "spec.target.template"})
	if err != nil {
		return nil, err
	}
	session := r.Renderer.Open(t.Context())
	defer session.Close()
	data, labels, annotations, err := session.RenderSecret(characterizationData, loaded.Templates())
	if err != nil {
		return nil, loaded.Explain(err)
	}
	return target.BuildSecret(r.Scheme, es, existing, characterizationData, data, labels, annotations)
}

func TestCharacterizeManifestTemplate(t *testing.T) {
	liveConfigMap := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"target","namespace":"default","uid":"u1","resourceVersion":"7",
		"labels":{"live":"label"}},"data":{"live":"value"},"binaryData":{"bin":"AQI="}}`
	liveProvider := `{"apiVersion":"example.io/v1","kind":"Provider","metadata":{"name":"target","namespace":"default","uid":"u1"},
		"spec":{"type":"slack","slack":{"channel":"general"},"list":["a","b"]}}`

	tests := []struct {
		name     string
		target   string // YAML of spec.target
		existing string // JSON of the live object, empty when it does not exist
		want     string // JSON of the object without metadata.name, namespace, uid and resourceVersion
		wantErr  string // what the controller may publish
	}{
		{
			name:   "no template on a ConfigMap writes provider data under data",
			target: `manifest: {apiVersion: v1, kind: ConfigMap}`,
			want: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"labels":{"es-label":"from-es"},"annotations":{"es-annotation":"from-es"}},
				"data":{"user":"admin","pass":"s3cr3t","host":"db.local","encoded":"aGVsbG8=","code":"{{ .pass }}"}}`,
		},
		{
			name:   "no template on another kind writes provider data under spec.data",
			target: `manifest: {apiVersion: example.io/v1, kind: Provider}`,
			want: `{"apiVersion":"example.io/v1","kind":"Provider","metadata":{"labels":{"es-label":"from-es"},"annotations":{"es-annotation":"from-es"}},
				"spec":{"data":{"user":"admin","pass":"s3cr3t","host":"db.local","encoded":"aGVsbG8=","code":"{{ .pass }}"}}}`,
		},
		{
			name: "inline data on a ConfigMap",
			target: `
manifest: {apiVersion: v1, kind: ConfigMap}
template:
  data:
    url: "postgres://{{ .user }}@{{ .host }}"
`,
			want: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"labels":{},"annotations":{}},"data":{"url":"postgres://admin@db.local"}}`,
		},
		{
			name: "inline data on another kind goes under data, beside an empty spec",
			target: `
manifest: {apiVersion: example.io/v1, kind: Provider}
template:
  data:
    url: "{{ .host }}"
`,
			want: `{"apiVersion":"example.io/v1","kind":"Provider","metadata":{"labels":{},"annotations":{}},"spec":{},"data":{"url":"db.local"}}`,
		},
		{
			name: "inline label and annotation templates are copied without rendering",
			target: `
manifest: {apiVersion: v1, kind: ConfigMap}
template:
  metadata:
    labels:
      team: "{{ .user }}"
    annotations:
      host: "{{ .host }}"
  data:
    key: value
`,
			want: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"labels":{"team":"{{ .user }}"},"annotations":{"host":"{{ .host }}"}},
				"data":{"key":"value"}}`,
		},
		{
			name: "literal to Data, Labels and Annotations",
			target: `
manifest: {apiVersion: v1, kind: ConfigMap}
template:
  templateFrom:
    - literal: "{{ .user }}-key: {{ .pass }}"
    - target: Labels
      literal: "synced-host: {{ .host }}"
    - target: annotations
      literal: "synced-user: {{ .user }}"
`,
			want: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"labels":{"synced-host":"db.local"},"annotations":{"synced-user":"admin"}},
				"data":{"admin-key":"s3cr3t"}}`,
		},
		{
			name: "literal to the paths metadata.labels and metadata.annotations",
			target: `
manifest: {apiVersion: v1, kind: ConfigMap}
template:
  templateFrom:
    - target: metadata.labels
      literal: "synced-host: {{ .host }}"
    - target: metadata.annotations
      literal: "synced-user: {{ .user }}"
`,
			want: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"labels":{"synced-host":"db.local"},"annotations":{"synced-user":"admin"}},
				"data":{}}`,
		},
		{
			name: "a number under metadata.labels becomes text, as under Labels",
			target: `
manifest: {apiVersion: v1, kind: ConfigMap}
template:
  templateFrom:
    - target: metadata.labels
      literal: "tier: 1\nname: {{ .user }}"
`,
			want: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"labels":{"tier":"1","name":"admin"},"annotations":{}},"data":{}}`,
		},
		{
			name: "literal to a one-segment path replaces the field, and keeps YAML types",
			target: `
creationPolicy: Merge
manifest: {apiVersion: example.io/v1, kind: Provider}
template:
  templateFrom:
    - target: spec
      literal: "replicas: 3\nenabled: true\nhost: {{ .host }}\nratio: 0.5"
`,
			existing: liveProvider,
			want: `{"apiVersion":"example.io/v1","kind":"Provider","metadata":{"labels":{},"annotations":{}},
				"spec":{"replicas":3,"enabled":true,"host":"db.local","ratio":0.5}}`,
		},
		{
			name: "literal to a deeper path merges one level into the live field under a Merge policy",
			target: `
creationPolicy: Merge
manifest: {apiVersion: example.io/v1, kind: Provider}
template:
  templateFrom:
    - target: spec.slack
      literal: "api_url: https://{{ .host }}\nnested: {a: 1}"
`,
			existing: liveProvider,
			want: `{"apiVersion":"example.io/v1","kind":"Provider","metadata":{"labels":{},"annotations":{}},
				"spec":{"type":"slack","slack":{"channel":"general","api_url":"https://db.local","nested":{"a":1}},"list":["a","b"]}}`,
		},
		{
			name: "without a Merge policy the live content is dropped",
			target: `
manifest: {apiVersion: example.io/v1, kind: Provider}
template:
  templateFrom:
    - target: spec.slack
      literal: "api_url: https://{{ .host }}"
`,
			existing: liveProvider,
			want: `{"apiVersion":"example.io/v1","kind":"Provider","metadata":{"labels":{},"annotations":{}},
				"spec":{"slack":{"api_url":"https://db.local"}}}`,
		},
		{
			name: "literal to a path with indexes creates the lists it needs",
			target: `
manifest: {apiVersion: example.io/v1, kind: Provider}
template:
  templateFrom:
    - target: spec.rules[1].hosts
      literal: "- {{ .host }}"
`,
			want: `{"apiVersion":"example.io/v1","kind":"Provider","metadata":{"labels":{},"annotations":{}},
				"spec":{"rules":[null,{"hosts":["db.local"]}]}}`,
		},
		{
			name: "a list or a scalar at a path replaces what the path holds",
			target: `
creationPolicy: Merge
manifest: {apiVersion: example.io/v1, kind: Provider}
template:
  templateFrom:
    - target: spec.list
      literal: "- {{ .user }}"
    - target: spec.type
      literal: "{{ .host }}"
`,
			existing: liveProvider,
			want: `{"apiVersion":"example.io/v1","kind":"Provider","metadata":{"labels":{},"annotations":{}},
				"spec":{"type":"db.local","slack":{"channel":"general"},"list":["admin"]}}`,
		},
		{
			name: "a Merge policy on a ConfigMap keeps every live field",
			target: `
creationPolicy: Merge
manifest: {apiVersion: v1, kind: ConfigMap}
template:
  data:
    user: "{{ .user }}"
`,
			existing: liveConfigMap,
			want: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"labels":{"live":"label"},"annotations":{}},
				"data":{"live":"value","user":"admin"},"binaryData":{"bin":"AQI="}}`,
		},
		{
			name: "ConfigMap and Secret items to Data",
			target: `
manifest: {apiVersion: v1, kind: ConfigMap}
template:
  templateFrom:
    - configMap:
        name: tpl
        items:
          - key: config.yaml
          - key: entries
            templateAs: KeysAndValues
      secret:
        name: tpl-secret
        items:
          - key: secret.conf
`,
			want: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"labels":{},"annotations":{}},
				"data":{"config.yaml":"user=admin","cm-user":"admin","cm-host":"db.local","secret.conf":"pass=s3cr3t"}}`,
		},
		{
			name: "a ConfigMap item renders once: template syntax in its output stays text",
			target: `
manifest: {apiVersion: v1, kind: ConfigMap}
template:
  templateFrom:
    - configMap:
        name: tpl
        items:
          - key: echo
`,
			want: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"labels":{},"annotations":{}},"data":{"echo":"{{ .pass }}"}}`,
		},
		{
			name: "the literal of an entry runs before its ConfigMap",
			target: `
manifest: {apiVersion: v1, kind: ConfigMap}
template:
  templateFrom:
    - literal: "shared: from-literal"
      configMap:
        name: tpl
        items:
          - key: shared
`,
			want: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"labels":{},"annotations":{}},"data":{"shared":"from-configmap"}}`,
		},
		{
			name: "a ConfigMap item to a path or to the labels goes under its key",
			target: `
manifest: {apiVersion: example.io/v1, kind: Provider}
template:
  templateFrom:
    - target: spec.config
      configMap:
        name: tpl
        items:
          - key: config.yaml
    - target: Labels
      configMap:
        name: tpl
        items:
          - key: label
`,
			want: `{"apiVersion":"example.io/v1","kind":"Provider","metadata":{"labels":{"label":"admin"},"annotations":{}},
				"spec":{"config":{"config.yaml":"user=admin"}}}`,
		},
		{
			name: "Labels and metadata.labels are two spellings of one field",
			target: `
manifest: {apiVersion: v1, kind: ConfigMap}
template:
  templateFrom:
    - target: Labels
      configMap: {name: tpl, items: [{key: label}]}
      literal: "first: {{ .user }}"
    - target: metadata.labels
      valuesDecodingStrategy: Base64
      configMap: {name: tpl, items: [{key: encoded}]}
      literal: "second: {{ .encoded }}"
`,
			want: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"labels":{"first":"admin","label":"admin","second":"hello","encoded":"hello"},
				"annotations":{}},"data":{}}`,
		},
		{
			name: "a template cannot change the identity, and other metadata is ignored",
			target: `
manifest: {apiVersion: v1, kind: ConfigMap}
template:
  templateFrom:
    - target: metadata
      literal: "name: other\nnamespace: other\nlabels: {a: b}\nfinalizers: [x]"
    - target: kind
      literal: "Secret"
`,
			want: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"labels":{"a":"b"},"annotations":{}},"data":{}}`,
		},
		{
			name:    "a missing key fails",
			target:  "manifest: {apiVersion: v1, kind: ConfigMap}\ntemplate:\n  data:\n    key: \"{{ .missing }}\"\n",
			wantErr: `template execution failed at spec.target.template.data["key"]`,
		},
		{
			name:    "a literal that is no YAML fails",
			target:  "manifest: {apiVersion: v1, kind: ConfigMap}\ntemplate:\n  templateFrom:\n    - target: spec\n      literal: \"a: b: c\"\n",
			wantErr: "the rendered output is not the YAML that its target needs at spec.target.template.templateFrom[0].literal",
		},
		{
			name: "a path through a field that holds a string fails",
			target: "creationPolicy: Merge\nmanifest: {apiVersion: example.io/v1, kind: Provider}\ntemplate:\n  templateFrom:\n" +
				"    - target: spec.type.name\n      literal: \"a: b\"\n",
			existing: liveProvider,
			wantErr:  "the target cannot hold a rendered value at spec.target.template.templateFrom[0].literal",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			es := characterizationES(t, tt.target)
			var existing *unstructured.Unstructured
			if tt.existing != "" {
				existing = &unstructured.Unstructured{}
				require.NoError(t, json.Unmarshal([]byte(tt.existing), &existing.Object))
			}

			obj, err := characterizationReconciler().applyTemplateToManifest(context.Background(), es, characterizationData, existing)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Equal(t, tt.wantErr, ctrlutil.SafeMessage(err))
				return
			}
			require.NoError(t, err)

			assert.Equal(t, "target", obj.GetName())
			assert.Equal(t, "default", obj.GetNamespace())
			obj.SetLabels(withoutESOKeys(obj.GetLabels()))
			obj.SetAnnotations(withoutESOKeys(obj.GetAnnotations()))
			for _, field := range []string{"name", "namespace", "uid", "resourceVersion"} {
				unstructured.RemoveNestedField(obj.Object, "metadata", field)
			}
			got, err := json.Marshal(obj.Object)
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, string(got))
		})
	}
}

// withDefaults returns the JSON object want, with the fields of defaults it does not set.
func withDefaults(t *testing.T, want, defaults string) string {
	t.Helper()
	merged := map[string]any{}
	require.NoError(t, json.Unmarshal([]byte(defaults), &merged))
	require.NoError(t, json.Unmarshal([]byte(want), &merged))
	out, err := json.Marshal(merged)
	require.NoError(t, err)
	return string(out)
}
