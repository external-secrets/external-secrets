//go:build esosandboxtest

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

package wasm

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	tpldiag "github.com/external-secrets/external-secrets/runtime/template/diagnostics"
	"github.com/external-secrets/external-secrets/runtime/template/v2/render"
	"github.com/external-secrets/external-secrets/runtime/template/v2/wasm/protocol"

	_ "embed" // the sandbox program with the hostile functions
)

// hostileModule is the engine built with -tags esosandboxtest: it has functions that loop,
// allocate, recurse, exit and print without bound. "make test.sandbox" builds it.
//
//go:embed engine_sandboxtest.wasm
var hostileModule []byte

// TestHostile sends through one renderer what a renderer that enforces limits must survive.
// Each case must fail alone, with its code, in bounded time, and leave the renderer able to
// serve the next session.
func TestHostile(t *testing.T) {
	const budget = 2 * time.Second
	r, err := newRenderer(t.Context(), hostileModule, Options{Timeout: budget, Slots: 1, MemoryMiB: 32})
	require.NoError(t, err)
	defer func() { require.NoError(t, r.Close(t.Context())) }()

	// 200,000 keys of 1 KiB: 200 MiB of keys to match, far more than a sandbox holds.
	manyKeys := make([]string, 200_000)
	for i := range manyKeys {
		manyKeys[i] = strings.Repeat("a", 1<<10)
	}
	// A JSON object of 8 MiB: parsing it takes several times its size.
	largeJSON := []byte(`{"k":["` + strings.Repeat(`x","`, 2<<20) + `"]}`)
	// A regexp that Go accepts and that is slow on a long key: 25 nested optional groups.
	slowRegexp := strings.Repeat("(a?)", 25) + strings.Repeat("a", 25) + "$"
	longKeys := make([]string, 2000)
	for i := range longKeys {
		longKeys[i] = strings.Repeat("a", 100<<10)
	}

	cases := map[string]struct {
		call func(render.Session) error
		want []tpldiag.Code
	}{
		"endless loop": {
			call: func(s render.Session) error { return render1(s, "{{ hostileSpin }}") },
			want: []tpldiag.Code{tpldiag.TimeBudget},
		},
		"endless allocation": {
			call: func(s render.Session) error { return render1(s, "{{ hostileAllocate }}") },
			want: []tpldiag.Code{tpldiag.MemoryLimit},
		},
		"endless recursion": {
			call: func(s render.Session) error { return render1(s, "{{ hostileRecurse 0 }}") },
			want: []tpldiag.Code{tpldiag.MemoryLimit},
		},
		"exit": {
			call: func(s render.Session) error { return render1(s, "{{ hostileExit }}") },
			want: []tpldiag.Code{tpldiag.Crashed},
		},
		"panic in another goroutine": {
			call: func(s render.Session) error { return render1(s, "{{ hostilePanic }}") },
			want: []tpldiag.Code{tpldiag.Crashed},
		},
		"claims to be out of memory, then exits": {
			call: func(s render.Session) error {
				return render1(s, `{{ hostilePrint "fatal error: out of memory" }}{{ hostileExit }}`)
			},
			want: []tpldiag.Code{tpldiag.Crashed},
		},
		"costly regexp in a key filter": {
			call: func(s render.Session) error { _, err := s.FilterKeys(longKeys, slowRegexp); return err },
			want: []tpldiag.Code{tpldiag.TimeBudget, tpldiag.MemoryLimit},
		},
		"costly regexp in a rewrite": {
			call: func(s render.Session) error {
				_, err := s.RewriteKeys(longKeys, []render.KeyRewrite{{Regexp: &render.RegexpRewrite{Source: slowRegexp, Target: "b"}}})
				return err
			},
			want: []tpldiag.Code{tpldiag.TimeBudget, tpldiag.MemoryLimit},
		},
		"more keys than the sandbox holds": {
			call: func(s render.Session) error { _, err := s.FilterKeys(manyKeys, "a"); return err },
			want: []tpldiag.Code{tpldiag.MemoryLimit},
		},
		"large merge": {
			call: func(s render.Session) error {
				_, err := s.MergeSecretMap(map[string][]byte{"a": largeJSON, "b": largeJSON}, render.MergeRewrite{ConflictPolicy: "Ignore"})
				return err
			},
			want: []tpldiag.Code{tpldiag.MemoryLimit},
		},
	}

	for name, hostile := range cases {
		t.Run(name, func(t *testing.T) {
			s := r.Open(t.Context())
			start := time.Now()
			out := outcomeOf(t, hostile.call(s))
			assert.Contains(t, hostile.want, out.Code)
			assert.Equal(t, render.NoIndex, out.Index)
			assert.Less(t, time.Since(start), budget+10*time.Second, "the failure must not outlast the budget by much")
			assert.Empty(t, r.slots, "the slot is free before Close")
			s.Close()

			next := r.Open(t.Context())
			defer next.Close()
			assert.Zero(t, secret(t, next, nil, values("x")).Code, "the renderer must serve the next session")
		})
	}

	t.Run("printed text is no result", func(t *testing.T) {
		s := r.Open(t.Context())
		defer s.Close()
		// The text starts like a response and ends before one is complete.
		out := secret(t, s, nil, values(`{{ hostilePrint "`+protocol.Marker[1:8]+`" }}`))
		require.Zero(t, out.Code)
		assert.Equal(t, render.TemplatedData{"k": []byte("printed")}, out.Values[0])
	})
}

func render1(s render.Session, text string) error {
	_, _, _, err := s.RenderSecret(nil, []render.Template{values(text)})
	return err
}
