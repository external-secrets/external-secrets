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

package externalsecret

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/go-logr/logr"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/external-secrets/external-secrets/pkg/controllers/externalsecret/target"
	"github.com/external-secrets/external-secrets/pkg/controllers/externalsecret/validatingclient"
	"github.com/external-secrets/external-secrets/pkg/controllers/templating"
	"github.com/external-secrets/external-secrets/runtime/template/v2/render"
)

// isGenericTarget checks if the ExternalSecret targets a generic resource.
func isGenericTarget(es *esv1.ExternalSecret) bool {
	return es.Spec.Target.Manifest != nil
}

// validateGenericTarget validates that generic targets are properly configured.
func (r *Reconciler) validateGenericTarget(log logr.Logger, es *esv1.ExternalSecret) error {
	if !r.AllowGenericTargets {
		return fmt.Errorf("generic targets are disabled. Enable with --unsafe-allow-generic-targets flag")
	}

	manifest := es.Spec.Target.Manifest
	if manifest.APIVersion == "" {
		return fmt.Errorf("target.manifest.apiVersion is required")
	}
	if manifest.Kind == "" {
		return fmt.Errorf("target.manifest.kind is required")
	}

	// Same check the admission webhook runs, applied before any provider retrieval,
	// rendering or write, so objects stored before the ban and ExternalSecrets admitted
	// without the webhook are refused here instead of reaching the generic write path.
	if err := esv1.ValidateManifestTarget(&es.Spec); err != nil {
		return err
	}

	log.Info("Warning: Using generic target. Make sure access policies and encryption are properly configured.",
		"apiVersion", manifest.APIVersion,
		"kind", manifest.Kind,
		"name", getTargetName(es))

	return nil
}

// getTargetGVK returns the GroupVersionKind for the target resource.
func getTargetGVK(es *esv1.ExternalSecret) schema.GroupVersionKind {
	manifest := es.Spec.Target.Manifest
	gv, _ := schema.ParseGroupVersion(manifest.APIVersion)

	return schema.GroupVersionKind{
		Group:   gv.Group,
		Version: gv.Version,
		Kind:    manifest.Kind,
	}
}

// getTargetName returns the name of the target resource.
func getTargetName(es *esv1.ExternalSecret) string {
	if es.Spec.Target.Name != "" {
		return es.Spec.Target.Name
	}
	return es.Name
}

// getGenericResource retrieves a generic resource using the controller-runtime client.
func (r *Reconciler) getGenericResource(ctx context.Context, log logr.Logger, es *esv1.ExternalSecret) (*unstructured.Unstructured, error) {
	gvk := getTargetGVK(es)

	resource := &unstructured.Unstructured{}
	resource.SetGroupVersionKind(gvk)

	err := r.Client.Get(ctx, client.ObjectKey{
		Namespace: es.Namespace,
		Name:      getTargetName(es),
	}, resource)

	if err != nil {
		if apierrors.IsNotFound(err) {
			log.V(1).Info("target resource does not exist", "gvk", gvk.String(), "name", getTargetName(es))
			return nil, err
		}
		return nil, fmt.Errorf("failed to get target resource: %w", err)
	}

	return resource, nil
}

// manifestIdentity is the target that the spec declares. The validating client refuses any other object.
func manifestIdentity(es *esv1.ExternalSecret) validatingclient.Identity {
	return validatingclient.Identity{GroupVersionKind: getTargetGVK(es), Namespace: es.Namespace, Name: getTargetName(es)}
}

func (r *Reconciler) createGenericResource(ctx context.Context, log logr.Logger, es *esv1.ExternalSecret, obj *unstructured.Unstructured) error {
	gvk := getTargetGVK(es)

	// Check if resource already exists
	existing := &unstructured.Unstructured{}
	existing.SetGroupVersionKind(gvk)
	err := r.Client.Get(ctx, client.ObjectKey{
		Namespace: es.Namespace,
		Name:      getTargetName(es),
	}, existing)

	if err != nil {
		if !apierrors.IsNotFound(err) {
			return fmt.Errorf("failed to check if target resource exists: %w", err)
		}
	} else {
		return fmt.Errorf("target resource with name %s already exists", getTargetName(es))
	}

	log.Info("creating target resource", "gvk", gvk.String(), "name", getTargetName(es))
	writer := target.ManifestCreateWriter{Client: validatingclient.New(r.Client), Want: manifestIdentity(es), FieldOwner: fqdnFor(es.Name)}
	_, err = writer.Write(ctx, obj)
	if err != nil {
		return fmt.Errorf("failed to create target resource: %w", err)
	}

	r.recorder.Event(es, v1.EventTypeNormal, "Created", fmt.Sprintf("Created %s %s", gvk.Kind, getTargetName(es)))
	return nil
}

func (r *Reconciler) updateGenericResource(ctx context.Context, log logr.Logger, es *esv1.ExternalSecret, existing *unstructured.Unstructured) error {
	gvk := getTargetGVK(es)

	log.Info("updating target resource", "gvk", gvk.String(), "name", getTargetName(es))
	writer := target.ManifestUpdateWriter{Client: validatingclient.New(r.Client), Want: manifestIdentity(es), FieldOwner: fqdnFor(es.Name)}
	_, err := writer.Write(ctx, existing)
	if err != nil {
		return fmt.Errorf("failed to update target resource: %w", err)
	}

	r.recorder.Event(es, v1.EventTypeNormal, "Updated", fmt.Sprintf("Updated %s %s", gvk.Kind, getTargetName(es)))
	return nil
}

// deleteGenericResource deletes the generic target, but only if this ExternalSecret controls
// it. It returns ErrTargetNotControlled when the live target belongs to someone else, so a
// caller can tell a refusal apart from an API failure.
func (r *Reconciler) deleteGenericResource(ctx context.Context, log logr.Logger, es *esv1.ExternalSecret) error {
	if !r.AllowGenericTargets || !isGenericTarget(es) {
		return nil
	}

	gvk := getTargetGVK(es)

	// Fetch the target instead of deleting an object built from the declared name alone: the
	// controller owner reference that authorizes this deletion only exists on the live object.
	existing, err := r.getGenericResource(ctx, log, es)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return err
	}

	if !isControlledByExternalSecret(es, existing) {
		return fmt.Errorf("%w: %s %s", ErrTargetNotControlled, gvk.Kind, getTargetName(es))
	}

	log.Info("deleting target resource", "gvk", gvk.String(), "name", getTargetName(es))
	err = r.deleteCheckedTarget(ctx, existing)
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("failed to delete target resource: %w", err)
	}

	r.recorder.Event(es, v1.EventTypeNormal, "Deleted", fmt.Sprintf("Deleted %s %s", gvk.Kind, getTargetName(es)))
	return nil
}

// msgErrorApplyManifestTemplate is the condition message of a Manifest target whose templates
// do not load, do not render, or write a value that its target cannot hold.
const msgErrorApplyManifestTemplate = "could not apply template to manifest"

// manifestTemplates returns the template part of the spec of a Manifest target.
func (r *Reconciler) manifestTemplates(es *esv1.ExternalSecret) *templating.Spec {
	return &templating.Spec{
		Template: es.Spec.Target.Template, Namespace: es.Namespace, Path: "spec.target.template", Manifest: true,
		LeftDelim: r.TemplateLeftDelimiter, RightDelim: r.TemplateRightDelimiter,
	}
}

// buildManifest builds the object of a Manifest target from what evaluate returned. It reports
// in an Event the metadata that a template aimed at and that no template may set.
func (r *Reconciler) buildManifest(es *esv1.ExternalSecret, existing *unstructured.Unstructured, evaluated *evaluated) (*unstructured.Unstructured, error) {
	obj, ignored, err := target.BuildManifest(r.Scheme, es, existing, evaluated.providerData, evaluated.manifest)
	if _, ok := errors.AsType[*render.TemplateError](err); ok {
		// Build names the template of a value that it cannot place by its index, as a session does.
		return nil, evaluated.loaded.Explain(err)
	}
	if err != nil {
		return nil, err
	}

	if len(ignored) > 0 {
		r.recorder.Eventf(es, v1.EventTypeWarning, "TemplatedMetadataIgnored",
			"template wrote target metadata outside labels and annotations, ignored: %s",
			strings.Join(ignored, ", "))
	}
	return obj, nil
}
