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

package secretstore

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	schemacel "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	"k8s.io/apimachinery/pkg/util/yaml"

	esapi "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esmeta "github.com/external-secrets/external-secrets/apis/meta/v1"
)

const (
	// celRuntimeCostBudget mirrors k8s.io/apiserver/pkg/apis/cel.RuntimeCELCostBudget,
	// which cannot be imported from the apis module (depguard). It is the overall
	// runtime CEL cost budget per resource validation.
	celRuntimeCostBudget = uint64(10000000)
	// celPerCallLimit mirrors k8s.io/apiserver/pkg/apis/cel.PerCallLimit, the cost
	// limit per individual CEL validation call.
	celPerCallLimit = int64(1000000)
)

// azureKVProviderCELValidator loads the generated SecretStore CRD and returns a
// CEL validator scoped to the azurekv provider schema, together with the
// structural schema it was compiled from. It exercises the exact
// x-kubernetes-validations rules that ship in the CRD (the same enforcement
// path the API server uses), rather than a hand-written copy of the rules.
func azureKVProviderCELValidator(t *testing.T) (*schemacel.Validator, *schema.Structural) {
	t.Helper()

	_, thisFile, _, ok := runtime.Caller(0)
	require.True(t, ok)
	// thisFile lives in apis/externalsecrets/v1; the repo root is three
	// directories up from here.
	crdPath := filepath.Join(filepath.Dir(thisFile), "..", "..", "..",
		"config", "crds", "bases", "external-secrets.io_secretstores.yaml")

	data, err := os.ReadFile(crdPath)
	require.NoError(t, err)

	var crd apiextensionsv1.CustomResourceDefinition
	require.NoError(t, yaml.Unmarshal(data, &crd))

	azureKV := azureKVSchema(t, &crd)

	var internal apiextensions.JSONSchemaProps
	require.NoError(t, apiextensionsv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(azureKV, &internal, nil))

	structural, err := schema.NewStructural(&internal)
	require.NoError(t, err)

	return schemacel.NewValidator(structural, false, celRuntimeCostBudget), structural
}

// azureKVSchema walks the SecretStore CRD's v1 schema down to the azurekv
// provider schema.
func azureKVSchema(t *testing.T, crd *apiextensionsv1.CustomResourceDefinition) *apiextensionsv1.JSONSchemaProps {
	t.Helper()
	for i := range crd.Spec.Versions {
		if crd.Spec.Versions[i].Name != "v1" {
			continue
		}
		spec, ok := crd.Spec.Versions[i].Schema.OpenAPIV3Schema.Properties["spec"]
		require.True(t, ok, "spec schema not found")
		provider, ok := spec.Properties["provider"]
		require.True(t, ok, "provider schema not found")
		azureKV, ok := provider.Properties["azurekv"]
		require.True(t, ok, "azurekv schema not found")
		return &azureKV
	}
	t.Fatal("v1 version not found in secretstores CRD")
	return nil
}

// marshalAzureKVProvider round-trips the provider through JSON so the object
// the CEL rules see matches what the API server sees after the resource is
// decoded. This is what makes the has() checks behave correctly for fields
// dropped by omitempty.
func marshalAzureKVProvider(t *testing.T, p *esapi.AzureKVProvider) map[string]any {
	t.Helper()
	data, err := json.Marshal(p)
	require.NoError(t, err)
	obj := map[string]any{}
	require.NoError(t, json.Unmarshal(data, &obj))
	return obj
}

// TestAzureKVProviderCELValidation pins the behavior of the three
// x-kubernetes-validations rules on AzureKVProvider. They are:
//
//  1. IdentityBinding requires useAzureSDK: true
//  2. IdentityBinding requires authType: WorkloadIdentity
//  3. IdentityBinding does not support serviceAccountRef
//
// All three rules only apply when workloadIdentityMethod is set to
// "IdentityBinding"; otherwise they short-circuit and pass.
func TestAzureKVProviderCELValidation(t *testing.T) {
	validator, structural := azureKVProviderCELValidator(t)
	require.NotNil(t, validator)

	valid := func() *esapi.AzureKVProvider {
		return &esapi.AzureKVProvider{
			AuthType:               new(esapi.AzureWorkloadIdentity),
			UseAzureSDK:            new(true),
			WorkloadIdentityMethod: esapi.AzureWorkloadIdentityMethodIdentityBinding,
			VaultURL:               new("https://vault.azure.net"),
		}
	}

	tests := []struct {
		name       string
		provider   *esapi.AzureKVProvider
		wantErrMsg string
	}{
		{
			name:     "identity binding with workload identity auth and Azure SDK is valid",
			provider: valid(),
		},
		{
			name: "identity binding without useAzureSDK is rejected",
			provider: func() *esapi.AzureKVProvider {
				p := valid()
				p.UseAzureSDK = nil
				return p
			}(),
			wantErrMsg: "IdentityBinding requires useAzureSDK: true",
		},
		{
			name: "identity binding with useAzureSDK=false is rejected",
			provider: func() *esapi.AzureKVProvider {
				p := valid()
				p.UseAzureSDK = new(false)
				return p
			}(),
			wantErrMsg: "IdentityBinding requires useAzureSDK: true",
		},
		{
			name: "identity binding without authType is rejected",
			provider: func() *esapi.AzureKVProvider {
				p := valid()
				p.AuthType = nil
				return p
			}(),
			wantErrMsg: "IdentityBinding requires authType: WorkloadIdentity",
		},
		{
			name: "identity binding with service principal auth is rejected",
			provider: func() *esapi.AzureKVProvider {
				p := valid()
				p.AuthType = new(esapi.AzureServicePrincipal)
				return p
			}(),
			wantErrMsg: "IdentityBinding requires authType: WorkloadIdentity",
		},
		{
			name: "identity binding with serviceAccountRef is rejected",
			provider: func() *esapi.AzureKVProvider {
				p := valid()
				p.ServiceAccountRef = &esmeta.ServiceAccountSelector{Name: "eso-keyvault"}
				return p
			}(),
			wantErrMsg: "IdentityBinding does not support serviceAccountRef",
		},
		{
			name: "non-identity-binding method ignores the constraints",
			provider: func() *esapi.AzureKVProvider {
				p := valid()
				p.WorkloadIdentityMethod = esapi.AzureWorkloadIdentityMethodDefault
				p.UseAzureSDK = new(false)
				p.AuthType = new(esapi.AzureServicePrincipal)
				p.ServiceAccountRef = &esmeta.ServiceAccountSelector{Name: "eso-keyvault"}
				return p
			}(),
		},
		{
			name: "omitted method (empty value) ignores the constraints",
			provider: func() *esapi.AzureKVProvider {
				p := valid()
				p.WorkloadIdentityMethod = ""
				p.UseAzureSDK = new(false)
				p.AuthType = new(esapi.AzureServicePrincipal)
				p.ServiceAccountRef = &esmeta.ServiceAccountSelector{Name: "eso-keyvault"}
				return p
			}(),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			obj := marshalAzureKVProvider(t, tc.provider)
			errs, _ := validator.Validate(context.Background(), nil, structural, obj, nil, celPerCallLimit)
			if tc.wantErrMsg != "" {
				require.NotEmpty(t, errs, "expected a CEL validation error containing %q", tc.wantErrMsg)
				assert.Contains(t, errs.ToAggregate().Error(), tc.wantErrMsg)
				return
			}
			assert.Empty(t, errs, "unexpected CEL validation errors: %v", errs.ToAggregate())
		})
	}
}
