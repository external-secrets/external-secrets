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

package inline

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	tpldiag "github.com/external-secrets/external-secrets/runtime/template/diagnostics"
	"github.com/external-secrets/external-secrets/runtime/template/v2/render"
)

func codeOf(t *testing.T, err error) tpldiag.Code {
	t.Helper()
	var failed *render.TemplateError
	require.True(t, errors.As(err, &failed), "a session must return a *render.TemplateError, got %v", err)
	assert.Equal(t, render.NoIndex, failed.Index, "a renderer code names no template")
	return failed.Code
}

func TestSessionEvaluatesWithTheDelimitersOfTheRenderer(t *testing.T) {
	session := New("<<", ">>", time.Minute).Open(t.Context())
	defer session.Close()

	keys, err := session.FilterKeys([]string{"db-user", "tls.crt"}, "^db-")
	require.NoError(t, err)
	assert.Equal(t, render.FilteredKeys{"db-user"}, keys)

	keys2, err := session.RewriteKeys(keys, []render.KeyRewrite{{Regexp: &render.RegexpRewrite{Source: "^db-", Target: ""}}})
	require.NoError(t, err)
	assert.Equal(t, render.RewrittenKeys{"user"}, keys2)

	merged, err := session.MergeSecretMap(map[string][]byte{"a": []byte(`{"user":"admin"}`)}, render.MergeRewrite{})
	require.NoError(t, err)
	assert.Equal(t, render.MergedSecretMap{"user": []byte("admin")}, merged)

	templates := []render.Template{{Text: "<< .user >> {{ literal }}", Target: render.TargetData, Key: "k", TemplateAs: render.Values}}
	data, _, _, err := session.RenderSecret(merged, templates)
	require.NoError(t, err)
	assert.Equal(t, render.TemplatedData{"k": []byte("admin {{ literal }}")}, data)

	manifest, err := session.RenderManifest(merged, templates)
	require.NoError(t, err)
	assert.Equal(t, render.TemplatedManifest{{Target: render.TargetData, Key: "k", Value: "admin {{ literal }}"}}, manifest)
}

// TestSessionHasOneTimeBudget checks that the clock starts at the first call and covers every
// call after it, and that a second Close does nothing.
func TestSessionHasOneTimeBudget(t *testing.T) {
	session := New("", "", 20*time.Millisecond).Open(t.Context())
	time.Sleep(40 * time.Millisecond) // before the first call: no budget consumed

	_, err := session.FilterKeys([]string{"a"}, "a")
	require.NoError(t, err)

	time.Sleep(40 * time.Millisecond)
	_, err = session.FilterKeys([]string{"a"}, "a")
	assert.Equal(t, tpldiag.TimeBudget, codeOf(t, err))
	data, _, _, err := session.RenderSecret(nil, nil)
	assert.Nil(t, data)
	assert.Equal(t, tpldiag.TimeBudget, codeOf(t, err))

	session.Close()
	session.Close()
}

func TestSessionEndsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	session := New("", "", 0).Open(ctx)
	defer session.Close()
	cancel()

	_, err := session.RenderManifest(nil, []render.Template{{Text: "x", Key: "k", TemplateAs: render.Values}})
	assert.Equal(t, tpldiag.Crashed, codeOf(t, err))
}
