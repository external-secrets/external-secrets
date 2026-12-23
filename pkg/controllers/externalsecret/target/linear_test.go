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

package target

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/external-secrets/external-secrets/runtime/template/v2/inline"
	"github.com/external-secrets/external-secrets/runtime/template/v2/render"
)

// TestRenderAndBuildCostGrowsLinearly renders and builds 100 and 400 entries on every target,
// as Values and as KeysAndValues. Four times the entries may cost up to six times the
// allocations. The provider data grows with the entries, so work that is repeated for each
// template on all the data costs sixteen times, and fails.
func TestRenderAndBuildCostGrowsLinearly(t *testing.T) {
	scheme := testScheme(t)
	renderer := inline.New("", "", 0)

	data := func(n int) map[string][]byte {
		out := make(map[string][]byte, n)
		for i := range n {
			out[fmt.Sprintf("k%04d", i)] = []byte("value")
		}
		return out
	}
	templates := func(n int, target string, as render.TemplateAs) []render.Template {
		if as == render.KeysAndValues {
			return []render.Template{{Text: "{{ range $k, $v := . }}{{ $k }}: {{ $v }}\n{{ end }}", Target: target, TemplateAs: as}}
		}
		out := make([]render.Template, n)
		for i := range out {
			key := fmt.Sprintf("k%04d", i)
			out[i] = render.Template{Text: "{{ ." + key + " }}", Target: target, Key: key, TemplateAs: as}
		}
		return out
	}

	secret := func(providerData map[string][]byte, templates []render.Template) {
		session := renderer.Open(t.Context())
		defer session.Close()
		rendered, labels, annotations, err := session.RenderSecret(providerData, templates)
		require.NoError(t, err)
		built, err := BuildSecret(scheme, externalSecret(nil), nil, providerData, rendered, labels, annotations)
		require.NoError(t, err)
		require.Len(t, built.Data, len(providerData))
	}
	manifest := func(providerData map[string][]byte, templates []render.Template) {
		session := renderer.Open(t.Context())
		defer session.Close()
		values, err := session.RenderManifest(providerData, templates)
		require.NoError(t, err)
		_, _, err = BuildManifest(scheme, manifestES(), nil, providerData, values)
		require.NoError(t, err)
	}

	targets := []struct {
		name   string
		target string
		run    func(map[string][]byte, []render.Template)
	}{
		{"Secret data", render.TargetData, secret},
		{"Secret labels", render.TargetLabels, secret},
		{"Secret annotations", render.TargetAnnotations, secret},
		{"Manifest data", render.TargetData, manifest},
		{"Manifest labels", render.TargetLabels, manifest},
		{"Manifest annotations", "metadata.annotations", manifest},
		{"Manifest path", "spec.config", manifest},
	}
	for _, target := range targets {
		for _, as := range []render.TemplateAs{render.Values, render.KeysAndValues} {
			t.Run(target.name+" "+string(as), func(t *testing.T) {
				allocations := func(n int) float64 {
					providerData, list := data(n), templates(n, target.target, as)
					return testing.AllocsPerRun(3, func() { target.run(providerData, list) })
				}
				small, large := allocations(100), allocations(400)
				assert.LessOrEqual(t, large, 6*small, "100 entries: %.0f allocations, 400 entries: %.0f", small, large)
				t.Logf("400 entries cost %.1f times the allocations of 100", large/small)
			})
		}
	}
}
