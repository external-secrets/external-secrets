//go:build !wasip1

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
	"encoding/json"

	utiljson "k8s.io/apimachinery/pkg/util/json"

	tpldiag "github.com/external-secrets/external-secrets/runtime/template/diagnostics"
	"github.com/external-secrets/external-secrets/runtime/template/v2/render"
)

// DecodeManifest turns the values that RenderManifest returned into what a session returns.
// Every renderer calls it on its own side of the sandbox, which is why this file stays out of
// the sandbox program: the decoder that keeps whole numbers whole is a Kubernetes package.
//
// Target and key come from the templates that the controller gave, never from the engine: a
// template that escaped its evaluation must not choose where its value goes.
func DecodeManifest(templates []render.Template, values []json.RawMessage) (render.TemplatedManifest, error) {
	if len(values) != len(templates) {
		return nil, &render.TemplateError{Index: render.NoIndex, Code: tpldiag.Crashed}
	}
	out := make(render.TemplatedManifest, 0, len(templates))
	for i, t := range templates {
		value := render.TemplatedValue{Target: t.Target, Key: t.Key}
		if err := utiljson.Unmarshal(values[i], &value.Value); err != nil {
			return nil, &render.TemplateError{Index: render.NoIndex, Code: tpldiag.Crashed}
		}
		out = append(out, value)
	}
	return out, nil
}
