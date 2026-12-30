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

package acr

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/stretchr/testify/assert"
	v1 "k8s.io/api/core/v1"
	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/external-secrets/external-secrets/providers/v1/azure/keyvault"
)

func TestGenerate(t *testing.T) {
	const (
		testUsername = "11111111-2222-3333-4444-111111111111"
		testURL      = "example.azurecr.io"
	)
	type args struct {
		ctx                 context.Context
		jsonSpec            *apiextensions.JSON
		crClient            client.Client
		kubeClient          kubernetes.Interface
		namespace           string
		accessTokenFetcher  accessTokenFetcher
		refreshTokenFetcher refreshTokenFetcher
		clientSecretCreds   clientSecretCredentialFunc
	}
	tests := []struct {
		name    string
		g       *Generator
		args    args
		want    map[string][]byte
		wantErr bool
	}{
		{
			name: "no spec",
			args: args{
				jsonSpec: nil,
			},
			wantErr: true,
		},
		{
			name: "empty spec",
			args: args{
				jsonSpec: &apiextensions.JSON{},
			},
			wantErr: true,
		},
		{
			name: "return acr access token if scope is defined",
			args: args{
				jsonSpec: &apiextensions.JSON{
					Raw: fmt.Appendf(nil, `apiVersion: generators.external-secrets.io/v1alpha1
kind: ACRAccessToken
spec:
  tenantId: %s
  registry: %s
  scope: "repository:foo:pull,push"
  environmentType: "PublicCloud"
  auth:
    servicePrincipal:
      secretRef:
        clientSecret:
          name: az-secret
          key: clientsecret
        clientId:
          name: az-secret
          key: clientid`, testUsername, testURL),
				},
				crClient: clientfake.NewClientBuilder().WithObjects(&v1.Secret{
					Name:      "az-secret",
					Namespace: "foobar",
					Data: map[string][]byte{
						"clientsecret": []byte("foo"),
						"clientid":     []byte("bar"),
					},
				}).Build(),
				namespace: "foobar",
				ctx:       context.Background(),
				accessTokenFetcher: func(acrRefreshToken, tenantID, registryURL, scope string) (string, error) {
					assert.Equal(t, "acrrefreshtoken", acrRefreshToken)
					assert.Equal(t, tenantID, testUsername)
					assert.Equal(t, registryURL, testURL)
					assert.Equal(t, scope, "repository:foo:pull,push")
					return "acraccesstoken", nil
				},
				refreshTokenFetcher: func(aadAccessToken, tenantID, registryURL string) (string, error) {
					assert.Equal(t, "1234", aadAccessToken)
					assert.Equal(t, tenantID, testUsername)
					assert.Equal(t, registryURL, testURL)
					return "acrrefreshtoken", nil
				},
				clientSecretCreds: func(tenantID, clientID, clientSecret string, options *azidentity.ClientSecretCredentialOptions) (TokenGetter, error) {
					return &FakeTokenGetter{
						token: azcore.AccessToken{
							Token: "1234",
						},
					}, nil
				},
			},
			want: map[string][]byte{
				"username": []byte(defaultLoginUsername),
				"password": []byte("acraccesstoken"),
			},
		},
		{
			name: "return acr refresh token if scope is not defined",
			args: args{
				jsonSpec: &apiextensions.JSON{
					Raw: fmt.Appendf(nil, `apiVersion: generators.external-secrets.io/v1alpha1
kind: ACRAccessToken
spec:
  tenantId: %s
  registry: %s
  environmentType: "PublicCloud"
  auth:
    servicePrincipal:
      secretRef:
        clientSecret:
          name: az-secret
          key: clientsecret
        clientId:
          name: az-secret
          key: clientid`, testUsername, testURL),
				},
				crClient: clientfake.NewClientBuilder().WithObjects(&v1.Secret{
					Name:      "az-secret",
					Namespace: "foobar",
					Data: map[string][]byte{
						"clientsecret": []byte("foo"),
						"clientid":     []byte("bar"),
					},
				}).Build(),
				namespace: "foobar",
				ctx:       context.Background(),
				accessTokenFetcher: func(acrRefreshToken, tenantID, registryURL, scope string) (string, error) {
					t.Fail()
					return "", nil
				},
				refreshTokenFetcher: func(aadAccessToken, tenantID, registryURL string) (string, error) {
					assert.Equal(t, "1234", aadAccessToken)
					assert.Equal(t, tenantID, testUsername)
					assert.Equal(t, registryURL, testURL)
					return "acrrefreshtoken", nil
				},
				clientSecretCreds: func(tenantID, clientID, clientSecret string, options *azidentity.ClientSecretCredentialOptions) (TokenGetter, error) {
					return &FakeTokenGetter{
						token: azcore.AccessToken{
							Token: "1234",
						},
					}, nil
				},
			},
			want: map[string][]byte{
				"username": []byte(defaultLoginUsername),
				"password": []byte("acrrefreshtoken"),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := &Generator{
				clientSecretCreds: tt.args.clientSecretCreds,
			}
			got, _, err := g.generate(
				tt.args.ctx,
				tt.args.jsonSpec,
				tt.args.crClient,
				tt.args.namespace,
				tt.args.kubeClient,
				tt.args.accessTokenFetcher,
				tt.args.refreshTokenFetcher,
			)
			if (err != nil) != tt.wantErr {
				t.Errorf("Generator.Generate() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Generator.Generate() = %v, want %v", got, tt.want)
			}
		})
	}
}

type FakeTokenGetter struct {
	token azcore.AccessToken
	err   error
	// gotScopes, if set, records the scopes of the last GetToken call.
	gotScopes *[]string
}

func (f *FakeTokenGetter) GetToken(_ context.Context, opts policy.TokenRequestOptions) (azcore.AccessToken, error) {
	if f.gotScopes != nil {
		*f.gotScopes = opts.Scopes
	}
	return f.token, f.err
}

func TestResolveAudience(t *testing.T) {
	const custom = "https://containerregistry.azure.net/.default"
	tests := []struct {
		name    string
		custom  string
		envType esv1.AzureEnvironmentType
		// want is the audience for the managed identity and service
		// principal paths, wantWorkloadIdentity for workload identity.
		// The defaults differ per path and must not change. The workload
		// identity defaults keep the bare service management endpoint;
		// NewTokenProvider appends the suffix just as it did before.
		want                 string
		wantWorkloadIdentity string
	}{
		{
			name:                 "public cloud default",
			envType:              esv1.AzureEnvironmentPublicCloud,
			want:                 "https://management.azure.com/.default",
			wantWorkloadIdentity: "https://management.core.windows.net/",
		},
		{
			name:                 "empty environment type defaults to public cloud",
			envType:              "",
			want:                 "https://management.azure.com/.default",
			wantWorkloadIdentity: "https://management.core.windows.net/",
		},
		{
			name:                 "us government cloud default",
			envType:              esv1.AzureEnvironmentUSGovernmentCloud,
			want:                 "https://management.usgovcloudapi.net/.default",
			wantWorkloadIdentity: "https://management.core.usgovcloudapi.net/",
		},
		{
			name:                 "china cloud default",
			envType:              esv1.AzureEnvironmentChinaCloud,
			want:                 "https://management.chinacloudapi.cn/.default",
			wantWorkloadIdentity: "https://management.core.chinacloudapi.cn/",
		},
		{
			name:                 "german cloud default",
			envType:              esv1.AzureEnvironmentGermanCloud,
			want:                 "https://management.microsoftazure.de/.default",
			wantWorkloadIdentity: "https://management.core.cloudapi.de/",
		},
		{
			name:                 "azure stack cloud has no default audience",
			envType:              esv1.AzureEnvironmentAzureStackCloud,
			want:                 "",
			wantWorkloadIdentity: "",
		},
		{
			name:                 "custom audience overrides public cloud default",
			custom:               custom,
			envType:              esv1.AzureEnvironmentPublicCloud,
			want:                 custom,
			wantWorkloadIdentity: custom,
		},
		{
			name:                 "custom audience overrides sovereign cloud default",
			custom:               "https://containerregistry.azure.cn/.default",
			envType:              esv1.AzureEnvironmentChinaCloud,
			want:                 "https://containerregistry.azure.cn/.default",
			wantWorkloadIdentity: "https://containerregistry.azure.cn/.default",
		},
		{
			name:                 "custom audience without suffix",
			custom:               "https://containerregistry.azure.net",
			envType:              esv1.AzureEnvironmentPublicCloud,
			want:                 custom,
			wantWorkloadIdentity: custom,
		},
		{
			name:                 "custom audience with trailing slash and whitespace",
			custom:               " https://containerregistry.azure.net/ ",
			envType:              esv1.AzureEnvironmentPublicCloud,
			want:                 custom,
			wantWorkloadIdentity: custom,
		},
		{
			name:                 "custom audience is trimmed",
			custom:               "  " + custom + " ",
			envType:              esv1.AzureEnvironmentPublicCloud,
			want:                 custom,
			wantWorkloadIdentity: custom,
		},
		{
			name:                 "whitespace-only audience falls back to default",
			custom:               " ",
			envType:              esv1.AzureEnvironmentPublicCloud,
			want:                 "https://management.azure.com/.default",
			wantWorkloadIdentity: "https://management.core.windows.net/",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, resolveAudience(tt.custom, audienceForType(tt.envType)))
			assert.Equal(t, tt.wantWorkloadIdentity, resolveAudience(tt.custom, keyvault.ServiceManagementEndpointForType(tt.envType)))
		})
	}
}

func TestGenerateServicePrincipalAudience(t *testing.T) {
	tests := []struct {
		name       string
		audience   string
		wantScopes []string
	}{
		{
			name:       "custom audience is requested",
			audience:   "https://containerregistry.azure.net/.default",
			wantScopes: []string{"https://containerregistry.azure.net/.default"},
		},
		{
			name:       "custom bare audience is normalized before requesting a token",
			audience:   "https://containerregistry.azure.net",
			wantScopes: []string{"https://containerregistry.azure.net/.default"},
		},
		{
			name:       "custom audience with trailing slash is normalized",
			audience:   " https://containerregistry.azure.net/ ",
			wantScopes: []string{"https://containerregistry.azure.net/.default"},
		},
		{
			name:       "empty audience keeps ARM default",
			audience:   "",
			wantScopes: []string{"https://management.azure.com/.default"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotScopes []string
			g := &Generator{
				clientSecretCreds: func(_, _, _ string, _ *azidentity.ClientSecretCredentialOptions) (TokenGetter, error) {
					return &FakeTokenGetter{
						token:     azcore.AccessToken{Token: "1234"},
						gotScopes: &gotScopes,
					}, nil
				},
			}
			spec := &apiextensions.JSON{
				Raw: fmt.Appendf(nil, `apiVersion: generators.external-secrets.io/v1alpha1
kind: ACRAccessToken
spec:
  tenantId: 11111111-2222-3333-4444-111111111111
  registry: example.azurecr.io
  environmentType: "PublicCloud"
  audience: %q
  auth:
    servicePrincipal:
      secretRef:
        clientSecret:
          name: az-secret
          key: clientsecret
        clientId:
          name: az-secret
          key: clientid`, tt.audience),
			}
			crClient := clientfake.NewClientBuilder().WithObjects(&v1.Secret{
				Name:      "az-secret",
				Namespace: "foobar",
				Data: map[string][]byte{
					"clientsecret": []byte("foo"),
					"clientid":     []byte("bar"),
				},
			}).Build()
			got, _, err := g.generate(
				context.Background(),
				spec,
				crClient,
				"foobar",
				nil,
				func(_, _, _, _ string) (string, error) { return "", nil },
				func(_, _, _ string) (string, error) { return "acrrefreshtoken", nil },
			)
			assert.NoError(t, err)
			assert.Equal(t, tt.wantScopes, gotScopes)
			assert.Equal(t, []byte("acrrefreshtoken"), got["password"])
		})
	}
}
