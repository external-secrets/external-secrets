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

// Package render defines the one way to evaluate what a spec contains: templates, rewrites and
// key filters. It holds types and interfaces only. The code that runs lives in the engine
// (package funcs) and in the renderers (packages inline and wasm).
//
// The sandbox program of the wasm renderer links this package, so it must import no
// Kubernetes package: the argument types copy the API's fields one for one instead.
package render

import (
	"context"
	"errors"

	tpldiag "github.com/external-secrets/external-secrets/runtime/template/diagnostics"
)

// Renderer provides sessions. main builds one renderer and hands it to the reconcilers.
type Renderer interface {
	// Open returns a session. The context can end the session early, for example at shutdown.
	Open(ctx context.Context) Session
}

// Session evaluates everything that the spec of one object asks ESO to evaluate, during one
// reconcile. One goroutine uses it, one call at a time. Every method returns either its full
// result or one error, never both, and that error is a *TemplateError.
type Session interface {
	// FilterKeys returns the keys that the regexp matches, in the order given.
	FilterKeys(keys []string, matchRegexp string) (FilteredKeys, error)

	// RewriteKeys applies the rewrites in order. It returns one new key per key.
	RewriteKeys(keys []string, rewrites []KeyRewrite) (RewrittenKeys, error)

	// MergeSecretMap parses each value as a JSON object and merges their contents.
	MergeSecretMap(secretMap map[string][]byte, merge MergeRewrite) (MergedSecretMap, error)

	// RenderSecret evaluates each template once. It returns what they wrote, by target.
	RenderSecret(providerData map[string][]byte, templates []Template) (
		data TemplatedData, labels TemplatedLabels, annotations TemplatedAnnotations, err error)

	// RenderManifest does the same for a ConfigMap or a custom resource.
	// It returns one value per template, in template order.
	RenderManifest(providerData map[string][]byte, templates []Template) (TemplatedManifest, error)

	// Close frees what the session holds. The reconciler calls it before it writes. A second call does nothing.
	Close()
}

// The results of a session. Each has its own type, so that a caller cannot pass the labels
// where the annotations go.
type (
	// FilteredKeys holds the keys that a key filter matched.
	FilteredKeys []string
	// RewrittenKeys holds one new key per key that RewriteKeys received, in the same order.
	RewrittenKeys []string
	// MergedSecretMap holds the keys and values that a merge rewrite produced.
	MergedSecretMap map[string][]byte
	// TemplatedData goes to the data of a Secret.
	TemplatedData map[string][]byte
	// TemplatedLabels goes to metadata.labels.
	TemplatedLabels map[string]string
	// TemplatedAnnotations goes to metadata.annotations.
	TemplatedAnnotations map[string]string
	// TemplatedManifest holds one value per template, in template order.
	TemplatedManifest []TemplatedValue
)

// TemplateAs says how to read the output of a template. It copies the API's TemplateScope.
type TemplateAs string

const (
	// Values means that the output is one value, stored under the template's key.
	Values TemplateAs = "Values"
	// KeysAndValues means that the output is a YAML map, and each of its entries becomes one key.
	KeysAndValues TemplateAs = "KeysAndValues"
)

// Decoding is a valuesDecodingStrategy. It copies the API's ExternalSecretDecodingStrategy.
type Decoding string

// The well-known targets. A Manifest also accepts a path such as "spec.tls".
const (
	TargetData        = "Data"
	TargetLabels      = "Labels"
	TargetAnnotations = "Annotations"
)

// Template is one template of the spec, with its text loaded.
type Template struct {
	Text       string     // the template text
	Target     string     // "Data", "Labels", "Annotations", or a path such as "spec.tls" on a Manifest
	Key        string     // templateAs Values: the key that receives the output
	TemplateAs TemplateAs // Values: the output is one value. KeysAndValues: it is a YAML map of entries
	Decoding   Decoding   // valuesDecodingStrategy, applied to each value
}

// TemplatedValue is what one template rendered for a Manifest, and where it goes.
type TemplatedValue struct {
	Target string // copied from the template
	Key    string // copied from the template. Empty: Value is a map to merge into Target
	Value  any    // a string, or parsed YAML: a map, a list, a number or a bool
}

// KeyRewrite is one rewrite entry that renames keys. Exactly one field holds a value.
type KeyRewrite struct {
	Regexp    *RegexpRewrite    // rewrite[].regexp
	Transform *TransformRewrite // rewrite[].transform
}

// RegexpRewrite is rewrite[].regexp: it replaces what Source matches in each key with Target.
type RegexpRewrite struct {
	Source string
	Target string
}

// TransformRewrite is rewrite[].transform: a template that receives each key as .value.
type TransformRewrite struct {
	Template string
}

// MergeRewrite is rewrite[].merge, field for field.
type MergeRewrite struct {
	Into           string
	Priority       []string
	PriorityPolicy string
	ConflictPolicy string
	Strategy       string
}

// NoIndex is the index of a TemplateError that names no template: a renderer cannot always
// tell which one was running.
const NoIndex = -1

// TemplateError says which template or rewrite failed and why. It carries no text.
type TemplateError struct {
	Index int // position in templates or in rewrites, or NoIndex
	Code  tpldiag.Code
}

func (e *TemplateError) Error() string {
	return e.Code.Message()
}

// Failure returns the TemplateError that the error of a session holds. An error of any other
// type becomes one with the code Unknown: only a TemplateError is known to hold no text.
func Failure(err error) *TemplateError {
	if failed, ok := errors.AsType[*TemplateError](err); ok {
		return failed
	}
	return &TemplateError{Index: NoIndex, Code: tpldiag.Unknown}
}
