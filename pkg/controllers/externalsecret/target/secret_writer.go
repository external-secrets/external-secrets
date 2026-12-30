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
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/external-secrets/external-secrets/pkg/controllers/externalsecret/validatingclient"
	ctrlutil "github.com/external-secrets/external-secrets/pkg/controllers/util"
)

const errUpdate = "unable to update secret %s: %w"

// KubernetesWriteResult says what a writer sent to the Kubernetes API.
type KubernetesWriteResult int

const (
	// WriteUnchanged means that the writer sent nothing.
	WriteUnchanged KubernetesWriteResult = iota
	// WriteCreated means that the writer created the object.
	WriteCreated
	// WriteUpdated means that the writer sent the whole object.
	WriteUpdated
	// WriteMetadataOnly means that the writer sent the metadata of an immutable Secret, and nothing else.
	WriteMetadataOnly
)

// KubernetesSecretWriter sends a built Secret to the Kubernetes API. It emits no Event and
// sets no status: the controller does both from the result.
type KubernetesSecretWriter interface {
	Write(ctx context.Context, secret *corev1.Secret) (KubernetesWriteResult, error)
}

// SecretCreateWriter creates the Secret.
type SecretCreateWriter struct {
	Client     validatingclient.Client
	Want       validatingclient.Identity // the only object that the client lets through
	FieldOwner string
}

// Write creates the Secret.
func (w SecretCreateWriter) Write(ctx context.Context, secret *corev1.Secret) (KubernetesWriteResult, error) {
	// note, we set field owner even for Create
	if err := w.Client.Create(ctx, secret, w.Want, client.FieldOwner(w.FieldOwner)); err != nil {
		return WriteUnchanged, ctrlutil.Safe(err)
	}
	return WriteCreated, nil
}

// SecretUpdateWriter updates the Secret when it differs from the existing one.
type SecretUpdateWriter struct {
	Client     validatingclient.Client
	Want       validatingclient.Identity // the only object that the client lets through
	FieldOwner string
	Existing   *corev1.Secret // the live Secret that the build started from
}

// Write compares the Secret with the existing one and sends what differs: the whole Secret,
// or its metadata alone when the existing Secret is immutable. A change to the data or the
// type of an immutable Secret is an error, reported after the metadata is sent.
func (w SecretUpdateWriter) Write(ctx context.Context, secret *corev1.Secret) (KubernetesWriteResult, error) {
	if equality.Semantic.DeepEqual(w.Existing, secret) {
		return WriteUnchanged, nil
	}

	send, result := secret, WriteUpdated
	var refused error
	if ptr.Deref(w.Existing.Immutable, false) {
		// The metadata must follow in any case: ESO tracks the Secret with labels and annotations.
		send, result = w.Existing.DeepCopy(), WriteMetadataOnly
		send.ObjectMeta = *secret.ObjectMeta.DeepCopy()
		if !equality.Semantic.DeepEqual(send, secret) {
			refused = ctrlutil.Safe(fmt.Errorf(errUpdate, secret.Name, ErrSecretImmutable))
		}
		if equality.Semantic.DeepEqual(w.Existing.ObjectMeta, secret.ObjectMeta) {
			// Something differs and it is not the metadata, so refused is set.
			return WriteUnchanged, refused
		}
	}

	if err := w.Client.Update(ctx, send, w.Want, client.FieldOwner(w.FieldOwner)); err != nil {
		// A conflict stays unwrapped: the controller requeues on it.
		if apierrors.IsConflict(err) {
			return WriteUnchanged, err
		}
		return WriteUnchanged, ctrlutil.Safe(fmt.Errorf(errUpdate, send.Name, err))
	}
	return result, refused
}
