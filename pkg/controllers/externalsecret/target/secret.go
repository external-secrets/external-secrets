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

// Package target builds the object that an ExternalSecret writes, and sends it to its
// destination. Build reads nothing and runs no template: it places values that a session
// returned. The writers reach the Kubernetes API through the validating client only.
package target

import (
	"errors"
	"fmt"
	"maps"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/external-secrets/external-secrets/pkg/controllers/templating"
	"github.com/external-secrets/external-secrets/runtime/esutils"
)

var (
	// ErrSecretImmutable reports a change to the data or the type of an immutable Secret.
	ErrSecretImmutable = errors.New("secret is immutable")
	// ErrSecretIsOwned reports a target that another ExternalSecret controls.
	ErrSecretIsOwned = errors.New("secret is owned by another ExternalSecret")
	// ErrSecretSetCtrlRef reports a target that cannot name the ExternalSecret as its controller.
	ErrSecretSetCtrlRef = errors.New("could not set controller reference on secret")
	// ErrSecretRemoveCtrlRef reports a target that cannot drop the ExternalSecret as its controller.
	ErrSecretRemoveCtrlRef = errors.New("could not remove controller reference on secret")
)

// BuildSecret makes the Secret that an ExternalSecret writes. existing is the live Secret, or
// nil when ESO has to create it. providerData is what the providers returned, after the
// rewrites. data, labels and annotations are what the templates wrote.
func BuildSecret(
	scheme *runtime.Scheme, es *esv1.ExternalSecret, existing *corev1.Secret,
	providerData, data map[string][]byte, labels, annotations map[string]string,
) (*corev1.Secret, error) {
	secret := &corev1.Secret{Name: es.Spec.Target.Name, Namespace: es.Namespace}
	if secret.Name == "" {
		secret.Name = es.Name
	}
	if existing != nil {
		secret = existing.DeepCopy()
	}
	if secret.Labels == nil {
		secret.Labels = make(map[string]string)
	}
	if secret.Annotations == nil {
		secret.Annotations = make(map[string]string)
	}
	if secret.Data == nil {
		secret.Data = make(map[string][]byte)
	}
	if es.Spec.Target.Immutable {
		secret.Immutable = new(true)
	}

	// A Secret that exists and must stay immutable keeps its content.
	if existing == nil || !es.Spec.Target.Immutable {
		if err := fillSecret(es, secret, providerData, data, labels, annotations); err != nil {
			return nil, err
		}
	}

	if err := ApplyOwnership(scheme, es, secret); err != nil {
		return nil, err
	}
	secret.Labels[esv1.LabelManaged] = esv1.LabelManagedValue
	secret.Annotations[esv1.AnnotationDataHash] = esutils.ObjectHash(secret.Data)
	return secret, nil
}

// fillSecret replaces what this ExternalSecret wrote to the Secret before by what it writes now.
func fillSecret(es *esv1.ExternalSecret, secret *corev1.Secret, providerData, data map[string][]byte, labels, annotations map[string]string) error {
	// Removed first, so that a key which left the spec leaves the Secret too.
	keys, err := templating.GetManagedDataKeys(secret, es.Name)
	if err != nil {
		return err
	}
	for _, key := range keys {
		delete(secret.Data, key)
	}
	if err := templating.ClearOwnedMetadata(secret, es.Name, secret.Labels, secret.Annotations); err != nil {
		return err
	}

	// The keys of anything else stay under a Merge creation policy only.
	if es.Spec.Target.CreationPolicy != esv1.CreatePolicyMerge && es.Spec.Target.CreationPolicy != esv1.CreatePolicyCreateOrMerge {
		secret.Data = make(map[string][]byte)
	}

	tpl := es.Spec.Target.Template
	if tpl == nil {
		maps.Copy(secret.Labels, es.Labels)
		maps.Copy(secret.Annotations, es.Annotations)
		maps.Copy(secret.Data, providerData)
		return nil
	}

	if secret.DeletionTimestamp.IsZero() {
		for _, finalizer := range tpl.Metadata.Finalizers {
			controllerutil.AddFinalizer(secret, finalizer)
		}
	}
	// An empty type keeps the type of the existing Secret.
	if tpl.Type != "" {
		secret.Type = tpl.Type
	}
	// Provider data goes in when the merge policy says so, or when no template writes data.
	if tpl.MergePolicy == esv1.MergePolicyMerge || (len(tpl.Data) == 0 && len(tpl.TemplateFrom) == 0) {
		maps.Copy(secret.Data, providerData)
	}
	// A templated key wins over provider data and over an existing key.
	maps.Copy(secret.Data, data)
	maps.Copy(secret.Labels, labels)
	maps.Copy(secret.Annotations, annotations)
	return nil
}

// ApplyOwnership handles ownership-related logic for target resources (Secrets and generic targets).
// It detects ownership conflicts with other ExternalSecrets, sets or removes the controller reference
// based on CreationPolicy, and manages the LabelOwner label.
func ApplyOwnership(scheme *runtime.Scheme, es *esv1.ExternalSecret, target client.Object) error {
	// get information about the current owner of the target
	//  - we ignore the API version as it can change over time
	//  - we ignore the UID for consistency with the SetControllerReference function
	currentOwner := metav1.GetControllerOf(target)
	ownerIsESKind := false
	ownerIsCurrentES := false
	if currentOwner != nil {
		currentOwnerGK := schema.FromAPIVersionAndKind(currentOwner.APIVersion, currentOwner.Kind).GroupKind()
		ownerIsESKind = currentOwnerGK.String() == esv1.ExtSecretGroupKind
		ownerIsCurrentES = ownerIsESKind && currentOwner.Name == es.Name
	}

	// if another ExternalSecret is the owner, we should return an error
	// otherwise the controller will fight with itself to update the target.
	// note, this does not prevent other controllers from owning the target.
	if ownerIsESKind && !ownerIsCurrentES {
		return fmt.Errorf("%w: %s", ErrSecretIsOwned, currentOwner.Name)
	}

	// if the CreationPolicy is Owner, we should set ourselves as the owner of the target
	if es.Spec.Target.CreationPolicy == esv1.CreatePolicyOwner {
		if err := controllerutil.SetControllerReference(es, target, scheme); err != nil {
			return fmt.Errorf("%w: %w", ErrSecretSetCtrlRef, err)
		}
	}

	// if the creation policy is not Owner, we should remove ourselves as the owner
	// this could happen if the creation policy was changed after the target was created
	if es.Spec.Target.CreationPolicy != esv1.CreatePolicyOwner && ownerIsCurrentES {
		if err := controllerutil.RemoveControllerReference(es, target, scheme); err != nil {
			return fmt.Errorf("%w: %w", ErrSecretRemoveCtrlRef, err)
		}
	}

	// we also use a label to keep track of the owner of the target
	// this lets us remove targets that are no longer needed if the target name changes
	labels := target.GetLabels()
	if labels == nil {
		labels = make(map[string]string)
	}
	if es.Spec.Target.CreationPolicy == esv1.CreatePolicyOwner {
		labels[esv1.LabelOwner] = esutils.ObjectHash(fmt.Sprintf("%v/%v", es.Namespace, es.Name))
	} else {
		delete(labels, esv1.LabelOwner)
	}
	target.SetLabels(labels)

	return nil
}
