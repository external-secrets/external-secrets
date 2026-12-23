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

package funcs

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"text/template"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	tpldiag "github.com/external-secrets/external-secrets/runtime/template/diagnostics"
	"github.com/external-secrets/external-secrets/runtime/template/v2/render"
	"github.com/external-secrets/external-secrets/runtime/template/v2/sprig"
)

// failure reads the index and the code of an engine error. The engine returns nothing else.
func failure(t *testing.T, err error) (int, tpldiag.Code) {
	t.Helper()
	var failed *render.TemplateError
	require.True(t, errors.As(err, &failed), "the engine must return a *render.TemplateError, got %v", err)
	return failed.Index, failed.Code
}

func TestTemplateLimits(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		code        tpldiag.Code
	}{
		{"until", `{{ until 35000000 | join " " }}`, tpldiag.Execute},
		{"negative until", `{{ until -35000000 }}`, tpldiag.Execute},
		{"untilStep", `{{ untilStep 0 35000000 1 }}`, tpldiag.Execute},
		{"seq", `{{ seq 35000000 }}`, tpldiag.Execute},
		{"repeat", `{{ repeat 35000000 "x" }}`, tpldiag.Execute},
		{"join", `{{ until 10000 | join (repeat 100000 "x") }}`, tpldiag.Execute},
		{"random", `{{ randAlpha 35000000 }}`, tpldiag.Execute},
		{"random bytes", `{{ randBytes 35000000 }}`, tpldiag.Execute},
		{"indent", `{{ indent 35000000 "x" }}`, tpldiag.Execute},
		{"replace", `{{ replace "x" "xxxxx" .value }}`, tpldiag.Execute},
		{"range output", `{{ range until 10000 }}` + strings.Repeat("x", 112) + `{{ end }}`, tpldiag.OutputLimit},
		{"small functions", `{{ until 3 | join "," }} {{ seq 3 }} {{ repeat 2 "x" }}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, _, _, err := Engine{}.RenderSecret(
				t.Context(),
				map[string][]byte{"value": []byte(strings.Repeat("x", 300000))},
				[]render.Template{{Text: tc.input, Target: render.TargetData, Key: "key", TemplateAs: render.Values}},
			)
			if tc.code != 0 {
				index, code := failure(t, err)
				require.Equal(t, tc.code, code)
				require.Zero(t, index)
				require.Nil(t, data)
				return
			}
			require.NoError(t, err)
			require.Equal(t, []byte("0,1,2 1 2 3 xx"), data["key"])
		})
	}
}

func TestExecuteTemplateOutputBoundary(t *testing.T) {
	tmpl := template.Must(template.New("test").Parse(`{{ .a }}{{ .b }}`))
	output, err := ExecuteTemplate(tmpl, map[string]string{"a": strings.Repeat("x", sprig.MaxGeneratedBytes-1), "b": "y"})
	require.NoError(t, err)
	require.Len(t, output, sprig.MaxGeneratedBytes)

	output, err = ExecuteTemplate(tmpl, map[string]string{"a": strings.Repeat("x", sprig.MaxGeneratedBytes), "b": "y"})
	require.ErrorContains(t, err, "template output exceeds")
	require.Nil(t, output)

	literal := template.Must(template.New("literal").Parse(strings.Repeat("x", sprig.MaxGeneratedBytes+1)))
	output, err = ExecuteTemplate(literal, nil)
	require.ErrorContains(t, err, "template output exceeds")
	require.Nil(t, output)
}

// TestRenderTotalLimit renders 4 outputs of 2^20 - 1 bytes each. The fourth passes the total of
// 3 MiB (3 x 2^20 bytes), and its index is the one reported.
func TestRenderTotalLimit(t *testing.T) {
	templates := make([]render.Template, 4)
	for i := range templates {
		templates[i] = render.Template{Text: "{{ .big }}", Target: render.TargetData, Key: fmt.Sprint(i), TemplateAs: render.Values}
	}
	big := map[string][]byte{"big": []byte(strings.Repeat("x", sprig.MaxGeneratedBytes))}

	data, _, _, err := Engine{}.RenderSecret(t.Context(), big, templates[:3])
	require.NoError(t, err)
	require.Len(t, data, 3)

	data, _, _, err = Engine{}.RenderSecret(t.Context(), big, templates)
	assert.Nil(t, data)
	index, code := failure(t, err)
	assert.Equal(t, 3, index)
	assert.Equal(t, tpldiag.OutputLimit, code)
}

// TestRenderKeepsNamedTemplatesApart checks that the templates of one render share their
// functions and nothing else: a named template stays with the template that defines it.
func TestRenderKeepsNamedTemplatesApart(t *testing.T) {
	values := func(key, text string) render.Template {
		return render.Template{Text: text, Target: render.TargetData, Key: key, TemplateAs: render.Values}
	}
	user := map[string][]byte{"user": []byte("admin")}
	a := values("a", `{{ define "helper" }}from a{{ end }}{{ template "helper" }}`)
	b := values("b", `{{ define "helper" }}from b{{ end }}{{ template "helper" }}`)
	plain := values("plain", "{{ .user }}")

	data, _, _, err := Engine{}.RenderSecret(t.Context(), user, []render.Template{
		plain, a, values("upper", "{{ .user | upper }}"), b,
		values("block", `{{ block "helper" . }}from the block{{ end }}`), values("empty", ""), a,
	})
	require.NoError(t, err)
	assert.Equal(t, render.TemplatedData{
		"plain": []byte("admin"), "a": []byte("from a"), "upper": []byte("ADMIN"), "b": []byte("from b"),
		"block": []byte("from the block"), "empty": nil,
	}, data)

	// No template can call what another one defines, whichever comes first.
	caller := values("caller", `{{ template "helper" }}`)
	for _, templates := range [][]render.Template{{a, plain, caller}, {caller, a}} {
		_, _, _, err = Engine{}.RenderSecret(t.Context(), user, templates)
		index, code := failure(t, err)
		assert.Equal(t, slices.Index(templates, caller), index)
		assert.Equal(t, tpldiag.Execute, code)
	}
}

// TestRenderBoundsWhatYAMLAliasesExpandTo checks the outputs that the engine parses as YAML: a
// small text must not become a large value through its aliases.
func TestRenderBoundsWhatYAMLAliasesExpandTo(t *testing.T) {
	// 1 KiB under an anchor, named n times: 6 bytes of text for each kibibyte of value.
	aliased := func(n int) string {
		return "a0: &a " + strings.Repeat("x", 1<<10) + "\n" + strings.Repeat("k: *a\n", n)
	}
	list := func(n int) string { // the same under distinct list items, for the targets that keep every entry
		return "- &a " + strings.Repeat("x", 1<<10) + "\n" + strings.Repeat("- *a\n", n)
	}
	const (
		within = 1000 // about 1000 KiB once expanded: under the cap of one output
		beyond = 1100 // about 1100 KiB: over it
	)
	kib := strings.Repeat("x", 1<<10)
	nested := "a: &a [" + kib + "]\nb: &b [*a, *a, *a, *a, *a, *a, *a, *a, *a, *a]\nc: [" + strings.Repeat("*b, ", 110) + "*b]"
	binary := "- &a !!binary " + strings.Repeat("eHh4", 1<<8) + "\n" + strings.Repeat("- *a\n", beyond)
	merged := "base: &a {v: " + kib + "}\n" + strings.Repeat("k:\n  <<: *a\n", beyond)
	hostile := map[string]render.Template{
		"entries of a Secret":         {Text: aliased(beyond), Target: "Data", TemplateAs: render.KeysAndValues},
		"entries of a text field":     {Text: aliased(beyond), Target: "metadata.labels", TemplateAs: render.KeysAndValues},
		"a map at a path":             {Text: list(beyond), Target: "spec.list", TemplateAs: render.KeysAndValues},
		"a value at a path":           {Text: list(beyond), Target: "spec.list", Key: "k", TemplateAs: render.Values},
		"an alias of an alias":        {Text: nested, Target: "spec", TemplateAs: render.KeysAndValues},
		"a list that contains itself": {Text: "a: &a [*a]", Target: "spec", TemplateAs: render.KeysAndValues},
		"binary data under an anchor": {Text: binary, Target: "spec.list", TemplateAs: render.KeysAndValues},
		"a merge key":                 {Text: merged, Target: "spec", TemplateAs: render.KeysAndValues},
	}
	for name, template := range hostile {
		t.Run(name, func(t *testing.T) {
			var err error
			if strings.EqualFold(template.Target, "Data") {
				_, _, _, err = Engine{}.RenderSecret(t.Context(), nil, []render.Template{template})
			} else {
				_, err = Engine{}.RenderManifest(t.Context(), nil, []render.Template{template})
			}
			index, code := failure(t, err)
			assert.Equal(t, 0, index)
			assert.Equal(t, tpldiag.OutputLimit, code)
		})
	}

	// A text without alias costs its text, however many nodes it has: it cannot fail here.
	plain := []byte(`{"&*": 0, a, b, c}`)
	size, code := yamlSize(plain)
	assert.Zero(t, code)
	assert.Equal(t, len(plain), size)

	// Under the cap, aliases work as before, merge keys included.
	values, err := Engine{}.RenderManifest(t.Context(), nil, []render.Template{
		{Text: list(within), Target: "spec.list", TemplateAs: render.KeysAndValues},
		{Text: "base: &b {image: nginx}\nweb:\n  <<: *b\n  port: 80\n", Target: "spec", TemplateAs: render.KeysAndValues},
		{Text: "host: \"*.example.com\"\nflags: a & b\n", Target: "spec.rules", TemplateAs: render.KeysAndValues},
	})
	require.NoError(t, err)
	assert.Len(t, values[0], within*(1<<10+3)+(1<<10+3)+1, "every alias is written out in full")
	assert.JSONEq(t, `{"base":{"image":"nginx"},"web":{"image":"nginx","port":80}}`, string(values[1]))
	assert.JSONEq(t, `{"host":"*.example.com","flags":"a & b"}`, string(values[2]))

	// What the aliases expand to counts in the total of a render, not the text that names them.
	four := make([]render.Template, 4)
	for i := range four {
		four[i] = render.Template{Text: list(within), Target: "spec.list", TemplateAs: render.KeysAndValues}
	}
	_, err = Engine{}.RenderManifest(t.Context(), nil, four[:3])
	require.NoError(t, err)
	_, err = Engine{}.RenderManifest(t.Context(), nil, four)
	index, code := failure(t, err)
	assert.Equal(t, 3, index)
	assert.Equal(t, tpldiag.OutputLimit, code)
}

// TestRenderStopsBetweenTemplates checks the only place where Go lets the engine stop.
func TestRenderStopsBetweenTemplates(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := Engine{}.RenderManifest(ctx, nil, []render.Template{{Text: "x", Target: render.TargetData, Key: "k", TemplateAs: render.Values}})
	index, code := failure(t, err)
	assert.Equal(t, render.NoIndex, index)
	assert.Equal(t, tpldiag.TimeBudget, code)
}

func TestRenderSecret(t *testing.T) {
	data := map[string][]byte{"user": []byte("admin"), "encoded": []byte("aGVsbG8=")}
	tests := []struct {
		name            string
		templates       []render.Template
		wantData        map[string]string
		wantLabels      map[string]string
		wantAnnotations map[string]string
		wantIndex       int
		wantCode        tpldiag.Code
	}{
		{
			name: "each target gets its own entries, in any letter case",
			templates: []render.Template{
				{Text: "{{ .user }}", Target: "Data", Key: "u", TemplateAs: render.Values},
				{Text: "{{ .user }}", Target: "LABELS", Key: "l", TemplateAs: render.Values},
				{Text: "{{ .user }}", Target: "annotations", Key: "a", TemplateAs: render.Values},
				{Text: "{{ .user }}", Key: "default", TemplateAs: render.Values},
			},
			wantData:        map[string]string{"u": "admin", "default": "admin"},
			wantLabels:      map[string]string{"l": "admin"},
			wantAnnotations: map[string]string{"a": "admin"},
		},
		{
			name: "a later template overwrites an earlier one on the same key",
			templates: []render.Template{
				{Text: "first", Target: "Data", Key: "k", TemplateAs: render.Values},
				{Text: "k: second", Target: "Data", TemplateAs: render.KeysAndValues},
			},
			wantData: map[string]string{"k": "second"},
		},
		{
			name: "a map of entries turns numbers and booleans into text",
			templates: []render.Template{
				{Text: "port: 5432\nenabled: true\nname: {{ .user }}", Target: "Data", TemplateAs: render.KeysAndValues},
			},
			wantData: map[string]string{"port": "5432", "enabled": "true", "name": "admin"},
		},
		{
			name: "each value is decoded, and no key is",
			templates: []render.Template{
				{Text: "{{ .encoded }}", Target: "Data", Key: "one", TemplateAs: render.Values, Decoding: "Base64"},
				{Text: "two: {{ .encoded }}", Target: "Labels", TemplateAs: render.KeysAndValues, Decoding: "Auto"},
				{Text: "aGVsbG8=: {{ .encoded }}", Target: "Annotations", TemplateAs: render.KeysAndValues, Decoding: "Base64"},
			},
			wantData:        map[string]string{"one": "hello"},
			wantLabels:      map[string]string{"two": "hello"},
			wantAnnotations: map[string]string{"aGVsbG8=": "hello"},
		},
		{
			name:      "a missing key fails the template that reads it",
			templates: []render.Template{{Text: "ok", Key: "a", TemplateAs: render.Values}, {Text: "{{ .absent }}", Key: "b", TemplateAs: render.Values}},
			wantIndex: 1, wantCode: tpldiag.Execute,
		},
		{
			name:      "a text that does not parse",
			templates: []render.Template{{Text: "{{ .user", Key: "a", TemplateAs: render.Values}},
			wantCode:  tpldiag.Parse,
		},
		{
			name:      "an output that is no map of entries",
			templates: []render.Template{{Text: "- a\n- b", TemplateAs: render.KeysAndValues}},
			wantCode:  tpldiag.YAML,
		},
		{
			name:      "a value that does not decode",
			templates: []render.Template{{Text: "not base64!", Key: "a", TemplateAs: render.Values, Decoding: "Base64"}},
			wantCode:  tpldiag.Decode,
		},
		{
			name:      "a path is no target of a Secret",
			templates: []render.Template{{Text: "x", Target: "spec.foo", Key: "a", TemplateAs: render.Values}},
			wantCode:  tpldiag.InvalidTarget,
		},
		{
			name:      "an unknown templateAs",
			templates: []render.Template{{Text: "x", Key: "a", TemplateAs: "Everything"}},
			wantCode:  tpldiag.InvalidScope,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, labels, annotations, err := Engine{}.RenderSecret(t.Context(), data, tt.templates)
			if tt.wantCode != 0 {
				index, code := failure(t, err)
				assert.Equal(t, tt.wantIndex, index)
				assert.Equal(t, tt.wantCode, code)
				assert.Nil(t, got, "a failed render returns no partial result")
				return
			}
			require.NoError(t, err)
			gotData := map[string]string{}
			for k, v := range got {
				gotData[k] = string(v)
			}
			assert.Equal(t, tt.wantData, gotData)
			assert.Equal(t, orEmpty(tt.wantLabels), map[string]string(labels))
			assert.Equal(t, orEmpty(tt.wantAnnotations), map[string]string(annotations))
		})
	}
}

func orEmpty(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

func TestRenderManifest(t *testing.T) {
	data := map[string][]byte{"cert": []byte("PEM"), "port": []byte("8080")}
	templates := []render.Template{
		{Text: "certificate: {{ .cert }}\nport: {{ .port }}", Target: "spec.tls", TemplateAs: render.KeysAndValues},
		{Text: "{{ .port }}", Target: "spec.port", Key: "p", TemplateAs: render.Values},
		{Text: "{{ .port }}", Target: "Data", Key: "p", TemplateAs: render.Values},
		{Text: "port: {{ .port }}", Target: "labels", TemplateAs: render.KeysAndValues},
		{Text: "port: {{ .port }}", Target: "metadata.labels", TemplateAs: render.KeysAndValues},
		{Text: "{{ .port }}", Target: "metadata.annotations", Key: "p", TemplateAs: render.Values},
		{Text: "port: {{ .port }}", Target: "Metadata.Labels", TemplateAs: render.KeysAndValues},
	}

	values, err := Engine{}.RenderManifest(t.Context(), data, templates)
	require.NoError(t, err)
	manifest, err := DecodeManifest(templates, values)
	require.NoError(t, err)

	assert.Equal(t, render.TemplatedManifest{
		{Target: "spec.tls", Value: map[string]any{"certificate": "PEM", "port": int64(8080)}},
		{Target: "spec.port", Key: "p", Value: int64(8080)},
		{Target: "Data", Key: "p", Value: "8080"},
		{Target: "labels", Value: map[string]any{"port": "8080"}},
		{Target: "metadata.labels", Value: map[string]any{"port": "8080"}},
		{Target: "metadata.annotations", Key: "p", Value: "8080"},
		{Target: "Metadata.Labels", Value: map[string]any{"port": int64(8080)}},
	}, manifest, "a path keeps the YAML type, and the data, labels and annotations hold text under both their spellings")

	_, err = DecodeManifest(templates[:1], values)
	_, code := failure(t, err)
	assert.Equal(t, tpldiag.Crashed, code, "one value per template, or the renderer is faulty")
}

func TestFilterKeys(t *testing.T) {
	keys := []string{"db-host", "tls.crt", "db-pass"}

	got, err := Engine{}.FilterKeys(keys, "^db-")
	require.NoError(t, err)
	assert.Equal(t, render.FilteredKeys{"db-host", "db-pass"}, got)

	got, err = Engine{}.FilterKeys(keys, "")
	require.NoError(t, err)
	assert.Equal(t, render.FilteredKeys(keys), got, "no regexp matches every key")

	_, err = Engine{}.FilterKeys(keys, "(")
	_, code := failure(t, err)
	assert.Equal(t, tpldiag.FilterRegexp, code)
}

func TestRewriteKeys(t *testing.T) {
	upper := render.KeyRewrite{Transform: &render.TransformRewrite{Template: "{{ .value | upper }}"}}
	prod := render.KeyRewrite{Regexp: &render.RegexpRewrite{Source: "^DB-", Target: "prod/"}}

	got, err := Engine{}.RewriteKeys([]string{"db-host", "other"}, []render.KeyRewrite{upper, prod})
	require.NoError(t, err)
	assert.Equal(t, render.RewrittenKeys{"prod/HOST", "OTHER"}, got, "each rewrite works on the output of the previous one")

	got, err = Engine{}.RewriteKeys([]string{"db-host"}, []render.KeyRewrite{prod, upper})
	require.NoError(t, err)
	assert.Equal(t, render.RewrittenKeys{"DB-HOST"}, got)

	// The delimiters of the target's templates do not apply to a transform, and a missing key does not fail it.
	got, err = Engine{LeftDelim: "<<", RightDelim: ">>"}.RewriteKeys([]string{"k"}, []render.KeyRewrite{{Transform: &render.TransformRewrite{Template: "{{ .value }}{{ .absent }}"}}})
	require.NoError(t, err)
	assert.Equal(t, render.RewrittenKeys{"k<no value>"}, got)

	for name, tt := range map[string]struct {
		rewrite render.KeyRewrite
		code    tpldiag.Code
	}{
		"a pattern that does not compile":   {render.KeyRewrite{Regexp: &render.RegexpRewrite{Source: "("}}, tpldiag.RewriteRegexp},
		"a transform that does not parse":   {render.KeyRewrite{Transform: &render.TransformRewrite{Template: "{{"}}, tpldiag.Parse},
		"a transform that fails as it runs": {render.KeyRewrite{Transform: &render.TransformRewrite{Template: `{{ .value | fromJson | dig "a" "b" }}`}}, tpldiag.Execute},
	} {
		_, err := Engine{}.RewriteKeys([]string{"k"}, []render.KeyRewrite{upper, tt.rewrite})
		index, code := failure(t, err)
		assert.Equal(t, 1, index, name)
		assert.Equal(t, tt.code, code, name)
	}
}

func TestReplaceKeyBoundedIsABound(t *testing.T) {
	for _, tt := range []struct{ source, target, key string }{
		{"x*", "-", "abc"},      // an empty match at every position
		{"x*", "$0$0", "xxaxx"}, // empty and non-empty matches
		{"(a)(b)", "$2$1$$", "ababab"},
		{"(?P<name>a+)", "${name}${name}", "aaaa"},
		{"a", "bbbb", "aaaa"},     // a target without "$"
		{".", "$0$0$0", "abcdef"}, // every byte matched and copied 3 times
		{"", "$", ""},             // a malformed reference on an empty key
	} {
		re := regexp.MustCompile(tt.source)
		want := re.ReplaceAllString(tt.key, tt.target)

		// A budget one byte short of the result must be refused: the bound is never below the result.
		budget := len(want) - 1
		_, code := replaceKeyBounded(re, tt.key, tt.target, &budget)
		assert.Equal(t, tpldiag.OutputLimit, code, "%q -> %q on %q", tt.source, tt.target, tt.key)

		budget = MaxRewrittenKeysBytes
		got, code := replaceKeyBounded(re, tt.key, tt.target, &budget)
		assert.Zero(t, code)
		assert.Equal(t, want, got)
		assert.Equal(t, MaxRewrittenKeysBytes-len(want), budget)
	}
}
