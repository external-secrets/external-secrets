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

package templating

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	ctrlutil "github.com/external-secrets/external-secrets/pkg/controllers/util"
	tpldiag "github.com/external-secrets/external-secrets/runtime/template/diagnostics"
	"github.com/external-secrets/external-secrets/runtime/template/v2/render"
)

// canary stands for a secret value: no error may show it.
const canary = "CANARY-s3cr3t"

// fakeReader serves template sources from memory and counts its reads.
type fakeReader struct {
	configMaps map[string]map[string]string
	secrets    map[string]map[string][]byte
	reads      int
}

func (f *fakeReader) ConfigMap(_ context.Context, namespace, name string) (*corev1.ConfigMap, error) {
	f.reads++
	data, ok := f.configMaps[namespace+"/"+name]
	if !ok {
		// The API server names the object in its message: no part of it may be published.
		return nil, apierrors.NewNotFound(schema.GroupResource{Resource: "configmaps"}, canary)
	}
	return &corev1.ConfigMap{Data: data}, nil
}

func (f *fakeReader) Secret(_ context.Context, namespace, name string) (*corev1.Secret, error) {
	f.reads++
	data, ok := f.secrets[namespace+"/"+name]
	if !ok {
		return nil, fmt.Errorf("connection refused: %s", canary)
	}
	return &corev1.Secret{Data: data}, nil
}

func sources() *fakeReader {
	return &fakeReader{
		configMaps: map[string]map[string]string{"team-a/cm": {"a.tpl": "cm-a {{ .x }}", "b.tpl": "k: cm-b"}},
		secrets:    map[string]map[string][]byte{"team-a/sec": {"s.tpl": []byte("sec-s " + canary + " {{ .x")}},
	}
}

func fullTemplate() *esv1.ExternalSecretTemplate {
	return &esv1.ExternalSecretTemplate{
		EngineVersion: esv1.TemplateEngineV2,
		Data:          map[string]string{"z": "data-z", "a": "data-a {{ nope"},
		Metadata: esv1.ExternalSecretTemplateMetadata{
			Labels:      map[string]string{"l": "label-l"},
			Annotations: map[string]string{"n": "annotation-n"},
		},
		TemplateFrom: []esv1.TemplateFrom{
			{
				Target:                 "labels",
				Literal:                new("lit: 0"),
				ValuesDecodingStrategy: esv1.ExternalSecretDecodeBase64,
				ConfigMap: &esv1.TemplateRef{Name: "cm", Items: []esv1.TemplateRefItem{
					{Key: "a.tpl", TemplateAs: esv1.TemplateScopeValues},
					{Key: "b.tpl", TemplateAs: esv1.TemplateScopeKeysAndValues},
				}},
				Secret: &esv1.TemplateRef{Name: "sec", Items: []esv1.TemplateRefItem{{Key: "s.tpl"}}},
			},
			{Literal: new("lit: 1")},
			{ConfigMap: &esv1.TemplateRef{Name: "cm", Items: []esv1.TemplateRefItem{{Key: "a.tpl"}}}},
		},
	}
}

func TestLoadReturnsTheTemplatesInApplyOrder(t *testing.T) {
	const root = "spec.target.template"
	base64 := render.Decoding(esv1.ExternalSecretDecodeBase64)
	configMapA := render.Template{Text: "cm-a {{ .x }}", Target: "labels", Key: "a.tpl", TemplateAs: render.Values, Decoding: base64}
	configMapB := render.Template{Text: "k: cm-b", Target: "labels", TemplateAs: render.KeysAndValues, Decoding: base64}
	secretS := render.Template{Text: "sec-s " + canary + " {{ .x", Target: "labels", Key: "s.tpl", TemplateAs: render.Values, Decoding: base64}
	literal0 := render.Template{Text: "lit: 0", Target: "labels", TemplateAs: render.KeysAndValues, Decoding: base64}
	rest := []render.Template{
		{Text: "lit: 1", Target: "Data", TemplateAs: render.KeysAndValues},
		{Text: "cm-a {{ .x }}", Target: "Data", Key: "a.tpl", TemplateAs: render.Values},
		{Text: "data-a {{ nope", Target: "Data", Key: "a", TemplateAs: render.Values},
		{Text: "data-z", Target: "Data", Key: "z", TemplateAs: render.Values},
		{Text: "label-l", Target: "Labels", Key: "l", TemplateAs: render.Values},
		{Text: "annotation-n", Target: "Annotations", Key: "n", TemplateAs: render.Values},
	}

	reader := sources()
	loaded, err := Load(t.Context(), reader, Spec{Template: fullTemplate(), Namespace: "team-a", Path: root})
	require.NoError(t, err)
	assert.Equal(t, append([]render.Template{configMapA, configMapB, secretS, literal0}, rest...), loaded.Templates(),
		"a Secret target runs the literal of an entry after its items")
	assert.Equal(t, 2, reader.reads, "one read per object, whatever the number of items and entries")

	paths := make([]string, 0, len(loaded.sources))
	public := make([]bool, 0, len(loaded.sources))
	for _, source := range loaded.sources {
		paths = append(paths, source.SpecPath())
		public = append(public, source.Public())
	}
	assert.Equal(t, []string{
		root + ".templateFrom[0].configMap.items[0]",
		root + ".templateFrom[0].configMap.items[1]",
		root + ".templateFrom[0].secret.items[0]",
		root + ".templateFrom[0].literal",
		root + ".templateFrom[1].literal",
		root + ".templateFrom[2].configMap.items[0]",
		root + `.data["a"]`,
		root + `.data["z"]`,
		root + `.metadata.labels["l"]`,
		root + `.metadata.annotations["n"]`,
	}, paths)
	assert.Equal(t, []bool{false, false, false, true, true, false, true, true, true, true}, public)

	manifest, err := Load(t.Context(), sources(), Spec{Template: fullTemplate(), Namespace: "team-a", Path: root, Manifest: true})
	require.NoError(t, err)
	assert.Equal(t, append([]render.Template{literal0, configMapA, configMapB, secretS}, rest[:4]...), manifest.Templates(),
		"a Manifest target runs the literal of an entry first, and copies its inline labels and annotations without rendering them")
}

func TestLoadWithoutTemplate(t *testing.T) {
	loaded, err := Load(t.Context(), nil, Spec{})
	require.NoError(t, err)
	assert.Empty(t, loaded.Templates())
	assert.Empty(t, (*Loaded)(nil).Templates())
}

func TestLoadChecksTheSpec(t *testing.T) {
	const root = "spec.template"
	from := func(change func(*esv1.TemplateFrom)) *esv1.ExternalSecretTemplate {
		entry := esv1.TemplateFrom{ConfigMap: &esv1.TemplateRef{Name: "cm", Items: []esv1.TemplateRefItem{{Key: "a.tpl"}}}}
		change(&entry)
		return &esv1.ExternalSecretTemplate{EngineVersion: esv1.TemplateEngineV2, TemplateFrom: []esv1.TemplateFrom{{Literal: new("a: b")}, entry}}
	}

	for name, tt := range map[string]struct {
		template *esv1.ExternalSecretTemplate
		manifest bool
		want     string
	}{
		"a Secret accepts its three targets in any letter case": {
			template: from(func(f *esv1.TemplateFrom) { f.Target = "ANNOTATIONS" }),
		},
		"a Secret accepts no path": {
			template: from(func(f *esv1.TemplateFrom) { f.Target = "spec.foo" }),
			want:     "the kind of target does not accept this template target at spec.template.templateFrom[1].target",
		},
		"a Manifest accepts a path": {
			template: from(func(f *esv1.TemplateFrom) { f.Target = "spec.foo" }),
			manifest: true,
		},
		"an unknown templateAs": {
			template: from(func(f *esv1.TemplateFrom) { f.ConfigMap.Items[0].TemplateAs = "Both" }),
			want:     "templateAs must be Values or KeysAndValues at spec.template.templateFrom[1].configMap.items[0].templateAs",
		},
		"an unknown templateAs in a Secret reference": {
			template: from(func(f *esv1.TemplateFrom) {
				f.Secret = &esv1.TemplateRef{Name: "sec", Items: []esv1.TemplateRefItem{{Key: "s.tpl", TemplateAs: "Both"}}}
			}),
			want: "templateAs must be Values or KeysAndValues at spec.template.templateFrom[1].secret.items[0].templateAs",
		},
		"no engine version means v2": {
			template: &esv1.ExternalSecretTemplate{Data: map[string]string{"k": "v"}},
		},
		"another engine": {
			template: &esv1.ExternalSecretTemplate{EngineVersion: "v1"},
			want:     "engineVersion must be v2 at spec.template.engineVersion",
		},
		"a key that the ConfigMap lacks": {
			template: from(func(f *esv1.TemplateFrom) { f.ConfigMap.Items[0].Key = "missing" }),
			want:     "the object that holds the template has no such key at spec.template.templateFrom[1].configMap.items[0]",
		},
		"a ConfigMap that does not exist": {
			template: from(func(f *esv1.TemplateFrom) { f.ConfigMap.Name = "missing" }),
			want:     "Kubernetes object not found at spec.template.templateFrom[1].configMap.items[0]",
		},
		"a Secret that cannot be read": {
			template: from(func(f *esv1.TemplateFrom) {
				f.Secret = &esv1.TemplateRef{Name: "missing", Items: []esv1.TemplateRefItem{{Key: "s.tpl"}}}
			}),
			want: "Kubernetes API call failed at spec.template.templateFrom[1].secret.items[0]",
		},
	} {
		t.Run(name, func(t *testing.T) {
			loaded, err := Load(t.Context(), sources(), Spec{Template: tt.template, Namespace: "team-a", Path: root, Manifest: tt.manifest})
			if tt.want == "" {
				require.NoError(t, err)
				return
			}
			assert.Nil(t, loaded)
			// The whole message is published, and it is all that the error shows in any format.
			assert.Equal(t, tt.want, ctrlutil.SafeMessage(err))
			for _, format := range []string{"%v", "%+v", "%#v"} {
				assert.NotContains(t, fmt.Sprintf(format, err), canary, format)
			}
		})
	}
}

func TestExplainNamesTheFailingTemplate(t *testing.T) {
	loaded, err := Load(t.Context(), sources(), Spec{Template: fullTemplate(), Namespace: "team-a", Path: "spec.target.template"})
	require.NoError(t, err)

	for name, tt := range map[string]struct {
		err  error
		want string
	}{
		"a template that the spec holds shows what the parser said, without its position": {
			err:  &render.TemplateError{Index: 6, Code: tpldiag.Parse},
			want: `template parsing failed at spec.target.template.data["a"]: function "nope" not defined`,
		},
		"a template from a Secret shows its code and its path only": {
			err:  &render.TemplateError{Index: 2, Code: tpldiag.Parse},
			want: "template parsing failed at spec.target.template.templateFrom[0].secret.items[0]",
		},
		"an execution failure shows no detail, even for a template that the spec holds": {
			err:  fmt.Errorf("wrapped: %w", &render.TemplateError{Index: 6, Code: tpldiag.Execute}),
			want: `template execution failed at spec.target.template.data["a"]`,
		},
		"a code of the renderer names no template": {
			err:  &render.TemplateError{Index: render.NoIndex, Code: tpldiag.TimeBudget},
			want: "evaluation exceeded its time budget (--template-render-timeout)",
		},
		"an index that Load did not record adds no path": {
			err:  &render.TemplateError{Index: 99, Code: tpldiag.Execute},
			want: "template execution failed",
		},
		"an error of any other type adds nothing": {
			err:  errors.New("renderer says: " + canary),
			want: "templating failed",
		},
	} {
		t.Run(name, func(t *testing.T) {
			explained := loaded.Explain(tt.err)
			assert.Equal(t, tt.want, ctrlutil.SafeMessage(explained))
			assert.Equal(t, tt.want, explained.Error())
			assert.NoError(t, errors.Unwrap(errors.Unwrap(explained)), "the published error has no cause")
			for _, format := range []string{"%v", "%+v", "%#v"} {
				assert.NotContains(t, fmt.Sprintf(format, explained), canary, format)
			}
		})
	}

	assert.NoError(t, loaded.Explain(nil))
	assert.Equal(t, "template execution failed", (*Loaded)(nil).Explain(&render.TemplateError{Index: 0, Code: tpldiag.Execute}).Error())

	delimited, err := Load(t.Context(), nil, Spec{
		Template: &esv1.ExternalSecretTemplate{EngineVersion: esv1.TemplateEngineV2, Data: map[string]string{"k": "{{ nope }} << nope >>"}},
		Path:     "spec.template", LeftDelim: "<<", RightDelim: ">>",
	})
	require.NoError(t, err)
	assert.Equal(t, `template parsing failed at spec.template.data["k"]: function "nope" not defined`,
		delimited.Explain(&render.TemplateError{Index: 0, Code: tpldiag.Parse}).Error(), "the parser runs with the delimiters of the renderer")
}

func TestKubeReaderReadsThroughTheClient(t *testing.T) {
	// The fake client of controller-runtime is the reader of the controllers in tests.
	kube := fakeclient.NewClientBuilder().WithObjects(
		&corev1.ConfigMap{Namespace: "team-a", Name: "cm", Data: map[string]string{"a.tpl": "text"}},
		&corev1.Secret{Namespace: "team-a", Name: "sec", Data: map[string][]byte{"s.tpl": []byte("secret text")}},
	).Build()
	reader := KubeReader{Client: kube}

	configMap, err := reader.ConfigMap(t.Context(), "team-a", "cm")
	require.NoError(t, err)
	assert.Equal(t, "text", configMap.Data["a.tpl"])
	secret, err := reader.Secret(t.Context(), "team-a", "sec")
	require.NoError(t, err)
	assert.Equal(t, []byte("secret text"), secret.Data["s.tpl"])

	_, err = reader.ConfigMap(t.Context(), "team-b", "cm")
	assert.True(t, apierrors.IsNotFound(err))
}
