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

package esutils

import (
	"context"
	"maps"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type callerMetadataKey struct{}

// CallerMetadata is the requesting resource's metadata, not an authenticated identity.
type CallerMetadata struct {
	Kind      string
	Name      string
	Namespace string
	Labels    map[string]string
}

// WithCallerMetadata snapshots metadata with the kind supplied by the reconciler.
func WithCallerMetadata(ctx context.Context, caller metav1.Object, kind string) context.Context {
	return context.WithValue(ctx, callerMetadataKey{}, CallerMetadata{
		Kind:      kind,
		Name:      caller.GetName(),
		Namespace: caller.GetNamespace(),
		Labels:    maps.Clone(caller.GetLabels()),
	})
}

// CallerMetadataFromContext returns an independent copy of the requesting metadata.
func CallerMetadataFromContext(ctx context.Context) (CallerMetadata, bool) {
	metadata, ok := ctx.Value(callerMetadataKey{}).(CallerMetadata)
	metadata.Labels = maps.Clone(metadata.Labels)
	return metadata, ok
}
