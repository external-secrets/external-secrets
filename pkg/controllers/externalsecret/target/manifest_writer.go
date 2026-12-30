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

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/external-secrets/external-secrets/pkg/controllers/externalsecret/validatingclient"
)

// KubernetesManifestWriter sends a built ConfigMap or custom resource to the Kubernetes API.
// It emits no Event and sets no status: the controller does both from the result.
type KubernetesManifestWriter interface {
	Write(ctx context.Context, obj *unstructured.Unstructured) (KubernetesWriteResult, error)
}

// ManifestCreateWriter creates the object.
type ManifestCreateWriter struct {
	Client     validatingclient.Client
	Want       validatingclient.Identity // the only object that the client lets through
	FieldOwner string
}

// Write creates the object.
func (w ManifestCreateWriter) Write(ctx context.Context, obj *unstructured.Unstructured) (KubernetesWriteResult, error) {
	// Claim the fields we write. Without a field owner every ExternalSecret's writes land
	// under one shared manager, and BuildManifest could not tell the keys this
	// ExternalSecret set from another ExternalSecret's or another controller's.
	if err := w.Client.Create(ctx, obj, w.Want, client.FieldOwner(w.FieldOwner)); err != nil {
		return WriteUnchanged, err
	}
	return WriteCreated, nil
}

// ManifestUpdateWriter sends the whole object as an update.
type ManifestUpdateWriter struct {
	Client     validatingclient.Client
	Want       validatingclient.Identity // the only object that the client lets through
	FieldOwner string
}

// Write updates the object.
func (w ManifestUpdateWriter) Write(ctx context.Context, obj *unstructured.Unstructured) (KubernetesWriteResult, error) {
	if err := w.Client.Update(ctx, obj, w.Want, client.FieldOwner(w.FieldOwner)); err != nil {
		return WriteUnchanged, err
	}
	return WriteUpdated, nil
}
