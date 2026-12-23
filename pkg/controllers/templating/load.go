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

package templating

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"text/template"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	ctrlutil "github.com/external-secrets/external-secrets/pkg/controllers/util"
	tpldiag "github.com/external-secrets/external-secrets/runtime/template/diagnostics"
	"github.com/external-secrets/external-secrets/runtime/template/v2/funcs"
	"github.com/external-secrets/external-secrets/runtime/template/v2/render"
)

// SourceReader reads the objects that hold template text. It hides where they come from: the
// Kubernetes API in the controllers, files in esoctl, a fake in tests.
type SourceReader interface {
	ConfigMap(ctx context.Context, namespace, name string) (*corev1.ConfigMap, error)
	Secret(ctx context.Context, namespace, name string) (*corev1.Secret, error)
}

// KubeReader reads template sources from the Kubernetes API.
type KubeReader struct{ Client client.Reader }

// ConfigMap reads one ConfigMap.
func (r KubeReader) ConfigMap(ctx context.Context, namespace, name string) (*corev1.ConfigMap, error) {
	var configMap corev1.ConfigMap
	return &configMap, r.Client.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &configMap)
}

// Secret reads one Secret.
func (r KubeReader) Secret(ctx context.Context, namespace, name string) (*corev1.Secret, error) {
	var secret corev1.Secret
	return &secret, r.Client.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &secret)
}

// onceReader reads each object once, so that many items of one ConfigMap cost one read.
type onceReader struct {
	SourceReader
	configMaps map[types.NamespacedName]*corev1.ConfigMap
	secrets    map[types.NamespacedName]*corev1.Secret
}

func (r *onceReader) ConfigMap(ctx context.Context, namespace, name string) (*corev1.ConfigMap, error) {
	key := types.NamespacedName{Namespace: namespace, Name: name}
	if configMap, ok := r.configMaps[key]; ok {
		return configMap, nil
	}
	configMap, err := r.SourceReader.ConfigMap(ctx, namespace, name)
	if err == nil {
		r.configMaps[key] = configMap
	}
	return configMap, err
}

func (r *onceReader) Secret(ctx context.Context, namespace, name string) (*corev1.Secret, error) {
	key := types.NamespacedName{Namespace: namespace, Name: name}
	if secret, ok := r.secrets[key]; ok {
		return secret, nil
	}
	secret, err := r.SourceReader.Secret(ctx, namespace, name)
	if err == nil {
		r.secrets[key] = secret
	}
	return secret, err
}

// ErrSourceKeyMissing reports a ConfigMap or a Secret that exists and lacks the key that the spec names.
var ErrSourceKeyMissing = errors.New("the object that holds the template has no such key")

// TemplateSource loads one template text and says where the spec declares it.
type TemplateSource interface {
	// Text loads the template text.
	Text(ctx context.Context, reader SourceReader) (string, error)
	// SpecPath is the place in the spec that declares the template.
	SpecPath() string
	// Public says whether the spec itself holds the text. Any other template is sensitive:
	// ESO publishes nothing about it but the code of its failure.
	Public() bool
}

// StaticSource is a template that the spec holds: an inline entry or a literal.
type StaticSource struct{ Path, Value string }

// Text returns the text that the spec holds.
func (s StaticSource) Text(context.Context, SourceReader) (string, error) { return s.Value, nil }

// SpecPath is the place in the spec that holds the text.
func (s StaticSource) SpecPath() string { return s.Path }

// Public is true: the spec shows the text.
func (s StaticSource) Public() bool { return true }

// ConfigMapKeySource is a template that one key of a ConfigMap holds.
type ConfigMapKeySource struct{ Path, Namespace, Name, Key string }

// Text reads the key of the ConfigMap.
func (s ConfigMapKeySource) Text(ctx context.Context, reader SourceReader) (string, error) {
	configMap, err := reader.ConfigMap(ctx, s.Namespace, s.Name)
	if err != nil {
		return "", err
	}
	text, ok := configMap.Data[s.Key]
	if !ok {
		return "", ErrSourceKeyMissing
	}
	return text, nil
}

// SpecPath is the templateFrom item that names the key.
func (s ConfigMapKeySource) SpecPath() string { return s.Path }

// Public is false: the spec names the key and does not show its content.
func (s ConfigMapKeySource) Public() bool { return false }

// SecretKeySource is a template that one key of a Secret holds.
type SecretKeySource struct{ Path, Namespace, Name, Key string }

// Text reads the key of the Secret.
func (s SecretKeySource) Text(ctx context.Context, reader SourceReader) (string, error) {
	secret, err := reader.Secret(ctx, s.Namespace, s.Name)
	if err != nil {
		return "", err
	}
	text, ok := secret.Data[s.Key]
	if !ok {
		return "", ErrSourceKeyMissing
	}
	return string(text), nil
}

// SpecPath is the templateFrom item that names the key.
func (s SecretKeySource) SpecPath() string { return s.Path }

// Public is false: the spec names the key and does not show its content.
func (s SecretKeySource) Public() bool { return false }

// Error is a templating failure in the only form that ESO publishes: a code, the place in the
// spec that declares what failed, and what Go's parser said about a template that the spec
// holds. It wraps no other error, so nothing that a template or the API server wrote can
// travel with it.
type Error struct {
	Code   tpldiag.Code
	Path   string // empty when the failure names no entry of the spec
	Detail string // the parser's message, for a public template that does not parse
}

func (e *Error) Error() string {
	message := e.Code.Message()
	if e.Path != "" {
		message += " at " + e.Path
	}
	if e.Detail != "" {
		message += ": " + e.Detail
	}
	return message
}

// Spec is the template part of a spec, and what Load needs to read it.
type Spec struct {
	Template  *esv1.ExternalSecretTemplate
	Namespace string // of the ConfigMaps and Secrets that hold template text
	Path      string // where the spec holds Template: "spec.target.template" or "spec.template"
	// Manifest says that the target is a ConfigMap or a custom resource. Such a target also
	// accepts paths, and it runs the literal of a templateFrom entry before the entry's items.
	Manifest bool
	// LeftDelim and RightDelim are the delimiters that the renderer evaluates with. Load needs
	// them to say why a public template does not parse.
	LeftDelim, RightDelim string
}

// Loaded holds the templates of one spec in apply order, with their texts loaded.
type Loaded struct {
	templates []render.Template
	sources   []TemplateSource
	spec      Spec
}

// Templates returns what a session renders. A later template overwrites an earlier one on the same key.
func (l *Loaded) Templates() []render.Template {
	if l == nil {
		return nil
	}
	return l.templates
}

// Load translates the template part of a spec once: it checks every target and templateAs,
// reads every template text, and returns the templates in the order they apply.
//
// The entries of templateFrom come first, in list order. In one entry, the ConfigMap items
// come before the Secret items, and the literal comes last; a Manifest target runs the literal
// first. The inline maps follow, each with its keys sorted: data, labels, annotations.
func Load(ctx context.Context, reader SourceReader, spec Spec) (*Loaded, error) {
	loaded := &Loaded{spec: spec}
	tpl := spec.Template
	if tpl == nil {
		return loaded, nil
	}
	// An empty version names no engine: the API server defaults it to v2, and a file that
	// esoctl reads may leave it out.
	if tpl.EngineVersion != "" && tpl.EngineVersion != esv1.TemplateEngineV2 {
		return nil, ctrlutil.Safe(&Error{Code: tpldiag.UnsupportedEngine, Path: spec.Path + ".engineVersion"})
	}

	add := func(source TemplateSource, t render.Template) {
		loaded.sources = append(loaded.sources, source)
		loaded.templates = append(loaded.templates, t)
	}
	for i, from := range tpl.TemplateFrom {
		path := fmt.Sprintf("%s.templateFrom[%d]", spec.Path, i)
		target := from.Target
		switch {
		case target == "":
			target = esv1.TemplateTargetData
		case spec.Manifest,
			strings.EqualFold(target, esv1.TemplateTargetData),
			strings.EqualFold(target, esv1.TemplateTargetLabels),
			strings.EqualFold(target, esv1.TemplateTargetAnnotations):
		default:
			// A Secret template must not reach arbitrary fields.
			return nil, ctrlutil.Safe(&Error{Code: tpldiag.InvalidTarget, Path: path + ".target"})
		}
		decoding := render.Decoding(from.ValuesDecodingStrategy)

		literal := func() {
			if from.Literal != nil {
				add(StaticSource{Path: path + ".literal", Value: *from.Literal},
					render.Template{Target: target, TemplateAs: render.KeysAndValues, Decoding: decoding})
			}
		}
		if spec.Manifest {
			literal()
		}
		if from.ConfigMap != nil {
			for j, item := range from.ConfigMap.Items {
				itemPath := fmt.Sprintf("%s.configMap.items[%d]", path, j)
				t, err := itemTemplate(item, itemPath, target, decoding)
				if err != nil {
					return nil, err
				}
				add(ConfigMapKeySource{Path: itemPath, Namespace: spec.Namespace, Name: from.ConfigMap.Name, Key: item.Key}, t)
			}
		}
		if from.Secret != nil {
			for j, item := range from.Secret.Items {
				itemPath := fmt.Sprintf("%s.secret.items[%d]", path, j)
				t, err := itemTemplate(item, itemPath, target, decoding)
				if err != nil {
					return nil, err
				}
				add(SecretKeySource{Path: itemPath, Namespace: spec.Namespace, Name: from.Secret.Name, Key: item.Key}, t)
			}
		}
		if !spec.Manifest {
			literal()
		}
	}

	inline := func(texts map[string]string, field, target string) {
		// Sorted, so that every run renders and applies the templates in the same order.
		for _, key := range slices.Sorted(maps.Keys(texts)) {
			add(StaticSource{Path: fmt.Sprintf("%s.%s[%q]", spec.Path, field, key), Value: texts[key]},
				render.Template{Target: target, Key: key, TemplateAs: render.Values})
		}
	}
	inline(tpl.Data, "data", esv1.TemplateTargetData)
	// A Manifest target copies its inline labels and annotations as the spec holds them. It
	// always did, and rendering them would change objects that users have today.
	if !spec.Manifest {
		inline(tpl.Metadata.Labels, "metadata.labels", esv1.TemplateTargetLabels)
		inline(tpl.Metadata.Annotations, "metadata.annotations", esv1.TemplateTargetAnnotations)
	}

	once := &onceReader{SourceReader: reader, configMaps: map[types.NamespacedName]*corev1.ConfigMap{}, secrets: map[types.NamespacedName]*corev1.Secret{}}
	for i, source := range loaded.sources {
		text, err := source.Text(ctx, once)
		if errors.Is(err, ErrSourceKeyMissing) {
			return nil, ctrlutil.Safe(fmt.Errorf("%w at %s", ErrSourceKeyMissing, source.SpecPath()))
		}
		if err != nil {
			// The API server quotes what it rejects: keep its fixed reason and drop its text.
			return nil, ctrlutil.Safe(fmt.Errorf("%s at %s", ctrlutil.SafeMessage(ctrlutil.APIFailure(err)), source.SpecPath()))
		}
		loaded.templates[i].Text = text
	}
	return loaded, nil
}

// itemTemplate turns one item of a templateFrom reference into a template without its text.
func itemTemplate(item esv1.TemplateRefItem, path, target string, decoding render.Decoding) (render.Template, error) {
	switch item.TemplateAs {
	case esv1.TemplateScopeValues, "": // the API documents Values as the default
		return render.Template{Target: target, Key: item.Key, TemplateAs: render.Values, Decoding: decoding}, nil
	case esv1.TemplateScopeKeysAndValues:
		// No key: the output of the template names its own keys.
		return render.Template{Target: target, TemplateAs: render.KeysAndValues, Decoding: decoding}, nil
	default:
		return render.Template{}, ctrlutil.Safe(&Error{Code: tpldiag.InvalidScope, Path: path + ".templateAs"})
	}
}

// Explain turns the error of a session into the one that ESO publishes. A session names the
// failing template by its index; Explain replaces the index by the spec path that Load
// recorded. When a template that the spec holds does not parse, it adds what Go's parser
// said. An error of any other type adds nothing.
func (l *Loaded) Explain(err error) error {
	if err == nil {
		return nil
	}
	var failed *render.TemplateError
	if !errors.As(err, &failed) {
		return ctrlutil.Safe(&Error{Code: tpldiag.Unknown})
	}
	explained := &Error{Code: failed.Code}
	if l != nil && failed.Index >= 0 && failed.Index < len(l.sources) {
		source := l.sources[failed.Index]
		explained.Path = source.SpecPath()
		if failed.Code == tpldiag.Parse && source.Public() {
			explained.Detail = parserMessage(l.templates[failed.Index].Text, l.spec.LeftDelim, l.spec.RightDelim)
		}
	}
	return ctrlutil.Safe(explained)
}

// position is what Go's parser puts before its message: the template name and a line.
var position = regexp.MustCompile(`^template: t:\d+(:\d+)?: `)

// parserMessage parses a template again, in this process, and returns what Go's parser said
// without the position. Parsing executes nothing, and the spec bounds the size of the text.
func parserMessage(text, leftDelim, rightDelim string) string {
	_, err := template.New("t").Funcs(funcs.FuncMap()).Delims(leftDelim, rightDelim).Parse(text)
	if err == nil {
		return ""
	}
	return position.ReplaceAllString(err.Error(), "")
}
