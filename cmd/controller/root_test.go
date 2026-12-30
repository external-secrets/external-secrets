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

package controller

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The defaults build the wasm renderer once, which compiles its sandbox program: the default
// memory must hold that program. Its own package tests the rest.
func TestNewRendererRefusesWhatItCannotBuild(t *testing.T) {
	defer func(renderer string, timeout time.Duration, slots int) {
		templateRenderer, templateRenderTimeout, templateMaxConcurrentRenders = renderer, timeout, slots
	}(templateRenderer, templateRenderTimeout, templateMaxConcurrentRenders)

	renderer, err := newRenderer(t.Context())
	require.NoError(t, err, "the defaults must build a renderer")
	assert.NotNil(t, renderer)

	templateRenderer = "process"
	_, err = newRenderer(t.Context())
	assert.ErrorContains(t, err, "--template-renderer must be wasm or inline")

	templateRenderer, templateMaxConcurrentRenders = "wasm", 0
	_, err = newRenderer(t.Context())
	assert.ErrorContains(t, err, "at least one slot")

	templateRenderer, templateRenderTimeout = "inline", -time.Second
	_, err = newRenderer(t.Context())
	assert.ErrorContains(t, err, "--template-render-timeout must not be negative")
}
