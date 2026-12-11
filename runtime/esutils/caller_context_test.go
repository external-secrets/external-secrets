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
	"testing"

	"github.com/stretchr/testify/require"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esapi "github.com/external-secrets/external-secrets/apis/externalsecrets/v1alpha1"
)

func TestCallerMetadataContext(t *testing.T) {
	parent := context.Background()
	_, ok := CallerMetadataFromContext(parent)
	require.False(t, ok)

	resource := &esv1.ExternalSecret{
		Name: "payments", Namespace: "apps",
		Labels: map[string]string{"example.com/application": "payments"},
	}
	ctx := WithCallerMetadata(parent, resource, esv1.ExtSecretKind)
	resource.Labels["example.com/application"] = "changed"
	metadata, ok := CallerMetadataFromContext(ctx)
	require.True(t, ok)
	require.Equal(t, "ExternalSecret", metadata.Kind)
	require.Equal(t, "payments", metadata.Name)
	require.Equal(t, "apps", metadata.Namespace)
	require.Equal(t, "payments", metadata.Labels["example.com/application"])

	metadata.Labels["example.com/application"] = "changed-again"
	metadata, ok = CallerMetadataFromContext(ctx)
	require.True(t, ok)
	require.Equal(t, "payments", metadata.Labels["example.com/application"])
	_, ok = CallerMetadataFromContext(parent)
	require.False(t, ok)

	pushSecret := &esapi.PushSecret{Name: "other", Namespace: "other-apps"}
	child := WithCallerMetadata(ctx, pushSecret, esapi.PushSecretKind)
	other, ok := CallerMetadataFromContext(child)
	require.True(t, ok)
	require.Equal(t, "PushSecret", other.Kind)
	require.Equal(t, "other", other.Name)
	require.Equal(t, "other-apps", other.Namespace)
	require.Empty(t, other.Labels)
	metadata, _ = CallerMetadataFromContext(ctx)
	require.Equal(t, "ExternalSecret", metadata.Kind)
	require.Equal(t, "payments", metadata.Name)
}
