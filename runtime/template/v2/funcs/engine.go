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

// Package funcs is the template engine: ESO's function map, and the code that evaluates
// templates, rewrites and key filters and reads what they wrote. Only renderers import it.
//
// The wasm renderer compiles this package to WebAssembly, so it must import no Kubernetes
// package: one would multiply the size of the sandbox program and the memory it needs to start.
package funcs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"text/template"

	yamlnode "go.yaml.in/yaml/v3"
	"sigs.k8s.io/yaml"

	"github.com/external-secrets/external-secrets/runtime/decoding"
	"github.com/external-secrets/external-secrets/runtime/esutils/jsonvalue"
	tpldiag "github.com/external-secrets/external-secrets/runtime/template/diagnostics"
	"github.com/external-secrets/external-secrets/runtime/template/v2/render"
	"github.com/external-secrets/external-secrets/runtime/template/v2/sprig"
)

const (
	// MaxRenderBytes caps the outputs of one render together: 3 MiB (3 x 2^20 bytes), the
	// largest write the API server accepts by default.
	MaxRenderBytes = 3 << 20

	// MaxRewrittenKeysBytes is the total size of the keys that one rewrite may produce:
	// 1 MiB (2^20 bytes), the size limit of a Kubernetes Secret.
	MaxRewrittenKeysBytes = 1 << 20
)

var errOutputLimit = fmt.Errorf("template output exceeds %d bytes", sprig.MaxGeneratedBytes)

// Engine evaluates templates, rewrites and key filters. It keeps nothing between two calls.
type Engine struct {
	// LeftDelim and RightDelim delimit the actions of a target's templates. Empty means {{ and }}.
	// They do not apply to transform rewrites.
	LeftDelim, RightDelim string
}

// fail builds the only error the engine returns: an index and a code. It drops Go's error
// text entirely, because that text can quote data.
func fail(index int, code tpldiag.Code) error {
	return &render.TemplateError{Index: index, Code: code}
}

// ExecuteTemplate renders into a bounded buffer. The limit is per rendered value.
func ExecuteTemplate(t *template.Template, data any) ([]byte, error) {
	buf := &limitedBuffer{}
	if err := t.Execute(buf, data); err != nil {
		return nil, err
	}
	return buf.data.Bytes(), nil
}

type limitedBuffer struct{ data bytes.Buffer }

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if len(p) > sprig.MaxGeneratedBytes-b.data.Len() {
		return 0, errOutputLimit
	}
	return b.data.Write(p)
}

// execute runs one parsed template and says why it failed, if it did.
func (e Engine) newTemplate() *template.Template {
	return template.New("t").Option("missingkey=error").Funcs(tplFuncs).Delims(e.LeftDelim, e.RightDelim)
}

// namesTemplates says whether a template may define or call a named template. The three
// actions that do are spelled with these words, so a text without them cannot.
func namesTemplates(text string) bool {
	return strings.Contains(text, "define") || strings.Contains(text, "template") || strings.Contains(text, "block")
}

func execute(t *template.Template, data any) ([]byte, tpldiag.Code) {
	out, err := ExecuteTemplate(t, data)
	switch {
	case err == nil:
		return out, 0
	case errors.Is(err, errOutputLimit):
		return nil, tpldiag.OutputLimit
	default:
		return nil, tpldiag.Execute
	}
}

// FilterKeys returns the keys that the regexp matches, in the order given. An empty regexp matches every key.
func (e Engine) FilterKeys(keys []string, matchRegexp string) (render.FilteredKeys, error) {
	if matchRegexp == "" {
		return keys, nil
	}
	re, err := regexp.Compile(matchRegexp)
	if err != nil {
		return nil, fail(0, tpldiag.FilterRegexp)
	}
	matched := make([]string, 0, len(keys))
	for _, key := range keys {
		if re.MatchString(key) {
			matched = append(matched, key)
		}
	}
	return matched, nil
}

// RewriteKeys applies the rewrites in order, each on the output of the previous one.
// It returns one new key per key, in the same order.
func (e Engine) RewriteKeys(keys []string, rewrites []render.KeyRewrite) (render.RewrittenKeys, error) {
	out := slices.Clone(keys)
	for i, rewrite := range rewrites {
		apply, code := compileRewrite(rewrite)
		if code != 0 {
			return nil, fail(i, code)
		}
		for j, key := range out {
			if out[j], code = apply(key); code != 0 {
				return nil, fail(i, code)
			}
		}
	}
	return out, nil
}

// compileRewrite compiles the regexp or parses the template of one rewrite once, and returns
// the function that applies it to a key. Each rewrite has its own budget for the keys it returns.
func compileRewrite(rewrite render.KeyRewrite) (func(string) (string, tpldiag.Code), tpldiag.Code) {
	budget := MaxRewrittenKeysBytes
	switch {
	case rewrite.Regexp != nil:
		re, err := regexp.Compile(rewrite.Regexp.Source)
		if err != nil {
			return nil, tpldiag.RewriteRegexp
		}
		return func(key string) (string, tpldiag.Code) {
			return replaceKeyBounded(re, key, rewrite.Regexp.Target, &budget)
		}, 0
	case rewrite.Transform != nil:
		// No missingkey option and no custom delimiters: a transform keeps the behavior it always had.
		tmpl, err := template.New("transform").Funcs(tplFuncs).Parse(rewrite.Transform.Template)
		if err != nil {
			return nil, tpldiag.Parse
		}
		return func(key string) (string, tpldiag.Code) {
			result, code := execute(tmpl, map[string]string{"value": key})
			if code != 0 {
				return "", code
			}
			if budget -= len(result); budget < 0 {
				return "", tpldiag.OutputLimit
			}
			return string(result), 0
		}, 0
	default:
		return func(key string) (string, tpldiag.Code) { return key, 0 }, 0
	}
}

// replaceKeyBounded is re.ReplaceAllString(key, target), refused when the result could exceed
// what is left of budget. It takes the result out of budget.
//
// It refuses before building, from an upper bound of the result:
//
//	len(key)                    the parts of the key that no match covers
//	(len(key)+1) * len(target)  the target's own text, once per match; a key of n
//	                            bytes has at most n+1 matches (empty ones included)
//	count("$") * len(key)       each "$" in the target copies a part of its match;
//	                            matches do not overlap, so over all matches one "$"
//	                            copies at most len(key) bytes
//
// It is arithmetic on lengths, not a parser for the replacement syntax. It
// over-estimates, which is the safe direction.
func replaceKeyBounded(re *regexp.Regexp, key, target string, budget *int) (string, tpldiag.Code) {
	// shortcut: the products assume a 64-bit int (amd64, arm64, ppc64le), use int64 if a 32-bit build is added.
	worst := int64(len(key)) + (int64(len(key))+1)*int64(len(target)) + int64(strings.Count(target, "$"))*int64(len(key))
	if worst > int64(*budget) {
		return "", tpldiag.OutputLimit
	}
	out := re.ReplaceAllString(key, target)
	*budget -= len(out)
	return out, 0
}

// MergeSecretMap parses each value as a JSON object and merges their contents.
func (e Engine) MergeSecretMap(secretMap map[string][]byte, merge render.MergeRewrite) (render.MergedSecretMap, error) {
	out, err := mergeSecretMap(secretMap, merge)
	if err != nil {
		return nil, fail(0, tpldiag.RewriteMerge)
	}
	return out, nil
}

func mergeSecretMap(in map[string][]byte, merge render.MergeRewrite) (map[string][]byte, error) {
	merged := make(map[string]any)
	conflict := false

	// Keys in alphabetical order, then the priority keys in the order the spec gives them:
	// a later key wins.
	keys := slices.DeleteFunc(slices.Sorted(maps.Keys(in)), func(k string) bool { return slices.Contains(merge.Priority, k) })
	for _, key := range append(keys, merge.Priority...) {
		value, exists := in[key]
		if !exists {
			if merge.PriorityPolicy == "IgnoreNotFound" {
				continue
			}
			return nil, errors.New("priority key not found")
		}
		var object map[string]any
		if err := json.Unmarshal(value, &object); err != nil {
			return nil, err
		}
		for k, v := range object {
			if _, ok := merged[k]; ok {
				conflict = true
			}
			merged[k] = v
		}
	}
	if conflict && merge.ConflictPolicy != "Ignore" {
		return nil, errors.New("conflicting keys")
	}

	out := make(map[string][]byte)
	switch merge.Strategy {
	case "Extract", "":
		for k, v := range merged {
			value, err := jsonvalue.Bytes(v)
			if err != nil {
				return nil, err
			}
			out[k] = value
		}
	case "JSON":
		if merge.Into == "" {
			return nil, errors.New("missing into")
		}
		value, err := jsonvalue.Marshal(merged)
		if err != nil {
			return nil, err
		}
		maps.Copy(out, in)
		out[merge.Into] = value
	}
	return out, nil
}

// run evaluates each template once, in order, and hands each output to emit. It parses each
// distinct text once and converts the provider data once, so its cost grows linearly with the
// number of templates. It stops at the first failure.
func (e Engine) run(ctx context.Context, providerData map[string][]byte, templates []render.Template, emit func(t render.Template, out []byte) (int, tpldiag.Code)) error {
	data := make(map[string]string, len(providerData))
	for k, v := range providerData {
		data[k] = string(v)
	}

	// Giving a template its functions costs far more than parsing a short one, so the
	// templates of one render share one table of functions: see BenchmarkRender.
	var shared *template.Template
	parsed := make(map[string]*template.Template)
	total := 0
	for i, t := range templates {
		// Go cannot stop a goroutine: between two templates is the only place to check.
		if ctx.Err() != nil {
			return fail(render.NoIndex, tpldiag.TimeBudget)
		}
		tmpl, ok := parsed[t.Text]
		if !ok {
			// Templates that share their functions share their named templates too. One that
			// may define or call a named template therefore keeps a table of its own.
			switch {
			case namesTemplates(t.Text):
				tmpl = e.newTemplate()
			case shared == nil:
				shared = e.newTemplate()
				tmpl = shared
			default:
				tmpl = shared.New("t")
			}
			var err error
			if tmpl, err = tmpl.Parse(t.Text); err != nil {
				return fail(i, tpldiag.Parse)
			}
			parsed[t.Text] = tmpl
		}
		out, code := execute(tmpl, data)
		if code != 0 {
			return fail(i, code)
		}
		// An output with YAML aliases costs what they expand it to. Any other costs its text.
		expanded, code := emit(t, out)
		if code != 0 {
			return fail(i, code)
		}
		if total += max(expanded, len(out)); total > MaxRenderBytes {
			return fail(i, tpldiag.OutputLimit)
		}
	}
	return nil
}

// entries reads the output of one template for a target that holds text, and hands each
// decoded entry to set.
func entries(t render.Template, out []byte, set func(key string, value []byte)) (int, tpldiag.Code) {
	switch t.TemplateAs {
	case render.Values:
		value, err := decoding.Decode(t.Decoding, out)
		if err != nil {
			return 0, tpldiag.Decode
		}
		set(t.Key, value)
		return 0, 0
	case render.KeysAndValues:
		expanded, code := yamlSize(out)
		if code != 0 {
			return 0, code
		}
		// A map of strings as destination makes the YAML parser turn numbers and booleans into text.
		src := make(map[string]string)
		if err := yaml.Unmarshal(out, &src); err != nil {
			return 0, tpldiag.YAML
		}
		for k, v := range src {
			value, err := decoding.Decode(t.Decoding, []byte(v))
			if err != nil {
				return 0, tpldiag.Decode
			}
			set(k, value)
		}
		return expanded, 0
	default:
		return 0, tpldiag.InvalidScope
	}
}

// yamlSize returns what the aliases of a YAML document expand it to, in bytes, or 0 for a
// document that cannot hold an alias: an alias needs an anchor, so a text without "&" or
// without "*" costs no parse here. Reading an output repeats the value of an anchor for every
// alias, so a document of a few kilobytes can become gigabytes.
func yamlSize(doc []byte) (int, tpldiag.Code) {
	if bytes.IndexByte(doc, '&') < 0 || bytes.IndexByte(doc, '*') < 0 {
		return 0, 0
	}
	// A node tree keeps an alias as a pointer to its anchor, so measuring expands nothing.
	var root yamlnode.Node
	if err := yamlnode.Unmarshal(doc, &root); err != nil {
		return 0, tpldiag.YAML
	}
	// The text, plus what each alias adds to it: a document without alias costs its text.
	size := len(doc) + aliasedSize(&root, map[*yamlnode.Node]int{})
	if size > sprig.MaxGeneratedBytes {
		return 0, tpldiag.OutputLimit
	}
	return size, 0
}

// aliasedSize adds up the sizes of the anchors that the aliases under a node name. Like
// expandedSize, it stops growing just above the cap of one output, so that it cannot
// overflow: nested aliases multiply.
func aliasedSize(n *yamlnode.Node, sizes map[*yamlnode.Node]int) int {
	if n.Kind == yamlnode.AliasNode {
		return expandedSize(n.Alias, sizes)
	}
	size := 0
	for _, child := range n.Content {
		if size += aliasedSize(child, sizes); size > sprig.MaxGeneratedBytes {
			return sprig.MaxGeneratedBytes + 1
		}
	}
	return size
}

// expandedSize returns the size of a node once its aliases are written out: one byte for
// each node, plus the text of each scalar.
func expandedSize(n *yamlnode.Node, sizes map[*yamlnode.Node]int) int {
	if n.Kind == yamlnode.AliasNode {
		return expandedSize(n.Alias, sizes)
	}
	if n.Kind == yamlnode.ScalarNode {
		return len(n.Value) + 1
	}
	// Each map or list is measured once, however many aliases name it. One that is still
	// being measured contains itself, and counts as too large.
	if size, ok := sizes[n]; ok {
		return size
	}
	sizes[n] = sprig.MaxGeneratedBytes + 1
	size := 1
	for _, child := range n.Content {
		if size += expandedSize(child, sizes); size > sprig.MaxGeneratedBytes {
			return sprig.MaxGeneratedBytes + 1
		}
	}
	sizes[n] = size
	return size
}

// RenderSecret evaluates each template once and files what they wrote under data, labels or
// annotations. A later template overwrites an earlier one on the same key.
func (e Engine) RenderSecret(ctx context.Context, providerData map[string][]byte, templates []render.Template) (
	render.TemplatedData, render.TemplatedLabels, render.TemplatedAnnotations, error) {
	data, labels, annotations := render.TemplatedData{}, render.TemplatedLabels{}, render.TemplatedAnnotations{}
	err := e.run(ctx, providerData, templates, func(t render.Template, out []byte) (int, tpldiag.Code) {
		switch strings.ToLower(t.Target) {
		case "data", "":
			return entries(t, out, func(k string, v []byte) { data[k] = v })
		case "labels":
			return entries(t, out, func(k string, v []byte) { labels[k] = string(v) })
		case "annotations":
			return entries(t, out, func(k string, v []byte) { annotations[k] = string(v) })
		default:
			return 0, tpldiag.InvalidTarget
		}
	})
	if err != nil {
		return nil, nil, nil, err
	}
	return data, labels, annotations, nil
}

// RenderManifest evaluates each template once and returns one value per template, in
// template order, each as JSON: a string, or the parsed YAML of the output.
//
// JSON is what crosses the sandbox boundary, and YAML aliases are expanded by then, so the
// one who decodes a value pays in proportion to its size.
func (e Engine) RenderManifest(ctx context.Context, providerData map[string][]byte, templates []render.Template) ([]json.RawMessage, error) {
	values := make([]json.RawMessage, 0, len(templates))
	err := e.run(ctx, providerData, templates, func(t render.Template, out []byte) (int, tpldiag.Code) {
		value, expanded, code := manifestValue(t, out)
		values = append(values, value)
		return expanded, code
	})
	if err != nil {
		return nil, err
	}
	return values, nil
}

// holdsText says whether a Manifest target holds text values, as the data, the labels and the
// annotations do. Any other target is a path, and its values keep their YAML type.
func holdsText(target string) bool {
	switch strings.ToLower(target) {
	case "data", "labels", "annotations", "":
		return true
	}
	// The two paths that spell the labels and the annotations. A path keeps its letter case.
	return target == "metadata.labels" || target == "metadata.annotations"
}

func manifestValue(t render.Template, out []byte) (json.RawMessage, int, tpldiag.Code) {
	if holdsText(t.Target) {
		texts := make(map[string]string)
		expanded, code := entries(t, out, func(k string, v []byte) { texts[k] = string(v) })
		if code != 0 {
			return nil, 0, code
		}
		var value any = texts
		if t.TemplateAs == render.Values {
			value = texts[t.Key]
		}
		raw, code := marshal(value)
		return raw, expanded, code
	}

	switch t.TemplateAs {
	case render.Values:
		value, err := decoding.Decode(t.Decoding, out)
		if err != nil {
			return nil, 0, tpldiag.Decode
		}
		expanded, code := yamlSize(value)
		if code == tpldiag.OutputLimit {
			return nil, 0, code
		}
		// A value that is no YAML stays the text it is.
		if code == 0 {
			if parsed, err := yaml.YAMLToJSON(value); err == nil {
				return parsed, expanded, 0
			}
		}
		text, code := marshal(string(value))
		return text, 0, code
	case render.KeysAndValues:
		expanded, code := yamlSize(out)
		if code != 0 {
			return nil, 0, code
		}
		parsed, err := yaml.YAMLToJSON(out)
		if err != nil {
			return nil, 0, tpldiag.YAML
		}
		return parsed, expanded, 0
	default:
		return nil, 0, tpldiag.InvalidScope
	}
}

func marshal(v any) (json.RawMessage, tpldiag.Code) {
	out, err := json.Marshal(v)
	if err != nil {
		return nil, tpldiag.YAML
	}
	return out, 0
}
