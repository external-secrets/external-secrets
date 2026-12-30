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

package aws

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esmeta "github.com/external-secrets/external-secrets/apis/meta/v1"
	awsauth "github.com/external-secrets/external-secrets/providers/v1/aws/auth"
	"github.com/external-secrets/external-secrets/providers/v1/aws/parameterstore"
	"github.com/external-secrets/external-secrets/providers/v1/aws/secretsmanager"
)

func TestProvider(t *testing.T) {
	cl := clientfake.NewClientBuilder().Build()
	p := NewProvider().(*Provider)

	// inject fake static credentials because we test
	// if we are able to get credentials when constructing the client
	// see #415
	t.Setenv("AWS_ACCESS_KEY_ID", "1234")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "1234")

	tbl := []struct {
		test    string
		store   esv1.GenericStore
		expType any
		expErr  bool
	}{
		{
			test:   "should not create provider due to nil store",
			store:  nil,
			expErr: true,
		},
		{
			test:   "should not create provider due to missing provider",
			expErr: true,
			store: &esv1.SecretStore{
				Spec: esv1.SecretStoreSpec{},
			},
		},
		{
			test:   "should not create provider due to missing provider field",
			expErr: true,
			store: &esv1.SecretStore{
				Spec: esv1.SecretStoreSpec{
					Provider: &esv1.SecretStoreProvider{},
				},
			},
		},
		{
			test:    "should create parameter store client",
			expErr:  false,
			expType: &parameterstore.ParameterStore{},
			store: &esv1.SecretStore{
				Spec: esv1.SecretStoreSpec{
					Provider: &esv1.SecretStoreProvider{
						AWS: &esv1.AWSProvider{
							Service: esv1.AWSServiceParameterStore,
						},
					},
				},
			},
		},
		{
			test:    "should create secretsmanager client",
			expErr:  false,
			expType: &secretsmanager.SecretsManager{},
			store: &esv1.SecretStore{
				Spec: esv1.SecretStoreSpec{
					Provider: &esv1.SecretStoreProvider{
						AWS: &esv1.AWSProvider{
							Service: esv1.AWSServiceSecretsManager,
						},
					},
				},
			},
		},
		{
			test:   "invalid service should return an error",
			expErr: true,
			store: &esv1.SecretStore{
				Spec: esv1.SecretStoreSpec{
					Provider: &esv1.SecretStoreProvider{
						AWS: &esv1.AWSProvider{
							Service: "HIHIHIHHEHEHEHEHEHE",
						},
					},
				},
			},
		},
		{
			test:   "newSession error should be returned",
			expErr: true,
			store: &esv1.SecretStore{
				Spec: esv1.SecretStoreSpec{
					Provider: &esv1.SecretStoreProvider{
						AWS: &esv1.AWSProvider{
							Service: esv1.AWSServiceParameterStore,
							Auth: esv1.AWSAuth{
								SecretRef: &esv1.AWSAuthSecretRef{
									AccessKeyID: esmeta.SecretKeySelector{
										Name:      "foo",
										Namespace: aws.String("NOOP"),
									},
								},
							},
						},
					},
				},
			},
		},
	}
	for i := range tbl {
		row := tbl[i]
		t.Run(row.test, func(t *testing.T) {
			sc, err := p.NewClient(context.TODO(), row.store, cl, "foo")
			if row.expErr {
				assert.Error(t, err)
				assert.Nil(t, sc)
			} else {
				assert.Nil(t, err)
				assert.NotNil(t, sc)
				assert.IsType(t, row.expType, sc)
			}
		})
	}
}

const (
	validRegion                  = "eu-central-1"
	validFipsSecretManagerRegion = "us-east-1-fips"
	validFipsSsmRegion           = "fips-us-east-1"
)

func TestValidateStore(t *testing.T) {
	type args struct {
		store esv1.GenericStore
	}
	tests := []struct {
		name    string
		args    args
		wantErr bool
	}{
		{
			name:    "invalid region",
			wantErr: true,
			args: args{
				store: &esv1.SecretStore{
					Spec: esv1.SecretStoreSpec{
						Provider: &esv1.SecretStoreProvider{
							AWS: &esv1.AWSProvider{
								Region: "noop.",
							},
						},
					},
				},
			},
		},
		{
			name: "valid region secrets manager",
			args: args{
				store: &esv1.SecretStore{
					Spec: esv1.SecretStoreSpec{
						Provider: &esv1.SecretStoreProvider{
							AWS: &esv1.AWSProvider{
								Region:  validRegion,
								Service: esv1.AWSServiceSecretsManager,
							},
						},
					},
				},
			},
		},
		{
			name: "valid fips region secrets manager",
			args: args{
				store: &esv1.SecretStore{
					Spec: esv1.SecretStoreSpec{
						Provider: &esv1.SecretStoreProvider{
							AWS: &esv1.AWSProvider{
								Region:  validFipsSecretManagerRegion,
								Service: esv1.AWSServiceSecretsManager,
							},
						},
					},
				},
			},
		},
		{
			name: "valid fips region parameter store",
			args: args{
				store: &esv1.SecretStore{
					Spec: esv1.SecretStoreSpec{
						Provider: &esv1.SecretStoreProvider{
							AWS: &esv1.AWSProvider{
								Region:  validFipsSsmRegion,
								Service: esv1.AWSServiceParameterStore,
							},
						},
					},
				},
			},
		},
		{
			name: "valid secretsmanager config: force delete without recovery",
			args: args{
				store: &esv1.SecretStore{
					Spec: esv1.SecretStoreSpec{
						Provider: &esv1.SecretStoreProvider{
							AWS: &esv1.AWSProvider{
								Region:  validRegion,
								Service: esv1.AWSServiceSecretsManager,
								SecretsManager: &esv1.SecretsManager{
									ForceDeleteWithoutRecovery: true,
								},
							},
						},
					},
				},
			},
		},
		{
			name: "valid secretsmanager config: recovery window",
			args: args{
				store: &esv1.SecretStore{
					Spec: esv1.SecretStoreSpec{
						Provider: &esv1.SecretStoreProvider{
							AWS: &esv1.AWSProvider{
								Region:  validRegion,
								Service: esv1.AWSServiceSecretsManager,
								SecretsManager: &esv1.SecretsManager{
									RecoveryWindowInDays: 30,
								},
							},
						},
					},
				},
			},
		},
		{
			name:    "invalid static creds auth / AccessKeyID",
			wantErr: true,
			args: args{
				store: &esv1.SecretStore{
					Spec: esv1.SecretStoreSpec{
						Provider: &esv1.SecretStoreProvider{
							AWS: &esv1.AWSProvider{
								Region:  validRegion,
								Service: esv1.AWSServiceSecretsManager,
								Auth: esv1.AWSAuth{
									SecretRef: &esv1.AWSAuthSecretRef{
										AccessKeyID: esmeta.SecretKeySelector{
											Name:      "foobar",
											Namespace: new("unacceptable"),
										},
									},
								},
							},
						},
					},
				},
			},
		},
		{
			name:    "invalid static creds auth / SecretAccessKey",
			wantErr: true,
			args: args{
				store: &esv1.SecretStore{
					Spec: esv1.SecretStoreSpec{
						Provider: &esv1.SecretStoreProvider{
							AWS: &esv1.AWSProvider{
								Region:  validRegion,
								Service: esv1.AWSServiceSecretsManager,
								Auth: esv1.AWSAuth{
									SecretRef: &esv1.AWSAuthSecretRef{
										SecretAccessKey: esmeta.SecretKeySelector{
											Name:      "foobar",
											Namespace: new("unacceptable"),
										},
									},
								},
							},
						},
					},
				},
			},
		},
		{
			name:    "referentAuth static creds / SecretAccessKey without namespace",
			wantErr: false,
			args: args{
				store: &esv1.ClusterSecretStore{
					Kind: esv1.ClusterSecretStoreKind,
					Spec: esv1.SecretStoreSpec{
						Provider: &esv1.SecretStoreProvider{
							AWS: &esv1.AWSProvider{
								Region:  validRegion,
								Service: esv1.AWSServiceSecretsManager,
								Auth: esv1.AWSAuth{
									SecretRef: &esv1.AWSAuthSecretRef{
										SecretAccessKey: esmeta.SecretKeySelector{
											Name: "foobar",
										},
									},
								},
							},
						},
					},
				},
			},
		},
		{
			name:    "referentAuth static creds / AccessKeyID without namespace",
			wantErr: false,
			args: args{
				store: &esv1.ClusterSecretStore{
					Kind: esv1.ClusterSecretStoreKind,
					Spec: esv1.SecretStoreSpec{
						Provider: &esv1.SecretStoreProvider{
							AWS: &esv1.AWSProvider{
								Region:  validRegion,
								Service: esv1.AWSServiceSecretsManager,
								Auth: esv1.AWSAuth{
									SecretRef: &esv1.AWSAuthSecretRef{
										AccessKeyID: esmeta.SecretKeySelector{
											Name: "foobar",
										},
									},
								},
							},
						},
					},
				},
			},
		},
		{
			name:    "referentAuth jwt: sa selector without namespace",
			wantErr: false,
			args: args{
				store: &esv1.ClusterSecretStore{
					Kind: esv1.ClusterSecretStoreKind,
					Spec: esv1.SecretStoreSpec{
						Provider: &esv1.SecretStoreProvider{
							AWS: &esv1.AWSProvider{
								Region:  validRegion,
								Service: esv1.AWSServiceSecretsManager,
								Auth: esv1.AWSAuth{
									JWTAuth: &esv1.AWSJWTAuth{
										ServiceAccountRef: &esmeta.ServiceAccountSelector{
											Name: "foobar",
										},
									},
								},
							},
						},
					},
				},
			},
		},
		{
			name:    "invalid jwt auth: not allowed sa selector namespace",
			wantErr: true,
			args: args{
				store: &esv1.SecretStore{
					Spec: esv1.SecretStoreSpec{
						Provider: &esv1.SecretStoreProvider{
							AWS: &esv1.AWSProvider{
								Region:  validRegion,
								Service: esv1.AWSServiceSecretsManager,
								Auth: esv1.AWSAuth{
									JWTAuth: &esv1.AWSJWTAuth{
										ServiceAccountRef: &esmeta.ServiceAccountSelector{
											Name:      "foobar",
											Namespace: new("unacceptable"),
										},
									},
								},
							},
						},
					},
				},
			},
		},
		{
			name:    "valid jwt auth: secret ref with roleArn",
			wantErr: false,
			args: args{
				store: &esv1.SecretStore{
					Spec: esv1.SecretStoreSpec{
						Provider: &esv1.SecretStoreProvider{
							AWS: &esv1.AWSProvider{
								Region:  validRegion,
								Service: esv1.AWSServiceSecretsManager,
								Auth: esv1.AWSAuth{
									JWTAuth: &esv1.AWSJWTAuth{
										OIDCToken: &esv1.AWSOIDCTokenAuth{
											SecretRef: esmeta.SecretKeySelector{Name: "jwt", Key: "token"},
											RoleArn:   "arn:aws:iam::123456789012:role/oidc",
										},
									},
								},
							},
						},
					},
				},
			},
		},
		{
			name:    "referentAuth jwt: secret ref without namespace",
			wantErr: false,
			args: args{
				store: &esv1.ClusterSecretStore{
					Kind: esv1.ClusterSecretStoreKind,
					Spec: esv1.SecretStoreSpec{
						Provider: &esv1.SecretStoreProvider{
							AWS: &esv1.AWSProvider{
								Region:  validRegion,
								Service: esv1.AWSServiceSecretsManager,
								Auth: esv1.AWSAuth{
									JWTAuth: &esv1.AWSJWTAuth{
										OIDCToken: &esv1.AWSOIDCTokenAuth{
											SecretRef: esmeta.SecretKeySelector{Name: "jwt", Key: "token"},
											RoleArn:   "arn:aws:iam::123456789012:role/oidc",
										},
									},
								},
							},
						},
					},
				},
			},
		},
		{
			name:    "invalid jwt auth: secret ref without roleArn",
			wantErr: true,
			args: args{
				store: &esv1.SecretStore{
					Spec: esv1.SecretStoreSpec{
						Provider: &esv1.SecretStoreProvider{
							AWS: &esv1.AWSProvider{
								Region:  validRegion,
								Service: esv1.AWSServiceSecretsManager,
								Auth: esv1.AWSAuth{
									JWTAuth: &esv1.AWSJWTAuth{
										OIDCToken: &esv1.AWSOIDCTokenAuth{
											SecretRef: esmeta.SecretKeySelector{Name: "jwt", Key: "token"},
										},
									},
								},
							},
						},
					},
				},
			},
		},
		{
			name:    "invalid jwt auth: not allowed secret ref namespace",
			wantErr: true,
			args: args{
				store: &esv1.SecretStore{
					Spec: esv1.SecretStoreSpec{
						Provider: &esv1.SecretStoreProvider{
							AWS: &esv1.AWSProvider{
								Region:  validRegion,
								Service: esv1.AWSServiceSecretsManager,
								Auth: esv1.AWSAuth{
									JWTAuth: &esv1.AWSJWTAuth{
										OIDCToken: &esv1.AWSOIDCTokenAuth{
											SecretRef: esmeta.SecretKeySelector{Name: "jwt", Key: "token", Namespace: new("unacceptable")},
											RoleArn:   "arn:aws:iam::123456789012:role/oidc",
										},
									},
								},
							},
						},
					},
				},
			},
		},
		{
			name:    "invalid jwt auth: both service account ref and oidc token",
			wantErr: true,
			args: args{
				store: &esv1.SecretStore{
					Spec: esv1.SecretStoreSpec{
						Provider: &esv1.SecretStoreProvider{
							AWS: &esv1.AWSProvider{
								Region:  validRegion,
								Service: esv1.AWSServiceSecretsManager,
								Auth: esv1.AWSAuth{
									JWTAuth: &esv1.AWSJWTAuth{
										ServiceAccountRef: &esmeta.ServiceAccountSelector{Name: "foobar"},
										OIDCToken: &esv1.AWSOIDCTokenAuth{
											SecretRef: esmeta.SecretKeySelector{Name: "jwt", Key: "token"},
											RoleArn:   "arn:aws:iam::123456789012:role/oidc",
										},
									},
								},
							},
						},
					},
				},
			},
		},
		{
			name:    "invalid jwt auth: neither service account ref nor oidc token",
			wantErr: true,
			args: args{
				store: &esv1.SecretStore{
					Spec: esv1.SecretStoreSpec{
						Provider: &esv1.SecretStoreProvider{
							AWS: &esv1.AWSProvider{
								Region:  validRegion,
								Service: esv1.AWSServiceSecretsManager,
								Auth: esv1.AWSAuth{
									JWTAuth: &esv1.AWSJWTAuth{},
								},
							},
						},
					},
				},
			},
		},
		{
			name:    "invalid SecretsManager config: conflicting settings",
			wantErr: true,
			args: args{
				store: &esv1.SecretStore{
					Spec: esv1.SecretStoreSpec{
						Provider: &esv1.SecretStoreProvider{
							AWS: &esv1.AWSProvider{
								Region:  validRegion,
								Service: esv1.AWSServiceSecretsManager,
								SecretsManager: &esv1.SecretsManager{
									ForceDeleteWithoutRecovery: true,
									RecoveryWindowInDays:       7,
								},
							},
						},
					},
				},
			},
		},
		{
			name:    "invalid SecretsManager config: recovery window too small",
			wantErr: true,
			args: args{
				store: &esv1.SecretStore{
					Spec: esv1.SecretStoreSpec{
						Provider: &esv1.SecretStoreProvider{
							AWS: &esv1.AWSProvider{
								Region:  validRegion,
								Service: esv1.AWSServiceSecretsManager,
								SecretsManager: &esv1.SecretsManager{
									RecoveryWindowInDays: 6,
								},
							},
						},
					},
				},
			},
		},
		{
			name:    "invalid SecretsManager config: recovery window too big",
			wantErr: true,
			args: args{
				store: &esv1.SecretStore{
					Spec: esv1.SecretStoreSpec{
						Provider: &esv1.SecretStoreProvider{
							AWS: &esv1.AWSProvider{
								Region:  validRegion,
								Service: esv1.AWSServiceSecretsManager,
								SecretsManager: &esv1.SecretsManager{
									RecoveryWindowInDays: 31,
								},
							},
						},
					},
				},
			},
		},
		{
			name: "valid region certificate manager",
			args: args{
				store: &esv1.SecretStore{
					Spec: esv1.SecretStoreSpec{
						Provider: &esv1.SecretStoreProvider{
							AWS: &esv1.AWSProvider{
								Region:  validRegion,
								Service: esv1.AWSServiceCertificateManager,
							},
						},
					},
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &Provider{}
			if _, err := p.ValidateStore(tt.args.store); (err != nil) != tt.wantErr {
				t.Errorf("Provider.ValidateStore() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestValidRetryInput(t *testing.T) {
	invalid := "Invalid"
	spec := &esv1.SecretStore{
		Spec: esv1.SecretStoreSpec{
			Provider: &esv1.SecretStoreProvider{
				AWS: &esv1.AWSProvider{
					Service: "ParameterStore",
					Region:  validRegion,
					Auth: esv1.AWSAuth{
						SecretRef: &esv1.AWSAuthSecretRef{
							SecretAccessKey: esmeta.SecretKeySelector{
								Name: "creds",
								Key:  "sak",
							},
							AccessKeyID: esmeta.SecretKeySelector{
								Name: "creds",
								Key:  "ak",
							},
						},
					},
				},
			},
			RetrySettings: &esv1.SecretStoreRetrySettings{
				RetryInterval: &invalid,
			},
		},
	}

	expected := fmt.Sprintf("unable to initialize aws provider: time: invalid duration %q", invalid)
	ctx := context.TODO()

	kube := clientfake.NewClientBuilder().WithObjects(&corev1.Secret{
		Name:      "creds",
		Namespace: "default",
		Data: map[string][]byte{
			"sak": []byte("OK"),
			"ak":  []byte("OK"),
		},
	}).Build()
	provider := func(*aws.Config) awsauth.STSprovider { return nil }

	p := NewProvider().(*Provider)
	_, err := p.newClient(ctx, spec, kube, "default", provider)

	if !ErrorContains(err, expected) {
		t.Errorf("CheckValidRetryInput unexpected error: %s, expected: '%s'", err.Error(), expected)
	}
}

func ErrorContains(out error, want string) bool {
	if out == nil {
		return want == ""
	}
	if want == "" {
		return false
	}
	return strings.Contains(out.Error(), want)
}

func TestBuildSessionTags(t *testing.T) {
	tests := []struct {
		name       string
		customTags map[string]string
		namespace  string
		storeName  string
		storeKind  string
		expected   []*esv1.Tag
	}{
		{
			name:       "simple mode - no custom tags, adds namespace and store",
			customTags: nil,
			namespace:  "test-namespace",
			storeName:  "test-store",
			storeKind:  "TestSecretStore",
			expected: []*esv1.Tag{
				{Key: "esoNamespace", Value: "test-namespace"},
				{Key: "esoStoreName", Value: "test-store"},
				{Key: "esoStoreKind", Value: "TestSecretStore"},
			},
		},
		{
			name: "custom mode - merges custom tags with namespace and store",
			customTags: map[string]string{
				"env":  "prod",
				"team": "platform",
			},
			namespace: "test-namespace",
			storeName: "test-store",
			storeKind: "TestSecretStore",
			expected: []*esv1.Tag{
				{Key: "env", Value: "prod"},
				{Key: "esoNamespace", Value: "test-namespace"},
				{Key: "esoStoreName", Value: "test-store"},
				{Key: "esoStoreKind", Value: "TestSecretStore"},
				{Key: "team", Value: "platform"},
			},
		},
		{
			name: "custom mode - empty key/value pairs are skipped",
			customTags: map[string]string{
				"valid":  "tag",
				"":       "no-key",
				"no-val": "",
			},
			namespace: "test-namespace",
			storeName: "test-store",
			storeKind: "TestSecretStore",
			expected: []*esv1.Tag{
				{Key: "esoNamespace", Value: "test-namespace"},
				{Key: "esoStoreName", Value: "test-store"},
				{Key: "esoStoreKind", Value: "TestSecretStore"},
				{Key: "valid", Value: "tag"},
			},
		},
		{
			name: "custom mode - esoNamespace/esoStoreName in custom tags are overridden",
			customTags: map[string]string{
				"esoNamespace": "should-be-overridden",
				"esoStoreName": "should-be-overridden",
			},
			namespace: "real-namespace",
			storeName: "real-store",
			storeKind: "TestSecretStore",
			expected: []*esv1.Tag{
				{Key: "esoNamespace", Value: "real-namespace"},
				{Key: "esoStoreName", Value: "real-store"},
				{Key: "esoStoreKind", Value: "TestSecretStore"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := buildSessionTags(tt.customTags, tt.namespace, tt.storeName, tt.storeKind)

			sortTags(result)
			sortTags(tt.expected)

			assert.Equal(t, tt.expected, result)
		})
	}
}

func sortTags(tags []*esv1.Tag) {
	sort.Slice(tags, func(i, j int) bool {
		return tags[i].Key < tags[j].Key
	})
}

func TestCapabilitiesPerService(t *testing.T) {
	store := func(service esv1.AWSServiceType) esv1.GenericStore {
		return &esv1.SecretStore{Spec: esv1.SecretStoreSpec{Provider: &esv1.SecretStoreProvider{AWS: &esv1.AWSProvider{Service: service}}}}
	}
	p := &Provider{}
	assert.Contains(t, p.Capabilities(store(esv1.AWSServiceParameterStore)), esv1.CapabilityGetAllSecrets)
	assert.NotContains(t, p.Capabilities(store(esv1.AWSServiceCertificateManager)), esv1.CapabilityGetAllSecrets)
	assert.Contains(t, p.Capabilities(store(esv1.AWSServiceCertificateManager)), esv1.CapabilityPushSecret)
}
