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

// Package validatingclient is the only client that writes an ExternalSecret's target. It
// validates the exact object it is given and sends it in the same call, so nothing can change
// the object between the check and the write.
package validatingclient

import (
	"context"
	"errors"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"

	ctrlutil "github.com/external-secrets/external-secrets/pkg/controllers/util"
)

// The rules. ESO wrote these messages, so a controller may publish them.
var (
	// ErrIdentity rejects an object that is not the target the controller expects.
	ErrIdentity = errors.New("ESO forbids writing an object other than the declared target")
	// ErrServiceAccountTokenSecret rejects a Secret that Kubernetes would fill with a service account's token.
	ErrServiceAccountTokenSecret = errors.New("ESO forbids service-account-token Secrets that name a service account")
	// ErrBootstrapTokenSecret rejects a Secret that Kubernetes would accept as a bootstrap token.
	ErrBootstrapTokenSecret = errors.New("ESO forbids bootstrap-token Secrets")
)

// Identity is the kind, namespace and name of the target the controller expects to write.
type Identity struct {
	GroupVersionKind schema.GroupVersionKind
	Namespace        string
	Name             string
}

// Client wraps a Kubernetes client. No other package can read raw, so code that holds a
// Client and no plain client cannot write an object that was not validated.
type Client struct{ raw client.Client }

// New returns a validating client that writes through raw.
func New(raw client.Client) Client {
	return Client{raw: raw}
}

// Create validates obj against want and then creates it.
func (c Client) Create(ctx context.Context, obj client.Object, want Identity, opts ...client.CreateOption) error {
	if err := c.validate(obj, want); err != nil {
		return err
	}
	return ctrlutil.APIFailure(c.raw.Create(ctx, obj, opts...))
}

// Update validates obj against want and then updates it.
func (c Client) Update(ctx context.Context, obj client.Object, want Identity, opts ...client.UpdateOption) error {
	if err := c.validate(obj, want); err != nil {
		return err
	}
	return ctrlutil.APIFailure(c.raw.Update(ctx, obj, opts...))
}

// Patch validates obj against want and then patches it.
func (c Client) Patch(ctx context.Context, obj client.Object, patch client.Patch, want Identity, opts ...client.PatchOption) error {
	if err := c.validate(obj, want); err != nil {
		return err
	}
	return ctrlutil.APIFailure(c.raw.Patch(ctx, obj, patch, opts...))
}

func (c Client) validate(obj client.Object, want Identity) error {
	gvk, err := apiutil.GVKForObject(obj, c.raw.Scheme())
	if err != nil || gvk != want.GroupVersionKind || obj.GetNamespace() != want.Namespace || obj.GetName() != want.Name {
		return ctrlutil.Safe(ErrIdentity)
	}
	if gvk != corev1.SchemeGroupVersion.WithKind("Secret") {
		return nil
	}

	// The Secret rules follow the object, whichever Go type holds it.
	//nolint:exhaustive // Only the privileged Secret types are rules.
	switch secretType(obj) {
	case corev1.SecretTypeServiceAccountToken:
		if _, ok := obj.GetAnnotations()[corev1.ServiceAccountNameKey]; ok {
			return ctrlutil.Safe(ErrServiceAccountTokenSecret)
		}
	case corev1.SecretTypeBootstrapToken:
		return ctrlutil.Safe(ErrBootstrapTokenSecret)
	}
	return nil
}

// secretType reads the type of a Secret. A value that carries metadata only has none.
func secretType(obj client.Object) corev1.SecretType {
	switch secret := obj.(type) {
	case *corev1.Secret:
		return secret.Type
	case *unstructured.Unstructured:
		t, _, _ := unstructured.NestedString(secret.Object, "type")
		return corev1.SecretType(t)
	}
	return ""
}
