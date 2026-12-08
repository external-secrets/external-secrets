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

package gcr

import (
	"context"
	"reflect"
	"testing"
	"time"

	"golang.org/x/oauth2"
	v1 "k8s.io/api/core/v1"
	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
)

func TestGenerate(t *testing.T) {
	type args struct {
		ctx             context.Context
		jsonSpec        *apiextensions.JSON
		kube            client.Client
		namespace       string
		fakeTokenSource func(t *testing.T) tokenSourceFunc
	}
	tests := []struct {
		name    string
		g       *Generator
		args    args
		want    map[string][]byte
		wantErr bool
	}{
		{
			name: "nil spec",
			args: args{
				jsonSpec: nil,
			},
			wantErr: true,
		},
		{
			name: "full spec",
			args: args{
				namespace: "foobar",
				kube: clientfake.NewClientBuilder().WithObjects(&v1.Secret{
					Name:      "example",
					Namespace: "foobar",
					Data: map[string][]byte{
						"foo": []byte("bar"),
					},
				}).Build(),
				fakeTokenSource: func(_ *testing.T) tokenSourceFunc {
					return func(ctx context.Context, auth esv1.GCPSMAuth, projectID string, storeKind string, kube client.Client, namespace string) (oauth2.TokenSource, error) {
						return oauth2.StaticTokenSource(&oauth2.Token{
							AccessToken: "1234",
							Expiry:      time.Unix(5555, 0),
						}), nil
					}
				},
				jsonSpec: &apiextensions.JSON{
					Raw: []byte(`apiVersion: generators.external-secrets.io/v1alpha1
kind: GCRAccessToken
spec:
  projectID: "foobar"
  auth:
    secretRef:
      secretAccessKeySecretRef:
        name: "example"
        key: "foo"
`),
				},
			},
			want: map[string][]byte{
				"username": []byte(defaultLoginUsername),
				"password": []byte("1234"),
				"expiry":   []byte(`5555`),
			},
		},
		{
			name: "workloadIdentityFederation without expirationSeconds passes nil",
			args: args{
				namespace: "foobar",
				kube:      clientfake.NewClientBuilder().Build(),
				fakeTokenSource: func(t *testing.T) tokenSourceFunc {
					t.Helper()
					return func(ctx context.Context, auth esv1.GCPSMAuth, projectID string, storeKind string, kube client.Client, namespace string) (oauth2.TokenSource, error) {
						if auth.WorkloadIdentityFederation == nil {
							t.Fatalf("expected workloadIdentityFederation to be populated")
						}
						if auth.WorkloadIdentityFederation.ExpirationSeconds != nil {
							t.Fatalf("expected nil expirationSeconds, got %d", *auth.WorkloadIdentityFederation.ExpirationSeconds)
						}
						return oauth2.StaticTokenSource(&oauth2.Token{
							AccessToken: "wif-default-token",
							Expiry:      time.Unix(6666, 0),
						}), nil
					}
				},
				jsonSpec: &apiextensions.JSON{
					Raw: []byte(`apiVersion: generators.external-secrets.io/v1alpha1
kind: GCRAccessToken
spec:
  projectID: "foobar"
  auth:
    workloadIdentityFederation:
      audience: "//iam.googleapis.com/projects/123/locations/global/workloadIdentityPools/pool/providers/provider"
      serviceAccountRef:
        name: "token-minter"
        audiences:
          - "//iam.googleapis.com/projects/123/locations/global/workloadIdentityPools/pool/providers/provider"
`),
				},
			},
			want: map[string][]byte{
				"username": []byte(defaultLoginUsername),
				"password": []byte("wif-default-token"),
				"expiry":   []byte(`6666`),
			},
		},
		{
			name: "workloadIdentityFederation with custom expirationSeconds forwards value",
			args: args{
				namespace: "foobar",
				kube:      clientfake.NewClientBuilder().Build(),
				fakeTokenSource: func(t *testing.T) tokenSourceFunc {
					t.Helper()
					return func(ctx context.Context, auth esv1.GCPSMAuth, projectID string, storeKind string, kube client.Client, namespace string) (oauth2.TokenSource, error) {
						if auth.WorkloadIdentityFederation == nil {
							t.Fatalf("expected workloadIdentityFederation to be populated")
						}
						if auth.WorkloadIdentityFederation.ExpirationSeconds == nil || *auth.WorkloadIdentityFederation.ExpirationSeconds != 3600 {
							t.Fatalf("expected expirationSeconds 3600, got %v", auth.WorkloadIdentityFederation.ExpirationSeconds)
						}
						return oauth2.StaticTokenSource(&oauth2.Token{
							AccessToken: "wif-custom-token",
							Expiry:      time.Unix(7777, 0),
						}), nil
					}
				},
				jsonSpec: &apiextensions.JSON{
					Raw: []byte(`apiVersion: generators.external-secrets.io/v1alpha1
kind: GCRAccessToken
spec:
  projectID: "foobar"
  auth:
    workloadIdentityFederation:
      audience: "//iam.googleapis.com/projects/123/locations/global/workloadIdentityPools/pool/providers/provider"
      expirationSeconds: 3600
      serviceAccountRef:
        name: "token-minter"
        audiences:
          - "//iam.googleapis.com/projects/123/locations/global/workloadIdentityPools/pool/providers/provider"
`),
				},
			},
			want: map[string][]byte{
				"username": []byte(defaultLoginUsername),
				"password": []byte("wif-custom-token"),
				"expiry":   []byte(`7777`),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := &Generator{}
			var tokenSource tokenSourceFunc
			if tt.args.fakeTokenSource != nil {
				tokenSource = tt.args.fakeTokenSource(t)
			}
			got, _, err := g.generate(
				tt.args.ctx,
				tt.args.jsonSpec,
				tt.args.kube,
				tt.args.namespace,
				tokenSource)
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
