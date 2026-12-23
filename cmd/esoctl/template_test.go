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

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/external-secrets/external-secrets/runtime/esutils"
)

// TestCharacterizeTemplateCommand records what `esoctl template` prints: the Secret that the
// controller would build, without what only a cluster adds.
func TestCharacterizeTemplateCommand(t *testing.T) {
	const secretData = "token: dG9rZW4=\n" // base64 of "token"
	const configMap = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: tpl\ndata:\n  from-cm: 'cm-{{ .token }}'\n"
	const secret = "apiVersion: v1\nkind: Secret\nmetadata:\n  name: tpl-secret\ndata:\n  from-secret: c2VjLXt7IC50b2tlbiB9fQ==\n" // sec-{{ .token }}

	tests := []struct {
		name    string
		object  string
		sources bool   // pass the ConfigMap and the Secret that hold templates
		want    string // the YAML printed
		wantErr bool
	}{
		{
			name: "PushSecret, as in the guide",
			object: `
apiVersion: external-secrets.io/v1alpha1
kind: PushSecret
metadata:
  name: example
spec:
  template:
    engineVersion: v2
    data:
      token: "{{ .token | toString | upper }} was templated"
`,
			// VE9LRU4gd2FzIHRlbXBsYXRlZA== is base64 of "TOKEN was templated".
			want: "data:\n  token: VE9LRU4gd2FzIHRlbXBsYXRlZA==\n" +
				"metadata:\n  annotations:\n    reconcile.external-secrets.io/data-hash: " +
				esutils.ObjectHash(map[string][]byte{"token": []byte("TOKEN was templated")}) + "\n" +
				"  labels:\n    reconcile.external-secrets.io/managed: \"true\"\n  name: example\n\n",
		},
		{
			name: "ExternalSecret with every kind of template",
			object: `
apiVersion: external-secrets.io/v1
kind: ExternalSecret
metadata:
  name: example
spec:
  target:
    template:
      engineVersion: v2
      type: kubernetes.io/basic-auth
      metadata:
        labels:
          from-label: "{{ .token }}"
        annotations:
          from-annotation: "{{ .token }}"
      data:
        inline: "{{ .token }}"
      templateFrom:
        - target: Data
          configMap:
            name: tpl
            items:
              - key: from-cm
                templateAs: Values
          secret:
            name: tpl-secret
            items:
              - key: from-secret
                templateAs: Values
        - target: Annotations
          literal: "from-literal: {{ .token }}"
`,
			sources: true,
			// The data values are base64 of "cm-token", "sec-token" and "token".
			want: "data:\n  from-cm: Y20tdG9rZW4=\n  from-secret: c2VjLXRva2Vu\n  inline: dG9rZW4=\n" +
				"metadata:\n  annotations:\n    from-annotation: token\n    from-literal: token\n" +
				"    reconcile.external-secrets.io/data-hash: " + esutils.ObjectHash(map[string][]byte{
				"from-cm": []byte("cm-token"), "from-secret": []byte("sec-token"), "inline": []byte("token"),
			}) + "\n" +
				"  labels:\n    from-label: token\n    reconcile.external-secrets.io/managed: \"true\"\n  name: example\n" +
				"type: kubernetes.io/basic-auth\n\n",
		},
		{
			name:    "a missing key fails",
			object:  "apiVersion: external-secrets.io/v1\nkind: ExternalSecret\nspec:\n  target:\n    template:\n      engineVersion: v2\n      data:\n        a: '{{ .missing }}'\n",
			wantErr: true,
		},
		{name: "another kind fails", object: "apiVersion: v1\nkind: ConfigMap\n", wantErr: true},
		{
			name: "a template from a ConfigMap without its file fails",
			object: "apiVersion: external-secrets.io/v1\nkind: ExternalSecret\nspec:\n  target:\n    template:\n      engineVersion: v2\n" +
				"      templateFrom:\n        - configMap:\n            name: tpl\n            items:\n              - key: from-cm\n",
			wantErr: true,
		},
		{
			name:   "no template prints the data",
			object: "apiVersion: external-secrets.io/v1\nkind: ExternalSecret\nmetadata:\n  name: example\n",
			want: "data:\n  token: dG9rZW4=\n" +
				"metadata:\n  annotations:\n    reconcile.external-secrets.io/data-hash: " +
				esutils.ObjectHash(map[string][]byte{"token": []byte("token")}) + "\n" +
				"  labels:\n    reconcile.external-secrets.io/managed: \"true\"\n  name: example\n\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(name, content string) string {
				path := filepath.Join(dir, name)
				require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
				return path
			}
			templateFile = write("object.yaml", tt.object)
			secretDataFile = write("data.yaml", secretData)
			outputFile = filepath.Join(dir, "out.yaml")
			templateFromConfigMapFile, templateFromSecretFile = "", ""
			if tt.sources {
				templateFromConfigMapFile = write("configmap.yaml", configMap)
				templateFromSecretFile = write("secret.yaml", secret)
			}

			err := templateRun(nil, nil)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)

			got, err := os.ReadFile(outputFile)
			require.NoError(t, err)
			assert.Equal(t, tt.want, string(got))
		})
	}
}
