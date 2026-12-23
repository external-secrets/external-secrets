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

package template

import (
	"context"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	esapi "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/external-secrets/external-secrets/runtime/template/v2/inline"
)

// execute runs Execute in a session of the inline renderer.
func execute(tpl, data map[string][]byte, scope esapi.TemplateScope, target string, secret client.Object, strategy esapi.ExternalSecretDecodingStrategy) error {
	session := inline.New("", "", 0).Open(context.Background())
	defer session.Close()
	return Execute(session, tpl, data, scope, target, secret, strategy)
}

func TestScopeValuesWithSecretFieldsNil(t *testing.T) {
	tbl := []struct {
		name               string
		tpl                map[string][]byte
		target             string
		data               map[string][]byte
		expectedData       map[string][]byte
		expectedStringData map[string]string
		expErr             string
	}{
		{
			name:   "test empty",
			tpl:    map[string][]byte{},
			target: esapi.TemplateTargetData,
			data:   nil,
		},
		{
			name:   "test byte",
			tpl:    map[string][]byte{"foo": []byte("bar")},
			target: esapi.TemplateTargetData,
			data: map[string][]byte{
				"key":   []byte("foo"),
				"value": []byte("bar"),
			},
			expectedData: map[string][]byte{
				"foo": []byte("bar"),
			},
		},
		{
			name:   "test Annotations",
			tpl:    map[string][]byte{"foo": []byte("bar")},
			target: esapi.TemplateTargetAnnotations,
			data: map[string][]byte{
				"key":   []byte("foo"),
				"value": []byte("bar"),
			},
			expectedStringData: map[string]string{
				"foo": "bar",
			},
		},
		{
			name:   "test Labels",
			tpl:    map[string][]byte{"foo": []byte("bar")},
			target: esapi.TemplateTargetLabels,
			data: map[string][]byte{
				"key":   []byte("foo"),
				"value": []byte("bar"),
			},
			expectedStringData: map[string]string{
				"foo": "bar",
			},
		},
	}
	for i := range tbl {
		row := tbl[i]
		t.Run(row.name, func(t *testing.T) {
			sec := &corev1.Secret{}
			err := execute(row.tpl, row.data, esapi.TemplateScopeValues, row.target, sec, esapi.ExternalSecretDecodeNone)
			if !ErrorContains(err, row.expErr) {
				t.Errorf("unexpected error: %s, expected: %s", err, row.expErr)
			}
			switch row.target {
			case esapi.TemplateTargetData:
				if row.expectedData != nil {
					assert.EqualValues(t, row.expectedData, sec.Data)
				}
			case esapi.TemplateTargetLabels:
				if row.expectedStringData != nil {
					assert.EqualValues(t, row.expectedStringData, sec.Labels)
				}
			case esapi.TemplateTargetAnnotations:
				if row.expectedStringData != nil {
					assert.EqualValues(t, row.expectedStringData, sec.Annotations)
				}
			}
		})
	}
}

func TestExecuteInvalidTemplateScope(t *testing.T) {
	sec := &corev1.Secret{}
	err := execute(map[string][]byte{"foo": []byte("bar")}, nil, "invalid", esapi.TemplateTargetData, sec, esapi.ExternalSecretDecodeNone)
	require.Error(t, err)
	assert.ErrorContains(t, err, "templateAs must be Values or KeysAndValues")
}

// Target dispatch is case-insensitive; validators rely on this.
func TestExecuteTargetCaseInsensitive(t *testing.T) {
	for _, target := range []string{"Annotations", "annotations", "ANNOTATIONS", "AnNoTaTiOnS"} {
		t.Run(target, func(t *testing.T) {
			sec := &corev1.Secret{}
			require.NoError(t, execute(map[string][]byte{"foo": []byte("bar")}, nil, esapi.TemplateScopeValues, target, sec, esapi.ExternalSecretDecodeNone))
			assert.Equal(t, "bar", sec.Annotations["foo"])
			assert.Empty(t, sec.Labels)
			assert.Empty(t, sec.Data)
		})
	}
}

func TestDottedPathKeepsSecretMetadataMapsWritable(t *testing.T) {
	tests := []struct {
		name   string
		target string
		scope  esapi.TemplateScope
		tpl    map[string][]byte
	}{
		{"annotations map scope", "metadata.annotations", esapi.TemplateScopeKeysAndValues, map[string][]byte{"literal": []byte("team: platform")}},
		{"labels map scope", "metadata.labels", esapi.TemplateScopeKeysAndValues, map[string][]byte{"literal": []byte("team: platform")}},
		{"annotations values scope", "metadata.annotations.team", esapi.TemplateScopeValues, map[string][]byte{"literal": []byte("platform")}},
		{"labels values scope", "metadata.labels.team", esapi.TemplateScopeValues, map[string][]byte{"literal": []byte("platform")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			secret := &corev1.Secret{}
			require.NoError(t, execute(tt.tpl, nil, tt.scope, tt.target, secret, esapi.ExternalSecretDecodeNone))
			secret.Labels["managed"] = "yes"
			secret.Annotations["managed"] = "yes"
			assert.Equal(t, "yes", secret.Labels["managed"])
			assert.Equal(t, "yes", secret.Annotations["managed"])
			if strings.Contains(tt.target, "annotations") {
				assert.Equal(t, "platform", secret.Annotations["team"])
			} else {
				assert.Equal(t, "platform", secret.Labels["team"])
			}
		})
	}
}

func TestScopeKeysAndValues(t *testing.T) {
	tbl := []struct {
		name               string
		tpl                map[string][]byte
		target             string
		data               map[string][]byte
		expectedData       map[string][]byte
		expectedStringData map[string]string
		expErr             string
	}{
		{
			name:   "test empty",
			tpl:    map[string][]byte{"literal": []byte("")},
			target: "Data",
			data:   nil,
		},
		{
			name:   "test base64",
			tpl:    map[string][]byte{"literal": []byte("{{ .key }}: {{ .value }}")},
			target: esapi.TemplateTargetData,
			data: map[string][]byte{
				"key":   []byte("foo"),
				"value": []byte("bar"),
			},
			expectedData: map[string][]byte{
				"foo": []byte("bar"),
			},
		},
		{
			name:   "test Annotations",
			tpl:    map[string][]byte{"literal": []byte("{{ .key }}: {{ .value }}")},
			target: esapi.TemplateTargetAnnotations,
			data: map[string][]byte{
				"key":   []byte("foo"),
				"value": []byte("bar"),
			},
			expectedStringData: map[string]string{
				"foo": "bar",
			},
		},
		{
			name:   "test Labels",
			tpl:    map[string][]byte{"literal": []byte("{{ .key }}: {{ .value }}")},
			target: esapi.TemplateTargetLabels,
			data: map[string][]byte{
				"key":   []byte("foo"),
				"value": []byte("bar"),
			},
			expectedStringData: map[string]string{
				"foo": "bar",
			},
		},
	}
	for i := range tbl {
		row := tbl[i]
		t.Run(row.name, func(t *testing.T) {
			sec := &corev1.Secret{
				Data:       make(map[string][]byte),
				StringData: make(map[string]string),
				Labels:     make(map[string]string), Annotations: make(map[string]string),
			}
			err := execute(row.tpl, row.data, esapi.TemplateScopeKeysAndValues, row.target, sec, esapi.ExternalSecretDecodeNone)
			if !ErrorContains(err, row.expErr) {
				t.Errorf("unexpected error: %s, expected: %s", err, row.expErr)
			}
			switch row.target {
			case esapi.TemplateTargetData:
				if row.expectedData != nil {
					assert.EqualValues(t, row.expectedData, sec.Data)
				}
			case esapi.TemplateTargetLabels:
				if row.expectedStringData != nil {
					assert.EqualValues(t, row.expectedStringData, sec.Labels)
				}
			case esapi.TemplateTargetAnnotations:
				if row.expectedStringData != nil {
					assert.EqualValues(t, row.expectedStringData, sec.Annotations)
				}
			}
		})
	}
}
func TestComplexYAMLFieldsWithSpec(t *testing.T) {
	// These tests verify that the template engine can handle complex YAML values
	// for spec fields. Since ConfigMap doesn't have a spec field in its typed definition,
	// we test by inspecting what would be set in an unstructured representation.

	type testCase struct {
		name   string
		tpl    map[string][]byte
		target string
		scope  esapi.TemplateScope
		data   map[string][]byte
		verify func(t *testing.T, obj *corev1.Secret)
		expErr string
	}

	tests := []testCase{
		{
			name:   "data target with simple string in Secret",
			target: "data",
			scope:  esapi.TemplateScopeValues,
			tpl: map[string][]byte{
				"simple": []byte("{{ .value }}"),
			},
			data: map[string][]byte{
				"value": []byte("test-value"),
			},
			verify: func(t *testing.T, obj *corev1.Secret) {
				assert.Equal(t, []byte("test-value"), obj.Data["simple"])
			},
		},
		{
			name:   "data target with multiple keys",
			target: "data",
			scope:  esapi.TemplateScopeValues,
			tpl: map[string][]byte{
				"username": []byte("{{ .user }}"),
				"password": []byte("{{ .pass }}"),
			},
			data: map[string][]byte{
				"user": []byte("admin"),
				"pass": []byte("secret123"),
			},
			verify: func(t *testing.T, obj *corev1.Secret) {
				assert.Equal(t, []byte("admin"), obj.Data["username"])
				assert.Equal(t, []byte("secret123"), obj.Data["password"])
			},
		},
		{
			name:   "labels target with templated values",
			target: "labels",
			scope:  esapi.TemplateScopeValues,
			tpl: map[string][]byte{
				"app":     []byte("{{ .app }}"),
				"version": []byte("{{ .version }}"),
			},
			data: map[string][]byte{
				"app":     []byte("my-app"),
				"version": []byte("1.0.0"),
			},
			verify: func(t *testing.T, obj *corev1.Secret) {
				assert.Equal(t, "my-app", obj.Labels["app"])
				assert.Equal(t, "1.0.0", obj.Labels["version"])
			},
		},
		{
			name:   "annotations target with templated values",
			target: "annotations",
			scope:  esapi.TemplateScopeValues,
			tpl: map[string][]byte{
				"description": []byte("{{ .desc }}"),
				"owner":       []byte("{{ .owner }}"),
			},
			data: map[string][]byte{
				"desc":  []byte("Test secret"),
				"owner": []byte("team-platform"),
			},
			verify: func(t *testing.T, obj *corev1.Secret) {
				assert.Equal(t, "Test secret", obj.Annotations["description"])
				assert.Equal(t, "team-platform", obj.Annotations["owner"])
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			obj := &corev1.Secret{
				Name:        "test-secret",
				Namespace:   "default",
				Labels:      make(map[string]string),
				Annotations: make(map[string]string),
				Data:        make(map[string][]byte),
			}

			err := execute(tt.tpl, tt.data, tt.scope, tt.target, obj, esapi.ExternalSecretDecodeNone)

			if tt.expErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.expErr)
				return
			}

			require.NoError(t, err)
			if tt.verify != nil {
				tt.verify(t, obj)
			}
		})
	}
}

func ErrorContains(out error, want string) bool {
	if out == nil {
		return want == ""
	}
	if want == "" {
		return false
	}
	return strings.Contains(out.Error(), want)
}

func TestConfigMapDataNotBase64Encoded(t *testing.T) {
	configMap := &corev1.ConfigMap{
		Name:      "test-cm",
		Namespace: "default",
	}

	data := map[string][]byte{
		"host":     []byte("localhost"),
		"port":     []byte("5432"),
		"database": []byte("mydb"),
	}

	tplMap := map[string][]byte{
		"host":     []byte("{{ .host }}"),
		"port":     []byte("{{ .port }}"),
		"database": []byte("{{ .database }}"),
	}

	err := execute(tplMap, data, esapi.TemplateScopeValues, "Data", configMap, esapi.ExternalSecretDecodeNone)
	require.NoError(t, err)

	assert.Equal(t, "localhost", configMap.Data["host"], "host should be plain text, not base64")
	assert.Equal(t, "5432", configMap.Data["port"], "port should be plain text, not base64")
	assert.Equal(t, "mydb", configMap.Data["database"], "database should be plain text, not base64")
}

func TestNestedPathTargeting(t *testing.T) {
	tests := []struct {
		name     string
		target   string
		scope    esapi.TemplateScope
		tpl      map[string][]byte
		data     map[string][]byte
		verify   func(t *testing.T, obj map[string]any)
		wantErr  bool
		errorMsg string
	}{
		{
			name:   "nested path spec.slack with template variables",
			target: "spec.slack",
			scope:  esapi.TemplateScopeKeysAndValues,
			tpl: map[string][]byte{
				"slack-config": []byte(`
api_url: {{ .url }}
webhook_url: {{ .webhook }}
`),
			},
			data: map[string][]byte{
				"url":     []byte("https://hooks.slack.com/services/XXX"),
				"webhook": []byte("https://hooks.slack.com/services/YYY"),
			},
			verify: func(t *testing.T, obj map[string]any) {
				specMap := obj["spec"].(map[string]any)
				slackMap := specMap["slack"].(map[string]any)

				// Should NOT have spec.slack.api_url.url (the bug with template variables)
				apiURL := slackMap["api_url"]
				assert.Equal(t, "https://hooks.slack.com/services/XXX", apiURL, "api_url should be string, not nested map")

				webhookURL := slackMap["webhook_url"]
				assert.Equal(t, "https://hooks.slack.com/services/YYY", webhookURL, "webhook_url should be string, not nested map")

				// Verify the fix: should NOT have duplicate 'slack' in the path
				_, hasDuplicateSlack := slackMap["slack"]
				assert.False(t, hasDuplicateSlack, "should not have spec.slack.slack (the bug)")
			},
		},
		{
			name:   "nested path merge behavior - preserves existing fields",
			target: "spec.slack",
			scope:  esapi.TemplateScopeKeysAndValues,
			tpl: map[string][]byte{
				"slack-config": []byte(`
api_url: {{ .url }}
`),
			},
			data: map[string][]byte{
				"url": []byte("https://hooks.slack.com/services/NEW"),
			},
			verify: func(t *testing.T, obj map[string]any) {
				specMap := obj["spec"].(map[string]any)
				slackMap := specMap["slack"].(map[string]any)

				// Should have the new field from template
				assert.Equal(t, "https://hooks.slack.com/services/NEW", slackMap["api_url"], "api_url should be set from template")

				// Should PRESERVE existing fields that were not in the template
				assert.Equal(t, "general", slackMap["channel"], "existing channel field should be preserved")
				assert.Equal(t, "test-value", slackMap["other_field"], "existing other_field should be preserved")
			},
		},
		{
			name:   "nested path overwrite field - updates existing value",
			target: "spec.slack",
			scope:  esapi.TemplateScopeKeysAndValues,
			tpl: map[string][]byte{
				"slack-config": []byte(`
channel: {{ .new_channel }}
`),
			},
			data: map[string][]byte{
				"new_channel": []byte("alerts"),
			},
			verify: func(t *testing.T, obj map[string]any) {
				specMap := obj["spec"].(map[string]any)
				slackMap := specMap["slack"].(map[string]any)

				// Should update the existing field
				assert.Equal(t, "alerts", slackMap["channel"], "channel should be updated")

				// Should still preserve other existing fields
				assert.Equal(t, "https://hooks.slack.com/existing", slackMap["api_url"], "existing api_url should be preserved")
				assert.Equal(t, "test-value", slackMap["other_field"], "existing other_field should be preserved")
			},
		},
		{
			name:   "nested path preserves mixed-case segments (issue #6458)",
			target: "spec.headers.customRequestHeaders",
			scope:  esapi.TemplateScopeKeysAndValues,
			tpl: map[string][]byte{
				"header": []byte(`foo: {{ .token }}`),
			},
			data: map[string][]byte{
				"token": []byte("Bearer"),
			},
			verify: func(t *testing.T, obj map[string]any) {
				specMap := obj["spec"].(map[string]any)
				headersMap := specMap["headers"].(map[string]any)

				// The mixed-case segment must be preserved, not lowercased.
				crh, ok := headersMap["customRequestHeaders"].(map[string]any)
				require.True(t, ok, "customRequestHeaders should keep its mixed case")
				assert.Equal(t, "Bearer", crh["foo"], "foo should be set under the mixed-case path")

				// The lowercased variant must NOT exist.
				_, lowered := headersMap["customrequestheaders"]
				assert.False(t, lowered, "path must not be forcibly lowercased")
			},
		},
		{
			name:   "values scope nested path preserves mixed-case (issue #6458)",
			target: "spec.headers.customRequestHeaders",
			scope:  esapi.TemplateScopeValues,
			tpl: map[string][]byte{
				"foo": []byte(`{{ .token }}`),
			},
			data: map[string][]byte{
				"token": []byte("Bearer"),
			},
			verify: func(t *testing.T, obj map[string]any) {
				specMap := obj["spec"].(map[string]any)
				headersMap := specMap["headers"].(map[string]any)

				// applyToTarget sets the value at the final mixed-case segment.
				assert.Equal(t, "Bearer", headersMap["customRequestHeaders"], "value should land under the mixed-case key")

				// The lowercased variant must NOT exist.
				_, lowered := headersMap["customrequestheaders"]
				assert.False(t, lowered, "path must not be forcibly lowercased")
			},
		},
		{
			name:   "nested path preserves intermediate mixed-case segment (issue #6458)",
			target: "spec.tlsConfig.certResolver",
			scope:  esapi.TemplateScopeKeysAndValues,
			tpl: map[string][]byte{
				"resolver": []byte(`name: {{ .val }}`),
			},
			data: map[string][]byte{
				"val": []byte("myResolver"),
			},
			verify: func(t *testing.T, obj map[string]any) {
				specMap := obj["spec"].(map[string]any)

				// Both the intermediate and the leaf segment keep their case.
				tlsConfig, ok := specMap["tlsConfig"].(map[string]any)
				require.True(t, ok, "intermediate tlsConfig segment should keep its case")
				certResolver, ok := tlsConfig["certResolver"].(map[string]any)
				require.True(t, ok, "leaf certResolver segment should keep its case")
				assert.Equal(t, "myResolver", certResolver["name"])

				// No lowercased intermediate segment should be created.
				_, lowered := specMap["tlsconfig"]
				assert.False(t, lowered, "intermediate segment must not be lowercased")
			},
		},
		{
			name:   "values scope preserves intermediate mixed-case segment (issue #6458)",
			target: "spec.tlsConfig.certResolver",
			scope:  esapi.TemplateScopeValues,
			tpl: map[string][]byte{
				"x": []byte(`{{ .val }}`),
			},
			data: map[string][]byte{
				"val": []byte("myResolver"),
			},
			verify: func(t *testing.T, obj map[string]any) {
				specMap := obj["spec"].(map[string]any)

				// The intermediate segment keeps its case and the value lands on it.
				tlsConfig, ok := specMap["tlsConfig"].(map[string]any)
				require.True(t, ok, "intermediate tlsConfig segment should keep its case")
				assert.Equal(t, "myResolver", tlsConfig["certResolver"])

				// No lowercased intermediate segment should be created.
				_, lowered := specMap["tlsconfig"]
				assert.False(t, lowered, "intermediate segment must not be lowercased")
			},
		},
		{
			name:   "slice notation creates nested array path from scratch",
			target: "spec.rules[0].from[0].source.notRemoteIpBlocks",
			scope:  esapi.TemplateScopeKeysAndValues,
			tpl: map[string][]byte{
				"blocks": []byte("- {{ .cidr1 }}\n- {{ .cidr2 }}\n"),
			},
			data: map[string][]byte{
				"cidr1": []byte("10.0.0.0/8"),
				"cidr2": []byte("192.168.0.0/16"),
			},
			verify: func(t *testing.T, obj map[string]any) {
				rules := obj["spec"].(map[string]any)["rules"].([]any)
				from := rules[0].(map[string]any)["from"].([]any)
				source := from[0].(map[string]any)["source"].(map[string]any)
				assert.Equal(t, []any{"10.0.0.0/8", "192.168.0.0/16"}, source["notRemoteIpBlocks"])
			},
		},
		{
			name:   "slice notation merges into existing array element",
			target: "spec.rules[0].to",
			scope:  esapi.TemplateScopeKeysAndValues,
			tpl: map[string][]byte{
				"to": []byte("operation:\n  methods:\n    - GET\n"),
			},
			data: map[string][]byte{},
			verify: func(t *testing.T, obj map[string]any) {
				rules := obj["spec"].(map[string]any)["rules"].([]any)
				rule := rules[0].(map[string]any)
				// existing sibling key in the same element is preserved
				assert.Equal(t, "existing", rule["from"])
				op := rule["to"].(map[string]any)["operation"].(map[string]any)
				assert.Equal(t, []any{"GET"}, op["methods"])
			},
		},
		{
			name:   "slice notation with value scope sets scalar at index",
			target: "spec.containers[1].image",
			scope:  esapi.TemplateScopeValues,
			tpl: map[string][]byte{
				"image": []byte("{{ .img }}"),
			},
			data: map[string][]byte{
				"img": []byte("nginx:latest"),
			},
			verify: func(t *testing.T, obj map[string]any) {
				containers := obj["spec"].(map[string]any)["containers"].([]any)
				// index 0 was grown and left nil, index 1 holds the value
				assert.Nil(t, containers[0])
				assert.Equal(t, "nginx:latest", containers[1].(map[string]any)["image"])
			},
		},
		{
			name:   "slice notation grows existing non-empty array",
			target: "spec.containers[2].image",
			scope:  esapi.TemplateScopeValues,
			tpl: map[string][]byte{
				"image": []byte("{{ .img }}"),
			},
			data: map[string][]byte{
				"img": []byte("nginx:latest"),
			},
			verify: func(t *testing.T, obj map[string]any) {
				containers := obj["spec"].(map[string]any)["containers"].([]any)
				assert.Len(t, containers, 3)
				// pre-existing element at index 0 is preserved
				assert.Equal(t, "sidecar:v1", containers[0].(map[string]any)["image"])
				assert.Nil(t, containers[1])
				assert.Equal(t, "nginx:latest", containers[2].(map[string]any)["image"])
			},
		},
		{
			name:     "invalid slice notation reports error",
			target:   "spec.rules[abc].foo",
			scope:    esapi.TemplateScopeKeysAndValues,
			tpl:      map[string][]byte{"x": []byte("y: z")},
			data:     map[string][]byte{},
			wantErr:  true,
			errorMsg: "bad index",
		},
		{
			name:     "bare leading index is rejected",
			target:   "[0]",
			scope:    esapi.TemplateScopeKeysAndValues,
			tpl:      map[string][]byte{"x": []byte("y: z")},
			data:     map[string][]byte{},
			wantErr:  true,
			errorMsg: "must start with a key",
		},
		{
			name:     "leading index followed by key is rejected",
			target:   "[0].test",
			scope:    esapi.TemplateScopeKeysAndValues,
			tpl:      map[string][]byte{"x": []byte("y: z")},
			data:     map[string][]byte{},
			wantErr:  true,
			errorMsg: "must start with a key",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Use an unstructured object to test generic target behavior
			obj := &unstructured.Unstructured{
				Object: map[string]any{
					"apiVersion": "example.com/v1",
					"kind":       "TestResource",
					"metadata": map[string]any{
						"name":      "test-resource",
						"namespace": "default",
					},
				},
			}

			// For merge behavior tests, pre-populate the object with existing content
			if strings.Contains(tt.name, "merge behavior") {
				obj.Object["spec"] = map[string]any{
					"slack": map[string]any{
						"channel":     "general",
						"other_field": "test-value",
					},
				}
			}

			// For overwrite field test, pre-populate with different initial values
			if strings.Contains(tt.name, "overwrite field") {
				obj.Object["spec"] = map[string]any{
					"slack": map[string]any{
						"channel":     "general",
						"api_url":     "https://hooks.slack.com/existing",
						"other_field": "test-value",
					},
				}
			}

			// For the slice-merge test, pre-populate an existing array element.
			if strings.Contains(tt.name, "merges into existing array element") {
				obj.Object["spec"] = map[string]any{
					"rules": []any{
						map[string]any{"from": "existing"},
					},
				}
			}

			// For the slice-grow test, pre-populate a non-empty array.
			if strings.Contains(tt.name, "grows existing non-empty array") {
				obj.Object["spec"] = map[string]any{
					"containers": []any{
						map[string]any{"image": "sidecar:v1"},
					},
				}
			}

			err := execute(tt.tpl, tt.data, tt.scope, tt.target, obj, esapi.ExternalSecretDecodeNone)

			if tt.wantErr {
				require.Error(t, err)
				if tt.errorMsg != "" {
					assert.Contains(t, err.Error(), tt.errorMsg)
				}
			} else {
				require.NoError(t, err)
				if tt.verify != nil {
					tt.verify(t, obj.Object)
				}
			}
		})
	}
}

func TestNestedPathTargetingIsIdempotent(t *testing.T) {
	tests := []struct {
		name   string
		target string
		scope  esapi.TemplateScope
		tpl    map[string][]byte
		data   map[string][]byte
		seed   map[string]any
		verify func(t *testing.T, obj map[string]any)
	}{
		{
			name:   "deep slice path created from scratch",
			target: "spec.rules[0].from[0].source.notRemoteIpBlocks",
			scope:  esapi.TemplateScopeKeysAndValues,
			tpl: map[string][]byte{
				"blocks": []byte("- {{ .cidr }}\n"),
			},
			data: map[string][]byte{
				"cidr": []byte("10.0.0.0/8"),
			},
			verify: func(t *testing.T, obj map[string]any) {
				rules := obj["spec"].(map[string]any)["rules"].([]any)
				assert.Len(t, rules, 1, "rules slice must not grow on re-apply")
				from := rules[0].(map[string]any)["from"].([]any)
				assert.Len(t, from, 1, "from slice must not grow on re-apply")
				source := from[0].(map[string]any)["source"].(map[string]any)
				assert.Equal(t, []any{"10.0.0.0/8"}, source["notRemoteIpBlocks"])
			},
		},
		{
			name:   "map merge into existing element",
			target: "spec.slack",
			scope:  esapi.TemplateScopeKeysAndValues,
			tpl: map[string][]byte{
				"slack-config": []byte("api_url: {{ .url }}\n"),
			},
			data: map[string][]byte{
				"url": []byte("https://hooks.slack.com/services/NEW"),
			},
			seed: map[string]any{
				"slack": map[string]any{
					"channel": "general",
				},
			},
			verify: func(t *testing.T, obj map[string]any) {
				slack := obj["spec"].(map[string]any)["slack"].(map[string]any)
				assert.Equal(t, "https://hooks.slack.com/services/NEW", slack["api_url"])
				assert.Equal(t, "general", slack["channel"], "seeded field must survive every re-apply")
				_, nested := slack["slack"]
				assert.False(t, nested, "merge must not nest the target key into itself")
			},
		},
		{
			name:   "scalar at sparse index",
			target: "spec.containers[1].image",
			scope:  esapi.TemplateScopeValues,
			tpl: map[string][]byte{
				"image": []byte("{{ .img }}"),
			},
			data: map[string][]byte{
				"img": []byte("nginx:latest"),
			},
			verify: func(t *testing.T, obj map[string]any) {
				containers := obj["spec"].(map[string]any)["containers"].([]any)
				assert.Len(t, containers, 2, "slice must stay at index+1, not grow per apply")
				assert.Nil(t, containers[0])
				assert.Equal(t, "nginx:latest", containers[1].(map[string]any)["image"])
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			obj := &unstructured.Unstructured{
				Object: map[string]any{
					"apiVersion": "example.com/v1",
					"kind":       "TestResource",
					"metadata": map[string]any{
						"name":      "test-resource",
						"namespace": "default",
					},
				},
			}
			if tt.seed != nil {
				obj.Object["spec"] = tt.seed
			}

			var snapshot map[string]any
			for i := range 3 {
				require.NoError(t, execute(tt.tpl, tt.data, tt.scope, tt.target, obj, esapi.ExternalSecretDecodeNone))
				if i == 0 {
					snapshot = obj.DeepCopy().Object
					continue
				}
				if diff := cmp.Diff(snapshot, obj.Object); diff != "" {
					t.Fatalf("apply #%d diverged from the first apply (-first +current):\n%s", i+1, diff)
				}
			}

			tt.verify(t, obj.Object)
		})
	}
}

func TestExecuteDecodesRenderedTemplateValues(t *testing.T) {
	tests := []struct {
		name             string
		scope            esapi.TemplateScope
		tpl              map[string][]byte
		data             map[string][]byte
		decodingStrategy esapi.ExternalSecretDecodingStrategy
		wantData         map[string][]byte
		wantErr          string
	}{
		{
			name:  "keys and values scope decodes each rendered value",
			scope: esapi.TemplateScopeKeysAndValues,
			tpl: map[string][]byte{
				"tpl": []byte("service-a: SGVsbG8=\nservice-b: V29ybGQ=\n"),
			},
			decodingStrategy: esapi.ExternalSecretDecodeBase64,
			wantData: map[string][]byte{
				"service-a": []byte("Hello"),
				"service-b": []byte("World"),
			},
		},
		{
			name:  "keys are not decoded",
			scope: esapi.TemplateScopeKeysAndValues,
			tpl: map[string][]byte{
				"tpl": []byte("SGVsbG8=: V29ybGQ=\n"),
			},
			decodingStrategy: esapi.ExternalSecretDecodeBase64,
			wantData: map[string][]byte{
				"SGVsbG8=": []byte("World"),
			},
		},
		{
			name:  "values scope decodes rendered value",
			scope: esapi.TemplateScopeValues,
			tpl: map[string][]byte{
				"service-a": []byte("{{ .encoded }}"),
			},
			data: map[string][]byte{
				"encoded": []byte("SGVsbG8="),
			},
			decodingStrategy: esapi.ExternalSecretDecodeBase64,
			wantData: map[string][]byte{
				"service-a": []byte("Hello"),
			},
		},
		{
			name:  "none keeps rendered value unchanged",
			scope: esapi.TemplateScopeKeysAndValues,
			tpl: map[string][]byte{
				"tpl": []byte("service-a: SGVsbG8=\n"),
			},
			decodingStrategy: esapi.ExternalSecretDecodeNone,
			wantData: map[string][]byte{
				"service-a": []byte("SGVsbG8="),
			},
		},
		{
			name:  "base64 fails for non base64 rendered value",
			scope: esapi.TemplateScopeKeysAndValues,
			tpl: map[string][]byte{
				"tpl": []byte("service-a: not-base64!\n"),
			},
			decodingStrategy: esapi.ExternalSecretDecodeBase64,
			wantErr:          "a rendered value does not decode with valuesDecodingStrategy",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			secret := &corev1.Secret{}

			err := execute(tt.tpl, tt.data, tt.scope, esapi.TemplateTargetData, secret, tt.decodingStrategy)

			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantData, secret.Data)
		})
	}
}
