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
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/external-secrets/external-secrets/pkg/controllers/templating"
	"github.com/external-secrets/external-secrets/runtime/esutils"
	tpldiag "github.com/external-secrets/external-secrets/runtime/template/diagnostics"
	"github.com/external-secrets/external-secrets/runtime/template/v2/render"
)

// templatableMetadata are the only target metadata fields a template may contribute. Every
// other field belongs either to the live object or to the ExternalSecret's own declaration,
// and addRenderedContent reports any the template tried to set instead of applying them.
var templatableMetadata = []string{"labels", "annotations"}

// BuildManifest builds the target from three sources, each the only authority for its own
// part: the ExternalSecret declares the identity and the labels and annotations it owns, the
// live object keeps the rest of its metadata, and the templated values supply the content.
//
// It also returns the metadata fields that a template aimed at and that no template may set,
// sorted. A value that its target cannot hold fails with a *render.TemplateError: the code is
// Apply, and the index names the template that produced the value.
func BuildManifest(
	scheme *runtime.Scheme, es *esv1.ExternalSecret, existing *unstructured.Unstructured,
	providerData map[string][]byte, templated render.TemplatedManifest,
) (*unstructured.Unstructured, []string, error) {
	gv, _ := schema.ParseGroupVersion(es.Spec.Target.Manifest.APIVersion)
	gvk := gv.WithKind(es.Spec.Target.Manifest.Kind)

	// The values are placed on a scratch tree that carries the content and no metadata at
	// all, so every metadata field found there afterwards was written by a template. That is
	// what lets addRenderedContent take the fields policy allows and name the rest without
	// comparing anything against the live object.
	rendered, err := manifestContent(es, gvk.Kind, existing, providerData, templated)
	if err != nil {
		return nil, nil, err
	}

	target := liveOrNewTarget(es, gvk, existing)
	if err := dropStaleOwnedMetadata(es, target); err != nil {
		return nil, nil, err
	}
	addDeclaredMetadata(es, target)
	ignored := addRenderedContent(rendered, target)

	if err := ApplyOwnership(scheme, es, target); err != nil {
		return nil, nil, err
	}
	if err := addManagedMarkers(target); err != nil {
		return nil, nil, fmt.Errorf("failed to hash target %q content: %w", es.Spec.Target.Name, err)
	}
	return target, ignored, nil
}

// manifestContent produces the target's content in isolation. The scratch tree carries, for
// the Merge policies, every live field to merge into, but no metadata: the caller reads back
// only the content and the templatable metadata fields, so anything else a template writes
// has nowhere to land.
func manifestContent(
	es *esv1.ExternalSecret, kind string, existing *unstructured.Unstructured,
	providerData map[string][]byte, templated render.TemplatedManifest,
) (*unstructured.Unstructured, error) {
	scratch := &unstructured.Unstructured{Object: map[string]any{}}

	if existing != nil && (es.Spec.Target.CreationPolicy == esv1.CreatePolicyMerge ||
		es.Spec.Target.CreationPolicy == esv1.CreatePolicyCreateOrMerge) {
		// A Merge only changes what it renders, and the target is sent as a full update, so
		// every live field has to come along (a ConfigMap's binaryData, say), not only the
		// content field. The metadata is the one part left out: the scratch tree must not carry it.
		for name, value := range existing.Object {
			if name != "metadata" {
				scratch.Object[name] = runtime.DeepCopyJSONValue(value)
			}
		}
	}

	// The content field is the field that receives the secret data, so it has to be a map
	// whatever the live object held. A "Secret" here is a Secret kind in a custom API group:
	// the controller rejects the core one before it fetches anything.
	field := "spec"
	if kind == "ConfigMap" || kind == "Secret" {
		field = "data"
	}
	if _, ok := scratch.Object[field].(map[string]any); !ok {
		scratch.Object[field] = map[string]any{}
	}

	if es.Spec.Target.Template == nil {
		// Without a template the provider data goes under data for a ConfigMap, and under
		// spec.data for any other kind.
		data := make(map[string]string)
		for k, v := range providerData {
			data[k] = string(v)
		}
		if kind == "ConfigMap" {
			scratch.Object["data"] = data
			return scratch, nil
		}
		if scratch.Object["spec"] == nil {
			scratch.Object["spec"] = make(map[string]any)
		}
		spec := scratch.Object["spec"].(map[string]any)
		spec["data"] = data
		return scratch, nil
	}

	// Template order: a later value overwrites an earlier one.
	for i, value := range templated {
		if err := setValue(scratch, value); err != nil {
			return nil, &render.TemplateError{Index: i, Code: tpldiag.Apply}
		}
	}
	return scratch, nil
}

// setValue places what one template wrote. A value with a key goes under that key of its
// target. A value without a key is what a KeysAndValues template wrote: its entries are merged
// into the map that the target holds, one level deep.
func setValue(scratch *unstructured.Unstructured, value render.TemplatedValue) error {
	// Two spellings of one field reach the same place. Only these three names ignore the
	// letter case: a path keeps the case of its segments (issue #6458).
	path := value.Target
	switch strings.ToLower(path) {
	case "data":
		path = "data"
	case "labels":
		path = "metadata.labels"
	case "annotations":
		path = "metadata.annotations"
	}
	tokens, err := parseTargetPath(path)
	if err != nil {
		return err
	}

	leaf := func(any) any { return value.Value }
	switch {
	case value.Key != "":
		// A key is one segment, whatever it contains: "config.yaml" is no path.
		tokens = append(tokens, pathToken{kind: tokenKey, name: value.Key})
	case len(tokens) == 1 && path != "data":
		// single value, aka "spec": replace entirely to preserve historical behavior.
	default:
		// MERGE the parsed content into existing map content instead of replacing it.
		leaf = func(existing any) any {
			existingMap, existingOk := existing.(map[string]any)
			parsedMap, parsedOk := value.Value.(map[string]any)
			if existingOk && parsedOk {
				maps.Copy(existingMap, parsedMap)
				return existingMap
			}
			// existing or parsed value is not a map, replace entirely.
			// this might break if people are trying to overwrite
			// fields that aren't supposed to do that. but that's
			// on the user to keep in mind. If they are trying to
			// update a number field with a complex value, that's
			// going to error on update anyway.
			return value.Value
		}
	}

	updated, err := setAtPath(scratch.Object, tokens, leaf)
	if err != nil {
		return fmt.Errorf("failed to set path %s: %w", value.Target, err)
	}
	scratch.Object = updated.(map[string]any) // the root token is a key, so the root stays a map
	return nil
}

// liveOrNewTarget returns the target as it stands before rendering contributes anything: the
// live object's metadata under the declared identity, or just the identity when the target
// does not exist yet.
func liveOrNewTarget(es *esv1.ExternalSecret, gvk schema.GroupVersionKind, existingObj *unstructured.Unstructured) *unstructured.Unstructured {
	target := &unstructured.Unstructured{Object: map[string]any{}}
	if existingObj != nil {
		// Copies the metadata subtree only. DeepCopy would also copy the content, which
		// rendering is the sole authority for and which for a custom resource is most of the
		// object.
		if metadata, ok := existingObj.Object["metadata"].(map[string]any); ok {
			target.Object["metadata"] = runtime.DeepCopyJSON(metadata)
		}
	}

	// Written last so the declared identity wins over anything the live object carried.
	target.SetGroupVersionKind(gvk)
	target.SetName(es.Spec.Target.Name)
	if es.Spec.Target.Name == "" {
		target.SetName(es.Name)
	}
	target.SetNamespace(es.Namespace)
	return target
}

// dropStaleOwnedMetadata removes the labels and annotations this ExternalSecret set on the
// target before and no longer declares. Without it, carrying the live object's metadata over
// would make its own keys un-removable: drop one from the template and the live copy puts it
// straight back. This mirrors what BuildSecret does for a Secret.
//
// Targets written before ESO declared a field owner have their keys recorded under the
// client's default manager, so on the first sync after upgrade a key this ExternalSecret has
// since stopped rendering survives once. Everything written after is attributed.
func dropStaleOwnedMetadata(es *esv1.ExternalSecret, target *unstructured.Unstructured) error {
	labels, annotations := target.GetLabels(), target.GetAnnotations()
	if err := templating.ClearOwnedMetadata(target, es.Name, labels, annotations); err != nil {
		return err
	}

	target.SetLabels(labels)
	target.SetAnnotations(annotations)
	return nil
}

// addDeclaredMetadata merges in the labels and annotations the ExternalSecret declares, key by
// key, so that another controller's keys on the live object survive. A target template's
// metadata block replaces the ExternalSecret's own labels and annotations as the source rather
// than adding to them.
func addDeclaredMetadata(es *esv1.ExternalSecret, target *unstructured.Unstructured) {
	labels, annotations := es.ObjectMeta.Labels, es.ObjectMeta.Annotations
	if es.Spec.Target.Template != nil {
		labels = es.Spec.Target.Template.Metadata.Labels
		annotations = es.Spec.Target.Template.Metadata.Annotations
	}

	target.SetLabels(mergedInto(target.GetLabels(), labels))
	target.SetAnnotations(mergedInto(target.GetAnnotations(), annotations))
}

// addRenderedContent copies the content and the templatable metadata fields of a rendered
// object onto the target, and returns the names of the metadata fields it refused, sorted so
// the report does not depend on Go's map iteration order. The content is every top-level field
// the template rendered other than apiVersion, kind and metadata, not only spec or data.
// Rendering is the sole authority for the content; for labels and annotations it wins key by
// key over what was declared.
func addRenderedContent(rendered, target *unstructured.Unstructured) []string {
	for field, value := range rendered.Object {
		// The identity is the ExternalSecret's to declare, and metadata is handled below.
		if field != "metadata" && field != "apiVersion" && field != "kind" {
			target.Object[field] = value
		}
	}

	target.SetLabels(mergedInto(target.GetLabels(), rendered.GetLabels()))
	target.SetAnnotations(mergedInto(target.GetAnnotations(), rendered.GetAnnotations()))

	renderedMetadata, _ := rendered.Object["metadata"].(map[string]any)
	ignored := make([]string, 0, len(renderedMetadata))
	for field := range renderedMetadata {
		if !slices.Contains(templatableMetadata, field) {
			ignored = append(ignored, field)
		}
	}
	slices.Sort(ignored)
	return ignored
}

// addManagedMarkers stamps the label marking the target as ESO-managed and the annotation
// recording its content hash. It runs last: ApplyOwnership may add labels of its own, and the
// hash has to cover the final content.
func addManagedMarkers(target *unstructured.Unstructured) error {
	target.SetLabels(mergedInto(target.GetLabels(), map[string]string{esv1.LabelManaged: esv1.LabelManagedValue}))

	hash, err := ManifestContentHash(target)
	if err != nil {
		return err
	}

	target.SetAnnotations(mergedInto(target.GetAnnotations(), map[string]string{esv1.AnnotationDataHash: hash}))
	return nil
}

// mergedInto returns base with over's entries written over it, key by key. Either may be nil,
// and the result never is, so the unstructured setters always have a map to write.
func mergedInto(base, over map[string]string) map[string]string {
	merged := map[string]string{}
	maps.Copy(merged, base)
	maps.Copy(merged, over)
	return merged
}

// ManifestContentHash computes a hash over the hashable content of an unstructured object.
func ManifestContentHash(obj *unstructured.Unstructured) (string, error) {
	content := obj.Object
	switch {
	case content["spec"] != nil:
		return esutils.ObjectHash(content["spec"]), nil
	case content["data"] != nil:
		return esutils.ObjectHash(content["data"]), nil
	default:
		return "", errors.New("generic target content does not have a spec or data field for content hashing")
	}
}
