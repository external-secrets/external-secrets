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
	"bufio"
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	tpldiag "github.com/external-secrets/external-secrets/runtime/template/diagnostics"
	"github.com/external-secrets/external-secrets/runtime/template/v2/inline"
	"github.com/external-secrets/external-secrets/runtime/template/v2/render"
	"github.com/external-secrets/external-secrets/runtime/template/v2/wasm/protocol"
)

// compiled is the one renderer that compiles the sandbox program for this package: under the
// race detector, compiling takes most of a minute.
var compiled = sync.OnceValues(func() (*Renderer, error) {
	return New(context.Background(), Options{Timeout: time.Minute, Slots: 4, MemoryMiB: 32})
})

// limited returns a renderer with its own slots and limits, on the sandbox program that
// compiled built. Without a memory size it has the one of compiled.
func limited(t testing.TB, options Options) *Renderer {
	t.Helper()
	shared, err := compiled()
	require.NoError(t, err)
	if options.MemoryMiB == 0 {
		options.MemoryMiB = shared.options.MemoryMiB
	}
	return &Renderer{runtime: shared.runtime, compiled: shared.compiled, options: options, slots: make(chan struct{}, options.Slots)}
}

// outcome is what one call returned: its values, or the index and the code of its failure.
type outcome struct {
	Values []any
	Index  int
	Code   tpldiag.Code
}

func outcomeOf(t *testing.T, err error, values ...any) outcome {
	t.Helper()
	if err == nil {
		return outcome{Values: values}
	}
	var failed *render.TemplateError
	require.True(t, errors.As(err, &failed), "a session must return a *render.TemplateError, got %T", err)
	return outcome{Index: failed.Index, Code: failed.Code}
}

func secret(t *testing.T, s render.Session, data map[string][]byte, templates ...render.Template) outcome {
	t.Helper()
	rendered, labels, annotations, err := s.RenderSecret(data, templates)
	return outcomeOf(t, err, rendered, labels, annotations)
}

func manifest(t *testing.T, s render.Session, data map[string][]byte, templates ...render.Template) outcome {
	t.Helper()
	values, err := s.RenderManifest(data, templates)
	return outcomeOf(t, err, values)
}

func values(text string) render.Template {
	return render.Template{Text: text, Target: render.TargetData, Key: "k", TemplateAs: render.Values}
}

// TestSessionErrorsShowNoData checks every renderer: whatever a template, a rewrite or a key
// filter does with a secret value, the error of the session shows none of it.
func TestSessionErrorsShowNoData(t *testing.T) {
	const canary = "CANARYs3cr3t"
	data := map[string][]byte{"key": []byte(canary)}
	quoting := `{{ mustToDate "2006-01-02" .key }}` // Go quotes the text that it cannot read as a date
	calls := map[string]func(render.Session) error{
		"a function quotes its argument": func(s render.Session) error {
			_, _, _, err := s.RenderSecret(data, []render.Template{values(quoting)})
			return err
		},
		"a template does not parse": func(s render.Session) error {
			_, _, _, err := s.RenderSecret(data, []render.Template{values("{{ " + canary + " }}")})
			return err
		},
		"an output is no YAML": func(s render.Session) error {
			_, err := s.RenderManifest(data, []render.Template{{Text: "{{ .key }}: [", Target: "spec", TemplateAs: render.KeysAndValues}})
			return err
		},
		"a transform quotes its key": func(s render.Session) error {
			_, err := s.RewriteKeys([]string{canary}, []render.KeyRewrite{{Transform: &render.TransformRewrite{Template: `{{ mustToDate "2006-01-02" .value }}`}}})
			return err
		},
		"a rewrite regexp does not compile": func(s render.Session) error {
			_, err := s.RewriteKeys([]string{canary}, []render.KeyRewrite{{Regexp: &render.RegexpRewrite{Source: "(" + canary}}})
			return err
		},
		"a key filter does not compile": func(s render.Session) error {
			_, err := s.FilterKeys([]string{canary}, "("+canary)
			return err
		},
		"a merge reads a value that is no JSON": func(s render.Session) error {
			_, err := s.MergeSecretMap(data, render.MergeRewrite{})
			return err
		},
	}
	renderers := map[string]render.Renderer{
		"inline": inline.New("", "", time.Minute),
		"wasm":   limited(t, Options{Timeout: time.Minute, Slots: 1}),
	}
	for rendererName, renderer := range renderers {
		for name, call := range calls {
			t.Run(rendererName+" "+name, func(t *testing.T) {
				s := renderer.Open(t.Context())
				defer s.Close()
				err := call(s)
				require.Error(t, err)
				for cause := err; cause != nil; cause = errors.Unwrap(cause) {
					assert.NotContains(t, fmt.Sprintf("%v %+v %#v", cause, cause, cause), canary)
				}
			})
		}
	}
}

// TestConformance holds the wasm renderer to the output and the codes of inline, call by call.
func TestConformance(t *testing.T) {
	data := map[string][]byte{
		"user":   []byte("admin"),
		"binary": {0xff, 0xfe, 0x00, 0x01},
		"json":   []byte(`{"a":"1","b":{"c":true}}`),
		"yaml":   []byte("replicas: 3\nnames: [a, b]\nenabled: true\nratio: 0.5\n"),
		"big":    []byte(strings.Repeat("x", 600<<10)),
	}
	keys := []string{"db-user", "db-pass", "tls.crt", ""}
	labels := render.Template{Text: "{{ .user }}", Target: render.TargetLabels, Key: "owner", TemplateAs: render.Values}
	entries := render.Template{Text: "a: {{ .user }}\nb: 2\nc: true\n", Target: render.TargetAnnotations, TemplateAs: render.KeysAndValues}
	path := func(text string, as render.TemplateAs) render.Template {
		return render.Template{Text: text, Target: "spec.Mixed.case", Key: "k", TemplateAs: as}
	}

	calls := map[string]func(*testing.T, render.Session) outcome{
		"filter": func(t *testing.T, s render.Session) outcome {
			out, err := s.FilterKeys(keys, "^db-")
			return outcomeOf(t, err, out)
		},
		"filter without regexp": func(t *testing.T, s render.Session) outcome {
			out, err := s.FilterKeys(keys, "")
			return outcomeOf(t, err, out)
		},
		"filter without keys": func(t *testing.T, s render.Session) outcome {
			out, err := s.FilterKeys(nil, "a")
			return outcomeOf(t, err, out)
		},
		"filter with a broken regexp": func(t *testing.T, s render.Session) outcome {
			out, err := s.FilterKeys(keys, "(")
			return outcomeOf(t, err, out)
		},
		"rewrite": func(t *testing.T, s render.Session) outcome {
			out, err := s.RewriteKeys(keys, []render.KeyRewrite{
				{Regexp: &render.RegexpRewrite{Source: "^db-(.*)$", Target: "database/$1"}},
				{Transform: &render.TransformRewrite{Template: "{{ .value | upper }}"}},
			})
			return outcomeOf(t, err, out)
		},
		"rewrite without rewrites": func(t *testing.T, s render.Session) outcome {
			out, err := s.RewriteKeys(keys, nil)
			return outcomeOf(t, err, out)
		},
		"rewrite with a broken regexp, second": func(t *testing.T, s render.Session) outcome {
			out, err := s.RewriteKeys(keys, []render.KeyRewrite{
				{Regexp: &render.RegexpRewrite{Source: "a", Target: "b"}},
				{Regexp: &render.RegexpRewrite{Source: "(", Target: "b"}},
			})
			return outcomeOf(t, err, out)
		},
		"rewrite with a broken transform": func(t *testing.T, s render.Session) outcome {
			out, err := s.RewriteKeys(keys, []render.KeyRewrite{{Transform: &render.TransformRewrite{Template: "{{ .value"}}})
			return outcomeOf(t, err, out)
		},
		"rewrite with a failing transform": func(t *testing.T, s render.Session) outcome {
			out, err := s.RewriteKeys(keys, []render.KeyRewrite{{Transform: &render.TransformRewrite{Template: `{{ fail "no" }}`}}})
			return outcomeOf(t, err, out)
		},
		"rewrite past the limit": func(t *testing.T, s render.Session) outcome {
			out, err := s.RewriteKeys(keys, []render.KeyRewrite{{Regexp: &render.RegexpRewrite{Source: "", Target: strings.Repeat("x", 1<<20)}}})
			return outcomeOf(t, err, out)
		},
		"merge extract": func(t *testing.T, s render.Session) outcome {
			out, err := s.MergeSecretMap(map[string][]byte{"one": data["json"], "two": []byte(`{"d":[1,2]}`)}, render.MergeRewrite{})
			return outcomeOf(t, err, out)
		},
		"merge into": func(t *testing.T, s render.Session) outcome {
			out, err := s.MergeSecretMap(map[string][]byte{"one": data["json"], "two": []byte(`{"a":"2"}`)},
				render.MergeRewrite{Into: "all", Strategy: "JSON", ConflictPolicy: "Ignore", Priority: []string{"one", "none"}, PriorityPolicy: "IgnoreNotFound"})
			return outcomeOf(t, err, out)
		},
		"merge with a conflict": func(t *testing.T, s render.Session) outcome {
			out, err := s.MergeSecretMap(map[string][]byte{"one": data["json"], "two": data["json"]}, render.MergeRewrite{})
			return outcomeOf(t, err, out)
		},
		"merge of a value that is no JSON": func(t *testing.T, s render.Session) outcome {
			out, err := s.MergeSecretMap(map[string][]byte{"one": data["binary"]}, render.MergeRewrite{})
			return outcomeOf(t, err, out)
		},
		"secret without templates": func(t *testing.T, s render.Session) outcome { return secret(t, s, data) },
		"secret on every target": func(t *testing.T, s render.Session) outcome {
			return secret(t, s, data, values("{{ .user | upper }}"), labels, entries)
		},
		"secret keeps bytes that are no text": func(t *testing.T, s render.Session) outcome {
			return secret(t, s, data, values("{{ .binary }}"), values("{{ .binary | b64enc }}"))
		},
		"secret decodes": func(t *testing.T, s render.Session) outcome {
			return secret(t, s, data, render.Template{Text: "{{ .binary | b64enc }}", Key: "k", TemplateAs: render.Values, Decoding: "Base64"})
		},
		"secret that does not decode": func(t *testing.T, s render.Session) outcome {
			return secret(t, s, data, values("fine"), render.Template{Text: "!", Key: "k", TemplateAs: render.Values, Decoding: "Base64"})
		},
		"secret with a function of the controller": func(t *testing.T, s render.Session) outcome {
			return secret(t, s, data, values(`{{ derivePassword 1 "long" "password" "user" "example.com" }}`))
		},
		"secret in a time zone": func(t *testing.T, s render.Session) outcome {
			// The sandbox reads the zone from the data it embeds, the controller from its file system.
			return secret(t, s, data, values(`{{ dateInZone "2006-01-02 15:04 MST" (toDate "2006-01-02 15:04 -0700" "2024-07-01 12:00 +0000") "Europe/Zurich" }}`))
		},
		"secret that does not parse, second": func(t *testing.T, s render.Session) outcome {
			return secret(t, s, data, values("fine"), values("{{ .user"))
		},
		"secret that reads a missing key": func(t *testing.T, s render.Session) outcome {
			return secret(t, s, data, values("{{ .missing }}"))
		},
		"secret past the limit of one output": func(t *testing.T, s render.Session) outcome {
			return secret(t, s, data, values("{{ .big }}{{ .big }}"))
		},
		"secret past the limit of all outputs": func(t *testing.T, s render.Session) outcome {
			big := values("{{ .big }}")
			return secret(t, s, data, big, big, big, big, big, big)
		},
		"secret that writes no YAML": func(t *testing.T, s render.Session) outcome {
			return secret(t, s, data, render.Template{Text: "a: [", TemplateAs: render.KeysAndValues})
		},
		"secret on an unknown target": func(t *testing.T, s render.Session) outcome {
			return secret(t, s, data, render.Template{Text: "x", Target: "spec.x", Key: "k", TemplateAs: render.Values})
		},
		"secret with an unknown templateAs": func(t *testing.T, s render.Session) outcome {
			return secret(t, s, data, render.Template{Text: "x", Key: "k", TemplateAs: "Both"})
		},
		"manifest without templates": func(t *testing.T, s render.Session) outcome { return manifest(t, s, data) },
		"manifest on text targets": func(t *testing.T, s render.Session) outcome {
			return manifest(t, s, data, values("{{ .user }}"), labels, entries)
		},
		"manifest keeps the YAML types": func(t *testing.T, s render.Session) outcome {
			return manifest(t, s, data, path("{{ .yaml }}", render.Values), path("{{ .yaml }}", render.KeysAndValues), path("42", render.Values), path("a: [", render.Values))
		},
		"manifest that reads a missing key, second": func(t *testing.T, s render.Session) outcome {
			return manifest(t, s, data, path("fine", render.Values), path("{{ .missing }}", render.Values))
		},
		"manifest that writes no YAML": func(t *testing.T, s render.Session) outcome {
			return manifest(t, s, data, path("a: [", render.KeysAndValues))
		},
		"manifest with aliases": func(t *testing.T, s render.Session) outcome {
			return manifest(t, s, data, path("base: &b {image: nginx}\nweb: *b\n", render.KeysAndValues))
		},
		// 1 KiB under an anchor and 2000 aliases of 5 bytes: about 11 KiB of text for 2 MiB of value.
		"manifest that its aliases expand past the limit of one output": func(t *testing.T, s render.Session) outcome {
			return manifest(t, s, data, path("- &a "+strings.Repeat("x", 1<<10)+"\n"+strings.Repeat("- *a\n", 2000), render.KeysAndValues))
		},
		"secret that its aliases expand past the limit of one output": func(t *testing.T, s render.Session) outcome {
			return secret(t, s, data, render.Template{Text: "a: &a " + strings.Repeat("x", 1<<10) + "\n" + strings.Repeat("k: *a\n", 2000), TemplateAs: render.KeysAndValues})
		},
	}

	for _, delimiters := range [][2]string{{"", ""}, {"<<", ">>"}} {
		reference := inline.New(delimiters[0], delimiters[1], time.Minute)
		sandboxed := limited(t, Options{LeftDelim: delimiters[0], RightDelim: delimiters[1], Timeout: time.Minute, Slots: 1})
		for name, call := range calls {
			t.Run(name+" "+delimiters[0], func(t *testing.T) {
				want, got := reference.Open(t.Context()), sandboxed.Open(t.Context())
				defer want.Close()
				defer got.Close()
				// Twice: the second call runs in a sandbox that already served one.
				assert.Equal(t, call(t, want), call(t, got))
				assert.Equal(t, call(t, want), call(t, got))
			})
		}
	}

	t.Run("delimiters apply to templates and not to transforms", func(t *testing.T) {
		s := limited(t, Options{LeftDelim: "<<", RightDelim: ">>", Slots: 1}).Open(t.Context())
		defer s.Close()
		out := secret(t, s, data, values("<< .user >> {{ .user }}"))
		assert.Equal(t, render.TemplatedData{"k": []byte("admin {{ .user }}")}, out.Values[0])
		rewritten, err := s.RewriteKeys([]string{"a"}, []render.KeyRewrite{{Transform: &render.TransformRewrite{Template: "{{ .value }}<< .value >>"}}})
		require.NoError(t, err)
		assert.Equal(t, render.RewrittenKeys{"a<< .value >>"}, rewritten)
	})

	t.Run("the sandbox takes its local time zone from TZ", func(t *testing.T) {
		t.Setenv("TZ", "Asia/Tokyo")
		s := limited(t, Options{Slots: 1}).Open(t.Context())
		defer s.Close()
		out := secret(t, s, data, values(`{{ now | date "MST" }}`))
		assert.Equal(t, render.TemplatedData{"k": []byte("JST")}, out.Values[0])
	})

	t.Run("a manifest value carries the target and the key of its template", func(t *testing.T) {
		s := limited(t, Options{Slots: 1}).Open(t.Context())
		defer s.Close()
		got, err := s.RenderManifest(data, []render.Template{path("{{ .yaml }}", render.Values), labels})
		require.NoError(t, err)
		assert.Equal(t, render.TemplatedManifest{
			{Target: "spec.Mixed.case", Key: "k", Value: map[string]any{"replicas": int64(3), "names": []any{"a", "b"}, "enabled": true, "ratio": 0.5}},
			{Target: render.TargetLabels, Key: "owner", Value: "admin"},
		}, got)
	})
}

// TestConformanceOnDocsExamples renders the examples of the docs on both renderers, each
// file as one template: as a value, as a map of entries and on a path of a Manifest.
// testdata/snippets holds a symbolic link to every YAML file of docs/snippets that holds a
// template.
func TestConformanceOnDocsExamples(t *testing.T) {
	fixtures, err := filepath.Glob("testdata/snippets/*")
	require.NoError(t, err)
	require.NotEmpty(t, fixtures)
	nameInText := regexp.MustCompile(`\.([A-Za-z_][A-Za-z0-9_]*)|"([^"\s]+)"`)

	reference := inline.New("", "", time.Minute)
	sandboxed := limited(t, Options{Timeout: time.Minute, Slots: 1})
	rendered, random := 0, 0
	for _, fixture := range fixtures {
		content, err := os.ReadFile(fixture)
		require.NoError(t, err)
		text := string(content)
		// A checkout without symbolic links holds the path of the snippet instead of its text.
		require.Contains(t, text, "{{", "fixture: %s", fixture)
		// Give the template a value for every name it could read.
		data := map[string][]byte{}
		for _, name := range nameInText.FindAllStringSubmatch(text, -1) {
			data[name[1]+name[2]] = []byte("value-of-" + name[1] + name[2])
		}
		forms := []func(*testing.T, render.Session) outcome{
			func(t *testing.T, s render.Session) outcome { return secret(t, s, data, values(text)) },
			func(t *testing.T, s render.Session) outcome {
				return secret(t, s, data, render.Template{Text: text, TemplateAs: render.KeysAndValues})
			},
			func(t *testing.T, s render.Session) outcome {
				return manifest(t, s, data, render.Template{Text: text, Target: "spec.x", Key: "k", TemplateAs: render.Values})
			},
		}
		want, again, got := reference.Open(t.Context()), reference.Open(t.Context()), sandboxed.Open(t.Context())
		for _, form := range forms {
			expected, sandbox := form(t, want), form(t, got)
			if !assert.ObjectsAreEqual(expected, form(t, again)) {
				// The template draws a random value or reads the clock: only its code can match.
				random++
				expected.Values, sandbox.Values = nil, nil
			}
			if expected.Code == 0 {
				rendered++
			}
			assert.Equal(t, expected, sandbox, "fixture: %s", fixture)
		}
		want.Close()
		again.Close()
		got.Close()
	}
	t.Logf("%d files in 3 forms: %d renders succeeded, %d gave a random output", len(fixtures), rendered, random)
	assert.Positive(t, rendered, "no example rendered: the generated data no longer fits the templates")
}

// TestControllerSideFunctions checks the three functions that run outside the sandbox by what
// they return: their results are random, so no other renderer can confirm them.
func TestControllerSideFunctions(t *testing.T) {
	s := limited(t, Options{Timeout: time.Minute, Slots: 1}).Open(t.Context())
	defer s.Close()

	out := secret(t, s, nil, values(`{{ genPrivateKey "rsa" }}`))
	require.Zero(t, out.Code)
	block, _ := pem.Decode(out.Values[0].(render.TemplatedData)["k"])
	require.NotNil(t, block)
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	require.NoError(t, err)
	assert.Equal(t, 4096, key.N.BitLen())

	out = secret(t, s, nil, values(`{{ genPrivateKey "dsa" }}`))
	require.Zero(t, out.Code)
	block, _ = pem.Decode(out.Values[0].(render.TemplatedData)["k"])
	require.NotNil(t, block)
	assert.Equal(t, "DSA PRIVATE KEY", block.Type)

	out = secret(t, s, nil, values(`{{ (genSelfSignedCert "example.com" nil nil 1).Cert }}`))
	require.Zero(t, out.Code)
	block, _ = pem.Decode(out.Values[0].(render.TemplatedData)["k"])
	require.NotNil(t, block)
	certificate, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)
	assert.Equal(t, "example.com", certificate.Subject.CommonName)
}

func TestOptionsAreChecked(t *testing.T) {
	for name, options := range map[string]Options{
		"no slot":         {Slots: 0, MemoryMiB: 32},
		"too little room": {Slots: 1, MemoryMiB: MinMemoryMiB - 1},
		"too much room":   {Slots: 1, MemoryMiB: MaxMemoryMiB + 1},
	} {
		_, err := New(t.Context(), options)
		assert.Error(t, err, name)
	}
}

func TestSessionWithoutCallTakesNoSlot(t *testing.T) {
	r := limited(t, Options{Slots: 1})
	s := r.Open(t.Context())
	assert.Empty(t, r.slots)
	s.Close()
	s.Close()
	assert.Empty(t, r.slots)

	_, err := s.FilterKeys(nil, "")
	assert.Equal(t, tpldiag.Crashed, outcomeOf(t, err).Code, "a closed session serves nothing")
	assert.Empty(t, r.slots)
}

// TestSessionsWaitForASlot checks that a session holds its slot from its first call to Close,
// and that the time another session waits for that slot is not taken from its budget.
func TestSessionsWaitForASlot(t *testing.T) {
	const budget = 2 * time.Second
	r := limited(t, Options{Slots: 1, Timeout: budget})

	holder := r.Open(t.Context())
	require.Zero(t, secret(t, holder, nil, values("x")).Code)
	require.Len(t, r.slots, 1)

	// The holder outlives its own budget: its sandbox ends, and its slot is free at the deadline.
	waiter := r.Open(t.Context())
	defer waiter.Close()
	start := time.Now()
	require.Zero(t, secret(t, waiter, nil, values("x")).Code, "the wait must not consume the budget")
	assert.GreaterOrEqual(t, time.Since(start), budget/2, "the waiter must have waited for the holder's slot")

	assert.Equal(t, tpldiag.TimeBudget, secret(t, holder, nil, values("x")).Code)
	holder.Close()
}

func TestWaitingSessionEndsWithItsContext(t *testing.T) {
	r := limited(t, Options{Slots: 1})
	holder := r.Open(t.Context())
	defer holder.Close()
	require.Zero(t, secret(t, holder, nil, values("x")).Code)

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	waiter := r.Open(ctx)
	defer waiter.Close()
	assert.Equal(t, tpldiag.Crashed, secret(t, waiter, nil, values("x")).Code)
	assert.Len(t, r.slots, 1, "the waiter never had a slot to free")
}

// TestDeadlineStopsARunningTemplate uses bcrypt, which is slow by design: 1000 hashes take
// minutes, and the sandbox must not finish them.
func TestDeadlineStopsARunningTemplate(t *testing.T) {
	r := limited(t, Options{Slots: 1, Timeout: 300 * time.Millisecond})
	s := r.Open(t.Context())
	start := time.Now()
	out := secret(t, s, nil, values(`{{ range until 1000 }}{{ bcrypt "password" }}{{ end }}`))
	assert.Equal(t, tpldiag.TimeBudget, out.Code)
	assert.Equal(t, render.NoIndex, out.Index, "a renderer cannot tell which template was running")
	assert.Less(t, time.Since(start), 30*time.Second)
	assert.Empty(t, r.slots, "the slot is free before Close")
	assert.Equal(t, tpldiag.TimeBudget, secret(t, s, nil, values("x")).Code, "the session stays failed")
	s.Close()

	next := r.Open(t.Context())
	defer next.Close()
	assert.Zero(t, secret(t, next, nil, values("x")).Code, "the renderer serves the next session")
}

func TestMemoryCapStopsATemplate(t *testing.T) {
	// The least memory the flag accepts must start a sandbox and serve a small render.
	r := limited(t, Options{Slots: 1, Timeout: time.Minute, MemoryMiB: MinMemoryMiB})
	small := r.Open(t.Context())
	require.Zero(t, secret(t, small, nil, values("x")).Code)
	small.Close()

	s := r.Open(t.Context())
	// Doubles a text 30 times: 16 bytes become 16 GiB.
	out := secret(t, s, nil, values(`{{ $x := "aaaaaaaaaaaaaaaa" }}{{ range until 30 }}{{ $x = print $x $x }}{{ end }}{{ len $x }}`))
	assert.Equal(t, tpldiag.MemoryLimit, out.Code)
	assert.Equal(t, render.NoIndex, out.Index)
	assert.Empty(t, r.slots)
	s.Close()

	next := r.Open(t.Context())
	defer next.Close()
	assert.Zero(t, secret(t, next, nil, values("x")).Code, "the renderer serves the next session")
}

func TestSkipToMarker(t *testing.T) {
	// Noise, then the start of a marker, then a marker that begins at the byte that broke the first one.
	stream := "noise" + protocol.Marker[:5] + protocol.Marker + "rest"
	r := bufio.NewReader(strings.NewReader(stream))
	require.NoError(t, skipToMarker(r))
	rest, err := r.ReadString(0)
	assert.Equal(t, "rest", rest)
	assert.Error(t, err)

	assert.Error(t, skipToMarker(bufio.NewReader(strings.NewReader("only noise"+protocol.Marker[:5]))))
}

// TestSandboxProgramLinksNoKubernetesPackage keeps the sandbox program small: one Kubernetes
// package multiplies its size and the memory it needs to start.
func TestSandboxProgramLinksNoKubernetesPackage(t *testing.T) {
	list := exec.CommandContext(t.Context(), "go", "list", "-deps", "./guest")
	list.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	out, err := list.Output()
	require.NoError(t, err)
	packages := strings.Fields(string(out))
	require.Contains(t, packages, "github.com/external-secrets/external-secrets/runtime/template/v2/funcs")
	for _, pkg := range packages {
		assert.False(t, strings.HasPrefix(pkg, "k8s.io/") || strings.HasPrefix(pkg, "github.com/external-secrets/external-secrets/apis"), pkg)
	}
}
