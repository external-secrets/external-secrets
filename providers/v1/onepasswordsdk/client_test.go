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

package onepasswordsdk

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/1password/onepassword-sdk-go"
	"github.com/hashicorp/golang-lru/v2/expirable"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"

	v1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/external-secrets/external-secrets/apis/externalsecrets/v1alpha1"
	esmeta "github.com/external-secrets/external-secrets/apis/meta/v1"
)

func TestProviderGetSecret(t *testing.T) {
	tests := []struct {
		name        string
		ref         v1.ExternalSecretDataRemoteRef
		want        []byte
		assertError func(t *testing.T, err error)
		client      func() *onepassword.Client
	}{
		{
			name: "get secret successfully",
			client: func() *onepassword.Client {
				fc := &fakeClient{
					resolveResult: "secret",
				}
				return &onepassword.Client{
					SecretsAPI: fc,
					VaultsAPI:  fc,
				}
			},
			assertError: func(t *testing.T, err error) {
				require.NoError(t, err)
			},
			ref: v1.ExternalSecretDataRemoteRef{
				Key: "secret",
			},
			want: []byte("secret"),
		},
		{
			name: "get secret with error",
			client: func() *onepassword.Client {
				fc := &fakeClient{
					resolveError: errors.New("fobar"),
				}
				return &onepassword.Client{
					SecretsAPI: fc,
					VaultsAPI:  fc,
				}
			},
			assertError: func(t *testing.T, err error) {
				require.ErrorContains(t, err, "fobar")
			},
			ref: v1.ExternalSecretDataRemoteRef{
				Key: "secret",
			},
		},
		{
			name: "get secret version not implemented",
			client: func() *onepassword.Client {
				fc := &fakeClient{
					resolveResult: "secret",
				}
				return &onepassword.Client{
					SecretsAPI: fc,
					VaultsAPI:  fc,
				}
			},
			ref: v1.ExternalSecretDataRemoteRef{
				Key:     "secret",
				Version: "1",
			},
			assertError: func(t *testing.T, err error) {
				require.ErrorContains(t, err, "is not implemented in the 1Password SDK provider")
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &SecretsClient{
				client:       tt.client(),
				targetPrefix: "op://vault/",
			}
			got, err := p.GetSecret(t.Context(), tt.ref)
			tt.assertError(t, err)
			require.Equal(t, string(got), string(tt.want))
		})
	}
}

func TestProviderGetSecretMap(t *testing.T) {
	tests := []struct {
		name        string
		ref         v1.ExternalSecretDataRemoteRef
		want        map[string][]byte
		assertError func(t *testing.T, err error)
		client      func() *onepassword.Client
	}{
		{
			name: "get secret successfully for files",
			client: func() *onepassword.Client {
				fc := &fakeClient{}
				fl := &fakeLister{
					listAllResult: []onepassword.ItemOverview{
						{
							ID:       "test-item-id",
							Title:    "key",
							Category: "login",
							VaultID:  "vault-id",
						},
					},
					getResult: onepassword.Item{
						ID:       "test-item-id",
						Title:    "key",
						Category: "login",
						VaultID:  "vault-id",
						Files: []onepassword.ItemFile{
							{
								Attributes: onepassword.FileAttributes{
									Name: "name",
									ID:   "id",
								},
								FieldID: "field-id",
							},
						},
					},
					fileLister: &fakeFileLister{
						readContent: []byte("content"),
					},
				}
				return &onepassword.Client{
					SecretsAPI: fc,
					ItemsAPI:   fl,
					VaultsAPI:  fc,
				}
			},
			assertError: func(t *testing.T, err error) {
				require.NoError(t, err)
			},
			ref: v1.ExternalSecretDataRemoteRef{
				Key:      "key",
				Property: "file/name",
			},
			want: map[string][]byte{
				"name": []byte("content"),
			},
		},
		{
			name: "get secret successfully for fields",
			client: func() *onepassword.Client {
				fc := &fakeClient{}
				fl := &fakeLister{
					listAllResult: []onepassword.ItemOverview{
						{
							ID:       "test-item-id",
							Title:    "key",
							Category: "login",
							VaultID:  "vault-id",
						},
					},
					getResult: onepassword.Item{
						ID:       "test-item-id",
						Title:    "key",
						Category: "login",
						VaultID:  "vault-id",
						Fields: []onepassword.ItemField{
							{
								ID:        "field-id",
								Title:     "name",
								FieldType: onepassword.ItemFieldTypeConcealed,
								Value:     "value",
							},
						},
					},
					fileLister: &fakeFileLister{
						readContent: []byte("content"),
					},
				}
				return &onepassword.Client{
					SecretsAPI: fc,
					ItemsAPI:   fl,
					VaultsAPI:  fc,
				}
			},
			assertError: func(t *testing.T, err error) {
				require.NoError(t, err)
			},
			ref: v1.ExternalSecretDataRemoteRef{
				Key:      "key",
				Property: "field/name",
			},
			want: map[string][]byte{
				"name": []byte("value"),
			},
		},
		{
			name: "get secret fails with fields with same title",
			client: func() *onepassword.Client {
				fc := &fakeClient{}
				fl := &fakeLister{
					listAllResult: []onepassword.ItemOverview{
						{
							ID:       "test-item-id",
							Title:    "key",
							Category: "login",
							VaultID:  "vault-id",
						},
					},
					getResult: onepassword.Item{
						ID:       "test-item-id",
						Title:    "key",
						Category: "login",
						VaultID:  "vault-id",
						Fields: []onepassword.ItemField{
							{
								ID:        "field-id",
								Title:     "name",
								FieldType: onepassword.ItemFieldTypeConcealed,
								Value:     "value",
							},
							{
								ID:        "field-id",
								Title:     "name",
								FieldType: onepassword.ItemFieldTypeConcealed,
								Value:     "value",
							},
						},
					},
					fileLister: &fakeFileLister{
						readContent: []byte("content"),
					},
				}
				return &onepassword.Client{
					SecretsAPI: fc,
					ItemsAPI:   fl,
					VaultsAPI:  fc,
				}
			},
			assertError: func(t *testing.T, err error) {
				require.ErrorContains(t, err, "found more than 1 fields with title 'name', got 2")
			},
			ref: v1.ExternalSecretDataRemoteRef{
				Key:      "key",
				Property: "field/name",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &SecretsClient{
				client:       tt.client(),
				targetPrefix: "op://vault/",
			}
			got, err := p.GetSecretMap(t.Context(), tt.ref)
			tt.assertError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestProviderValidate(t *testing.T) {
	tests := []struct {
		name         string
		want         v1.ValidationResult
		assertError  func(t *testing.T, err error)
		client       func() *onepassword.Client
		targetPrefix string
	}{
		{
			name: "validate successfully",
			client: func() *onepassword.Client {
				fc := &fakeClient{
					listAllResult: []onepassword.VaultOverview{
						{
							ID:    "test",
							Title: "test",
						},
					},
				}

				return &onepassword.Client{
					SecretsAPI: fc,
					VaultsAPI:  fc,
				}
			},
			want: v1.ValidationResultReady,
			assertError: func(t *testing.T, err error) {
				require.NoError(t, err)
			},
			targetPrefix: "op://vault/",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &SecretsClient{
				client:       tt.client(),
				targetPrefix: tt.targetPrefix,
			}
			got, err := p.Validate()
			tt.assertError(t, err)
			require.Equal(t, got, tt.want)
		})
	}
}

func TestPushSecret(t *testing.T) {
	fc := &fakeClient{
		listAllResult: []onepassword.VaultOverview{
			{
				ID:    "test",
				Title: "test",
			},
		},
	}

	tests := []struct {
		name         string
		ref          v1alpha1.PushSecretData
		secret       *corev1.Secret
		assertError  func(t *testing.T, err error)
		lister       func() *fakeLister
		assertLister func(t *testing.T, lister *fakeLister)
	}{
		{
			name: "create is called",
			lister: func() *fakeLister {
				return &fakeLister{
					listAllResult: []onepassword.ItemOverview{},
				}
			},
			secret: &corev1.Secret{
				Data: map[string][]byte{
					"foo": []byte("bar"),
				},
				Name:      "secret",
				Namespace: "default",
			},
			ref: v1alpha1.PushSecretData{
				Match: v1alpha1.PushSecretMatch{
					SecretKey: "foo",
					RemoteRef: v1alpha1.PushSecretRemoteRef{
						RemoteKey: "key",
					},
				},
			},
			assertError: func(t *testing.T, err error) {
				require.NoError(t, err)
			},
			assertLister: func(t *testing.T, lister *fakeLister) {
				assert.True(t, lister.createCalled)
			},
		},
		{
			name: "update is called",
			lister: func() *fakeLister {
				return &fakeLister{
					listAllResult: []onepassword.ItemOverview{
						{
							ID:       "test-item-id",
							Title:    "key",
							Category: "login",
							VaultID:  "vault-id",
						},
					},
				}
			},
			secret: &corev1.Secret{
				Data: map[string][]byte{
					"foo": []byte("bar"),
				},
				Name:      "secret",
				Namespace: "default",
			},
			ref: v1alpha1.PushSecretData{
				Match: v1alpha1.PushSecretMatch{
					SecretKey: "foo",
					RemoteRef: v1alpha1.PushSecretRemoteRef{
						RemoteKey: "key",
					},
				},
			},
			assertError: func(t *testing.T, err error) {
				require.NoError(t, err)
			},
			assertLister: func(t *testing.T, lister *fakeLister) {
				assert.True(t, lister.putCalled)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			lister := tt.lister()
			p := &SecretsClient{
				client: &onepassword.Client{
					SecretsAPI: fc,
					VaultsAPI:  fc,
					ItemsAPI:   lister,
				},
			}

			err := p.PushSecret(ctx, tt.secret, tt.ref)
			tt.assertError(t, err)
			tt.assertLister(t, lister)
		})
	}
}

func TestDeleteItemField(t *testing.T) {
	fc := &fakeClient{
		listAllResult: []onepassword.VaultOverview{
			{
				ID:    "test",
				Title: "test",
			},
		},
	}

	testCases := []struct {
		name         string
		lister       func() *fakeLister
		ref          *v1alpha1.PushSecretRemoteRef
		assertError  func(t *testing.T, err error)
		assertLister func(t *testing.T, lister *fakeLister)
	}{
		{
			name: "update is called",
			ref: &v1alpha1.PushSecretRemoteRef{
				RemoteKey: "key",
				Property:  "password",
			},
			assertLister: func(t *testing.T, lister *fakeLister) {
				require.True(t, lister.putCalled)
			},
			lister: func() *fakeLister {
				fl := &fakeLister{
					listAllResult: []onepassword.ItemOverview{
						{
							ID:       "test-item-id",
							Title:    "key",
							Category: "login",
							VaultID:  "vault-id",
						},
					},
					getResult: onepassword.Item{
						ID:       "test-item-id",
						Title:    "key",
						Category: "login",
						VaultID:  "vault-id",
						Fields: []onepassword.ItemField{
							{
								ID:        "field-1",
								Title:     "password",
								FieldType: onepassword.ItemFieldTypeConcealed,
								Value:     "password",
							},
							{
								ID:        "field-2",
								Title:     "other-field",
								FieldType: onepassword.ItemFieldTypeConcealed,
								Value:     "username",
							},
						},
					},
				}

				return fl
			},
			assertError: func(t *testing.T, err error) {
				require.NoError(t, err)
			},
		},
		{
			name: "delete is called",
			ref: &v1alpha1.PushSecretRemoteRef{
				RemoteKey: "key",
				Property:  "password",
			},
			assertLister: func(t *testing.T, lister *fakeLister) {
				require.True(t, lister.deleteCalled, "delete should have been called as the item should have existed")
			},
			lister: func() *fakeLister {
				fl := &fakeLister{
					listAllResult: []onepassword.ItemOverview{
						{
							ID:       "test-item-id",
							Title:    "key",
							Category: "login",
							VaultID:  "vault-id",
						},
					},
					getResult: onepassword.Item{
						ID:       "test-item-id",
						Title:    "key",
						Category: "login",
						VaultID:  "vault-id",
						Fields: []onepassword.ItemField{
							{
								ID:        "field-1",
								Title:     "password",
								FieldType: onepassword.ItemFieldTypeConcealed,
								Value:     "password",
							},
						},
					},
				}

				return fl
			},
			assertError: func(t *testing.T, err error) {
				require.NoError(t, err)
			},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			ctx := t.Context()
			lister := testCase.lister()
			p := &SecretsClient{
				client: &onepassword.Client{
					SecretsAPI: fc,
					VaultsAPI:  fc,
					ItemsAPI:   lister,
				},
			}

			testCase.assertError(t, p.DeleteSecret(ctx, testCase.ref))
			testCase.assertLister(t, lister)
		})
	}
}

func TestGetVault(t *testing.T) {
	fc := &fakeClient{
		listAllResult: []onepassword.VaultOverview{
			{
				ID:    "vault-id",
				Title: "vault-title",
			},
		},
	}

	p := &SecretsClient{
		client: &onepassword.Client{
			VaultsAPI: fc,
		},
	}

	titleOrUuids := []string{"vault-title", "vault-id"}

	for _, titleOrUuid := range titleOrUuids {
		t.Run(titleOrUuid, func(t *testing.T) {
			vaultID, err := p.GetVault(t.Context(), titleOrUuid)
			require.NoError(t, err)
			require.Equal(t, fc.listAllResult[0].ID, vaultID)
		})
	}
}

type fakeLister struct {
	listAllResult    []onepassword.ItemOverview
	listErr          error
	createCalled     bool
	createdFieldType onepassword.ItemFieldType
	createdParams    onepassword.ItemCreateParams
	putCalled        bool
	putItem          onepassword.Item
	deleteCalled     bool
	getResult        onepassword.Item
	getErr           error
	fileLister       onepassword.ItemsFilesAPI
}

func (f *fakeLister) Create(ctx context.Context, params onepassword.ItemCreateParams) (onepassword.Item, error) {
	f.createCalled = true
	f.createdParams = params
	if len(params.Fields) > 0 {
		f.createdFieldType = params.Fields[0].FieldType
	}
	return onepassword.Item{}, nil
}

func (f *fakeLister) Get(ctx context.Context, vaultID, itemID string) (onepassword.Item, error) {
	return f.getResult, f.getErr
}

func (f *fakeLister) Put(ctx context.Context, item onepassword.Item) (onepassword.Item, error) {
	f.putCalled = true
	f.putItem = item
	return onepassword.Item{}, nil
}

func (f *fakeLister) Delete(ctx context.Context, vaultID, itemID string) error {
	f.deleteCalled = true
	return nil
}

func (f *fakeLister) Archive(ctx context.Context, vaultID, itemID string) error {
	return nil
}

func (f *fakeLister) List(ctx context.Context, vaultID string, opts ...onepassword.ItemListFilter) ([]onepassword.ItemOverview, error) {
	return f.listAllResult, f.listErr
}

func (f *fakeLister) Shares() onepassword.ItemsSharesAPI {
	return nil
}

func (f *fakeLister) Files() onepassword.ItemsFilesAPI {
	return f.fileLister
}

func (f *fakeLister) CreateAll(ctx context.Context, vaultID string, params []onepassword.ItemCreateParams) (onepassword.ItemsUpdateAllResponse, error) {
	return onepassword.ItemsUpdateAllResponse{}, nil
}

func (f *fakeLister) GetAll(ctx context.Context, vaultID string, itemIDs []string) (onepassword.ItemsGetAllResponse, error) {
	return onepassword.ItemsGetAllResponse{}, nil
}

func (f *fakeLister) DeleteAll(ctx context.Context, vaultID string, itemIDs []string) (onepassword.ItemsDeleteAllResponse, error) {
	return onepassword.ItemsDeleteAllResponse{}, nil
}

var _ onepassword.ItemsAPI = (*fakeLister)(nil)

type fakeFileLister struct {
	readContent []byte
}

func (f *fakeFileLister) Attach(ctx context.Context, item onepassword.Item, fileParams onepassword.FileCreateParams) (onepassword.Item, error) {
	return onepassword.Item{}, nil
}

func (f *fakeFileLister) Read(ctx context.Context, vaultID, itemID string, attr onepassword.FileAttributes) ([]byte, error) {
	return f.readContent, nil
}

func (f *fakeFileLister) Delete(ctx context.Context, item onepassword.Item, sectionID, fieldID string) (onepassword.Item, error) {
	return onepassword.Item{}, nil
}

func (f *fakeFileLister) ReplaceDocument(ctx context.Context, item onepassword.Item, docParams onepassword.DocumentCreateParams) (onepassword.Item, error) {
	return onepassword.Item{}, nil
}

var _ onepassword.ItemsFilesAPI = (*fakeFileLister)(nil)

type statefulFakeLister struct {
	listAllResult []onepassword.ItemOverview
	items         map[string]onepassword.Item
	deletedItems  map[string]bool
	createCalled  bool
	putCalled     bool
	deleteCalled  bool
	fileLister    onepassword.ItemsFilesAPI
}

func (f *statefulFakeLister) Create(ctx context.Context, params onepassword.ItemCreateParams) (onepassword.Item, error) {
	f.createCalled = true
	return onepassword.Item{}, nil
}

func (f *statefulFakeLister) Get(ctx context.Context, vaultID, itemID string) (onepassword.Item, error) {
	if f.deletedItems != nil && f.deletedItems[itemID] {
		return onepassword.Item{}, fmt.Errorf("item not found")
	}
	if item, ok := f.items[itemID]; ok {
		return item, nil
	}
	return onepassword.Item{}, fmt.Errorf("item not found")
}

func (f *statefulFakeLister) Put(ctx context.Context, item onepassword.Item) (onepassword.Item, error) {
	f.putCalled = true
	if f.items == nil {
		f.items = make(map[string]onepassword.Item)
	}
	f.items[item.ID] = item
	return item, nil
}

func (f *statefulFakeLister) Delete(ctx context.Context, vaultID, itemID string) error {
	f.deleteCalled = true
	if f.deletedItems == nil {
		f.deletedItems = make(map[string]bool)
	}
	f.deletedItems[itemID] = true
	delete(f.items, itemID)
	f.listAllResult = nil
	return nil
}

func (f *statefulFakeLister) Archive(ctx context.Context, vaultID, itemID string) error {
	return nil
}

func (f *statefulFakeLister) List(ctx context.Context, vaultID string, opts ...onepassword.ItemListFilter) ([]onepassword.ItemOverview, error) {
	return f.listAllResult, nil
}

func (f *statefulFakeLister) Shares() onepassword.ItemsSharesAPI {
	return nil
}

func (f *statefulFakeLister) Files() onepassword.ItemsFilesAPI {
	return f.fileLister
}

func (f *statefulFakeLister) CreateAll(ctx context.Context, vaultID string, params []onepassword.ItemCreateParams) (onepassword.ItemsUpdateAllResponse, error) {
	return onepassword.ItemsUpdateAllResponse{}, nil
}

func (f *statefulFakeLister) GetAll(ctx context.Context, vaultID string, itemIDs []string) (onepassword.ItemsGetAllResponse, error) {
	return onepassword.ItemsGetAllResponse{}, nil
}

func (f *statefulFakeLister) DeleteAll(ctx context.Context, vaultID string, itemIDs []string) (onepassword.ItemsDeleteAllResponse, error) {
	return onepassword.ItemsDeleteAllResponse{}, nil
}

var _ onepassword.ItemsAPI = (*statefulFakeLister)(nil)

type fakeClient struct {
	resolveResult   string
	resolveError    error
	resolveAll      onepassword.ResolveAllResponse
	resolveAllError error
	listAllResult   []onepassword.VaultOverview
	listAllError    error
}

func (f *fakeClient) List(ctx context.Context, params ...onepassword.VaultListParams) ([]onepassword.VaultOverview, error) {
	return f.listAllResult, f.listAllError
}

func (f *fakeClient) Create(ctx context.Context, params onepassword.VaultCreateParams) (onepassword.Vault, error) {
	return onepassword.Vault{}, nil
}

func (f *fakeClient) Get(ctx context.Context, vaultID string, params onepassword.VaultGetParams) (onepassword.Vault, error) {
	return onepassword.Vault{}, nil
}

func (f *fakeClient) GetOverview(ctx context.Context, vaultID string) (onepassword.VaultOverview, error) {
	return onepassword.VaultOverview{}, nil
}

func (f *fakeClient) Update(ctx context.Context, vaultID string, params onepassword.VaultUpdateParams) (onepassword.Vault, error) {
	return onepassword.Vault{}, nil
}

func (f *fakeClient) Delete(ctx context.Context, vaultID string) error {
	return nil
}

func (f *fakeClient) GrantGroupPermissions(ctx context.Context, vaultID string, groupPermissionsList []onepassword.GroupAccess) error {
	return nil
}

func (f *fakeClient) UpdateGroupPermissions(ctx context.Context, groupPermissionsList []onepassword.GroupVaultAccess) error {
	return nil
}

func (f *fakeClient) RevokeGroupPermissions(ctx context.Context, vaultID, groupID string) error {
	return nil
}

func (f *fakeClient) Resolve(ctx context.Context, secretReference string) (string, error) {
	return f.resolveResult, f.resolveError
}

func (f *fakeClient) ResolveAll(ctx context.Context, secretReferences []string) (onepassword.ResolveAllResponse, error) {
	return f.resolveAll, f.resolveAllError
}

// Environment and vault methods have conflicting signatures in the SDK.
type fakeEnvironmentsClient struct {
	onepassword.EnvironmentsAPI // Unexpected calls to unimplemented methods panic.
	envVariables                []onepassword.EnvironmentVariable
	envError                    error
	envGetVariablesCalls        int
}

func (f *fakeEnvironmentsClient) GetVariables(ctx context.Context, environmentID string) (onepassword.GetVariablesResponse, error) {
	f.envGetVariablesCalls++
	if f.envError != nil {
		return onepassword.GetVariablesResponse{}, f.envError
	}
	return onepassword.GetVariablesResponse{Variables: f.envVariables}, nil
}

var (
	_ onepassword.VaultsAPI       = (*fakeClient)(nil)
	_ onepassword.SecretsAPI      = (*fakeClient)(nil)
	_ onepassword.EnvironmentsAPI = (*fakeEnvironmentsClient)(nil)
)

func TestDeleteMultipleFieldsFromSameItem(t *testing.T) {
	fc := &fakeClient{
		listAllResult: []onepassword.VaultOverview{
			{
				ID:    "test",
				Title: "test",
			},
		},
	}

	t.Run("deleting second field after item was deleted should not error", func(t *testing.T) {
		fl := &statefulFakeLister{
			listAllResult: []onepassword.ItemOverview{
				{
					ID:       "test-item-id",
					Title:    "key",
					Category: "login",
					VaultID:  "vault-id",
				},
			},
			items: map[string]onepassword.Item{
				"test-item-id": {
					ID:       "test-item-id",
					Title:    "key",
					Category: "login",
					VaultID:  "vault-id",
					Fields: []onepassword.ItemField{
						{
							ID:        "field-1",
							Title:     "username",
							FieldType: onepassword.ItemFieldTypeConcealed,
							Value:     "testuser",
						},
						{
							ID:        "field-2",
							Title:     "password",
							FieldType: onepassword.ItemFieldTypeConcealed,
							Value:     "testpass",
						},
					},
				},
			},
		}

		p := &SecretsClient{
			client: &onepassword.Client{
				SecretsAPI: fc,
				VaultsAPI:  fc,
				ItemsAPI:   fl,
			},
		}

		ctx := t.Context()

		err := p.DeleteSecret(ctx, &v1alpha1.PushSecretRemoteRef{
			RemoteKey: "key",
			Property:  "username",
		})
		require.NoError(t, err, "first field deletion should succeed")
		assert.True(t, fl.putCalled, "Put should have been called to update the item")
		assert.False(t, fl.deleteCalled, "Delete should not have been called yet")

		fl.putCalled = false

		err = p.DeleteSecret(ctx, &v1alpha1.PushSecretRemoteRef{
			RemoteKey: "key",
			Property:  "password",
		})
		require.NoError(t, err, "second field deletion should succeed")
		assert.True(t, fl.deleteCalled, "Delete should have been called to remove the item")

		fl.listAllResult = nil

		err = p.DeleteSecret(ctx, &v1alpha1.PushSecretRemoteRef{
			RemoteKey: "key",
			Property:  "some-other-field",
		})
		require.NoError(t, err, "deleting a field from an already-deleted item should not error (this is the bug!)")
	})
}

func TestCachingGetSecret(t *testing.T) {
	t.Run("cache hit returns cached value", func(t *testing.T) {
		fcWithCounter := &fakeClientWithCounter{
			fakeClient: &fakeClient{
				resolveResult: "secret-value",
			},
		}

		p := &SecretsClient{
			client: &onepassword.Client{
				SecretsAPI: fcWithCounter,
				VaultsAPI:  fcWithCounter.fakeClient,
			},
			targetPrefix: "op://vault/",
		}

		// Initialize cache
		p.cache = expirable.NewLRU[string, []byte](100, nil, time.Minute)

		ref := v1.ExternalSecretDataRemoteRef{Key: "item/field"}

		// First call - cache miss
		val1, err := p.GetSecret(t.Context(), ref)
		require.NoError(t, err)
		assert.Equal(t, []byte("secret-value"), val1)
		assert.Equal(t, 1, fcWithCounter.resolveCallCount)

		// Second call - cache hit, should not call API
		val2, err := p.GetSecret(t.Context(), ref)
		require.NoError(t, err)
		assert.Equal(t, []byte("secret-value"), val2)
		assert.Equal(t, 1, fcWithCounter.resolveCallCount, "API should not be called on cache hit")
	})

	t.Run("cache disabled works normally", func(t *testing.T) {
		fcWithCounter := &fakeClientWithCounter{
			fakeClient: &fakeClient{
				resolveResult: "secret-value",
			},
		}

		p := &SecretsClient{
			client: &onepassword.Client{
				SecretsAPI: fcWithCounter,
				VaultsAPI:  fcWithCounter.fakeClient,
			},
			targetPrefix: "op://vault/",
			cache:        nil, // Cache disabled
		}

		ref := v1.ExternalSecretDataRemoteRef{Key: "item/field"}

		// Multiple calls should always hit API
		_, err := p.GetSecret(t.Context(), ref)
		require.NoError(t, err)
		assert.Equal(t, 1, fcWithCounter.resolveCallCount)

		_, err = p.GetSecret(t.Context(), ref)
		require.NoError(t, err)
		assert.Equal(t, 2, fcWithCounter.resolveCallCount)
	})
}

func TestCachingGetSecretMap(t *testing.T) {
	t.Run("cache hit returns cached map", func(t *testing.T) {
		fc := &fakeClient{}
		flWithCounter := &fakeListerWithCounter{
			fakeLister: &fakeLister{
				listAllResult: []onepassword.ItemOverview{
					{
						ID:       "item-id",
						Title:    "item",
						Category: "login",
						VaultID:  "vault-id",
					},
				},
				getResult: onepassword.Item{
					ID:       "item-id",
					Title:    "item",
					Category: "login",
					VaultID:  "vault-id",
					Fields: []onepassword.ItemField{
						{Title: "username", Value: "user1"},
						{Title: "password", Value: "pass1"},
					},
				},
			},
		}

		p := &SecretsClient{
			client: &onepassword.Client{
				SecretsAPI: fc,
				VaultsAPI:  fc,
				ItemsAPI:   flWithCounter,
			},
			targetPrefix: "op://vault/",
			targetID:     "vault-id",
			cache:        expirable.NewLRU[string, []byte](100, nil, time.Minute),
		}

		ref := v1.ExternalSecretDataRemoteRef{Key: "item"}

		// First call - cache miss
		val1, err := p.GetSecretMap(t.Context(), ref)
		require.NoError(t, err)
		assert.Equal(t, map[string][]byte{
			"username": []byte("user1"),
			"password": []byte("pass1"),
		}, val1)
		assert.Equal(t, 1, flWithCounter.getCallCount)

		// Second call - cache hit
		val2, err := p.GetSecretMap(t.Context(), ref)
		require.NoError(t, err)
		assert.Equal(t, val1, val2)
		assert.Equal(t, 1, flWithCounter.getCallCount, "API should not be called on cache hit")
	})
}

func TestCacheInvalidationPushSecret(t *testing.T) {
	t.Run("push secret invalidates cache", func(t *testing.T) {
		fcWithCounter := &fakeClientWithCounter{
			fakeClient: &fakeClient{
				resolveResult: "secret-value",
			},
		}

		fl := &fakeLister{
			listAllResult: []onepassword.ItemOverview{
				{ID: "item-id", Title: "item", VaultID: "vault-id"},
			},
			getResult: onepassword.Item{
				ID:      "item-id",
				Title:   "item",
				VaultID: "vault-id",
				Fields:  []onepassword.ItemField{{Title: "password", Value: "old"}},
			},
		}

		p := &SecretsClient{
			client: &onepassword.Client{
				SecretsAPI: fcWithCounter,
				VaultsAPI:  fcWithCounter.fakeClient,
				ItemsAPI:   fl,
			},
			targetPrefix: "op://vault/",
			targetID:     "vault-id",
			cache:        expirable.NewLRU[string, []byte](100, nil, time.Minute),
		}

		ref := v1.ExternalSecretDataRemoteRef{Key: "item/password"}

		// Populate cache
		val1, err := p.GetSecret(t.Context(), ref)
		require.NoError(t, err)
		assert.Equal(t, []byte("secret-value"), val1)
		assert.Equal(t, 1, fcWithCounter.resolveCallCount)

		// Push new value (should invalidate cache)
		pushRef := v1alpha1.PushSecretData{
			Match: v1alpha1.PushSecretMatch{
				SecretKey: "key",
				RemoteRef: v1alpha1.PushSecretRemoteRef{
					RemoteKey: "item",
					Property:  "password",
				},
			},
		}
		secret := &corev1.Secret{
			Data: map[string][]byte{"key": []byte("new-value")},
		}
		err = p.PushSecret(t.Context(), secret, pushRef)
		require.NoError(t, err)

		// Next GetSecret should fetch fresh value (cache was invalidated)
		val2, err := p.GetSecret(t.Context(), ref)
		require.NoError(t, err)
		assert.Equal(t, []byte("secret-value"), val2)
		assert.Equal(t, 2, fcWithCounter.resolveCallCount, "Cache should have been invalidated")
	})
}

func TestCacheInvalidationStaleItemAfterPush(t *testing.T) {
	t.Run("push update invalidates the UUID-keyed item cache", func(t *testing.T) {
		fc := &fakeClient{
			listAllResult: []onepassword.VaultOverview{
				{ID: "vault-id", Title: "vault"},
			},
		}

		fl := &statefulFakeListerWithCounter{
			statefulFakeLister: &statefulFakeLister{
				listAllResult: []onepassword.ItemOverview{
					{ID: "item-id", Title: "key", Category: "login", VaultID: "vault-id"},
				},
				items: map[string]onepassword.Item{
					"item-id": {
						ID:       "item-id",
						Title:    "key",
						Category: "login",
						VaultID:  "vault-id",
						Fields: []onepassword.ItemField{
							{ID: "password", Title: "password", FieldType: onepassword.ItemFieldTypeConcealed, Value: "old-value"},
						},
					},
				},
			},
		}

		p := &SecretsClient{
			client: &onepassword.Client{
				SecretsAPI: fc,
				VaultsAPI:  fc,
				ItemsAPI:   fl,
			},
			targetPrefix: "op://vault/",
			targetID:     "vault-id",
			cache:        expirable.NewLRU[string, []byte](100, nil, time.Minute),
		}

		mapRef := v1.ExternalSecretDataRemoteRef{Key: "key", Property: "password"}

		got, err := p.GetSecretMap(t.Context(), mapRef)
		require.NoError(t, err)
		assert.Equal(t, []byte("old-value"), got["password"])
		getsAfterWarm := fl.getCallCount

		pushRef := v1alpha1.PushSecretData{
			Match: v1alpha1.PushSecretMatch{
				SecretKey: "key",
				RemoteRef: v1alpha1.PushSecretRemoteRef{
					RemoteKey: "key",
					Property:  "password",
				},
			},
		}
		secret := &corev1.Secret{
			Data: map[string][]byte{"key": []byte("new-value")},
		}
		require.NoError(t, p.PushSecret(t.Context(), secret, pushRef))

		got2, err := p.GetSecretMap(t.Context(), mapRef)
		require.NoError(t, err)
		assert.Equal(t, []byte("new-value"), got2["password"])
		assert.Greater(t, fl.getCallCount, getsAfterWarm, "second read must hit the backend, not the stale UUID cache")
	})
}

func TestCacheInvalidationDeleteSecret(t *testing.T) {
	t.Run("delete secret invalidates cache", func(t *testing.T) {
		fcWithCounter := &fakeClientWithCounter{
			fakeClient: &fakeClient{
				resolveResult: "cached-value",
			},
		}

		fl := &fakeLister{
			listAllResult: []onepassword.ItemOverview{
				{ID: "item-id", Title: "item", VaultID: "vault-id"},
			},
			getResult: onepassword.Item{
				ID:      "item-id",
				Title:   "item",
				VaultID: "vault-id",
				Fields: []onepassword.ItemField{
					{Title: "field1", Value: "val1"},
					{Title: "field2", Value: "val2"},
				},
			},
		}

		p := &SecretsClient{
			client: &onepassword.Client{
				SecretsAPI: fcWithCounter,
				VaultsAPI:  fcWithCounter.fakeClient,
				ItemsAPI:   fl,
			},
			targetPrefix: "op://vault/",
			targetID:     "vault-id",
			cache:        expirable.NewLRU[string, []byte](100, nil, time.Minute),
		}

		ref := v1.ExternalSecretDataRemoteRef{Key: "item/field1"}

		// Populate cache
		_, err := p.GetSecret(t.Context(), ref)
		require.NoError(t, err)
		assert.Equal(t, 1, fcWithCounter.resolveCallCount)

		// Delete field (should invalidate cache)
		deleteRef := v1alpha1.PushSecretRemoteRef{
			RemoteKey: "item",
			Property:  "field1",
		}
		err = p.DeleteSecret(t.Context(), deleteRef)
		require.NoError(t, err)

		// Next GetSecret should miss cache
		_, err = p.GetSecret(t.Context(), ref)
		require.NoError(t, err)
		assert.Equal(t, 2, fcWithCounter.resolveCallCount, "Cache should have been invalidated")
	})
}

func TestInvalidateCacheByPrefix(t *testing.T) {
	t.Run("invalidates all entries with prefix", func(t *testing.T) {
		p := &SecretsClient{
			targetPrefix: "op://vault/",
			cache:        expirable.NewLRU[string, []byte](100, nil, time.Minute),
		}

		// Add multiple cache entries
		p.cache.Add("op://vault/item1/field1", []byte("val1"))
		p.cache.Add("op://vault/item1/field2", []byte("val2"))
		p.cache.Add("op://vault/item2/field1", []byte("val3"))

		// Invalidate item1 entries
		p.invalidateCacheByPrefix("op://vault/item1")

		// item1 entries should be gone
		_, ok1 := p.cache.Get("op://vault/item1/field1")
		assert.False(t, ok1)
		_, ok2 := p.cache.Get("op://vault/item1/field2")
		assert.False(t, ok2)

		// item2 entry should still exist
		val3, ok3 := p.cache.Get("op://vault/item2/field1")
		assert.True(t, ok3)
		assert.Equal(t, []byte("val3"), val3)
	})

	t.Run("handles nil cache gracefully", func(t *testing.T) {
		p := &SecretsClient{
			targetPrefix: "op://vault/",
			cache:        nil,
		}

		// Should not panic
		p.invalidateCacheByPrefix("op://vault/item1")
	})

	t.Run("does not invalidate entries with similar prefixes", func(t *testing.T) {
		p := &SecretsClient{
			targetPrefix: "op://vault/",
			cache:        expirable.NewLRU[string, []byte](100, nil, time.Minute),
		}

		p.cache.Add("op://vault/item/field1", []byte("val1"))
		p.cache.Add("op://vault/item/field2", []byte("val2"))
		p.cache.Add("op://vault/item|property", []byte("val3"))
		p.cache.Add("op://vault/item-backup/field1", []byte("val4"))
		p.cache.Add("op://vault/prod-db/secret", []byte("val5"))
		p.cache.Add("op://vault/prod-db-replica/secret", []byte("val6"))
		p.cache.Add("op://vault/prod-db-replica/secret|property", []byte("val7"))

		p.invalidateCacheByPrefix("op://vault/item")

		_, ok1 := p.cache.Get("op://vault/item/field1")
		assert.False(t, ok1)
		_, ok2 := p.cache.Get("op://vault/item/field2")
		assert.False(t, ok2)
		_, ok3 := p.cache.Get("op://vault/item|property")
		assert.False(t, ok3)

		val4, ok4 := p.cache.Get("op://vault/item-backup/field1")
		assert.True(t, ok4, "item-backup should not be invalidated")
		assert.Equal(t, []byte("val4"), val4)

		p.invalidateCacheByPrefix("op://vault/prod-db")
		_, ok5 := p.cache.Get("op://vault/prod-db/secret")
		assert.False(t, ok5)

		val6, ok6 := p.cache.Get("op://vault/prod-db-replica/secret")
		assert.True(t, ok6, "prod-db-replica/secret should not be invalidated")
		assert.Equal(t, []byte("val6"), val6)

		val7, ok7 := p.cache.Get("op://vault/prod-db-replica/secret|property")
		assert.True(t, ok7, "prod-db-replica/secret|property should not be invalidated")
		assert.Equal(t, []byte("val7"), val7)
	})
}

// fakeClientWithCounter wraps fakeClient and tracks Resolve call count.
type fakeClientWithCounter struct {
	*fakeClient
	resolveCallCount int
}

func (f *fakeClientWithCounter) Resolve(ctx context.Context, secretReference string) (string, error) {
	f.resolveCallCount++
	return f.fakeClient.Resolve(ctx, secretReference)
}

// fakeListerWithCounter wraps fakeLister and tracks Get call count.
type fakeListerWithCounter struct {
	*fakeLister
	getCallCount int
}

func (f *fakeListerWithCounter) Get(ctx context.Context, vaultID, itemID string) (onepassword.Item, error) {
	f.getCallCount++
	return f.fakeLister.Get(ctx, vaultID, itemID)
}

func (f *fakeListerWithCounter) Put(ctx context.Context, item onepassword.Item) (onepassword.Item, error) {
	return f.fakeLister.Put(ctx, item)
}

func (f *fakeListerWithCounter) Delete(ctx context.Context, vaultID, itemID string) error {
	return f.fakeLister.Delete(ctx, vaultID, itemID)
}

func (f *fakeListerWithCounter) Archive(ctx context.Context, vaultID, itemID string) error {
	return f.fakeLister.Archive(ctx, vaultID, itemID)
}

func (f *fakeListerWithCounter) List(ctx context.Context, vaultID string, opts ...onepassword.ItemListFilter) ([]onepassword.ItemOverview, error) {
	return f.fakeLister.List(ctx, vaultID, opts...)
}

func (f *fakeListerWithCounter) Shares() onepassword.ItemsSharesAPI {
	return f.fakeLister.Shares()
}

func (f *fakeListerWithCounter) Files() onepassword.ItemsFilesAPI {
	return f.fakeLister.Files()
}

func (f *fakeListerWithCounter) Create(ctx context.Context, item onepassword.ItemCreateParams) (onepassword.Item, error) {
	return f.fakeLister.Create(ctx, item)
}

// fakeFileListerWithCounter wraps fakeFileLister and tracks Read call count.
type fakeFileListerWithCounter struct {
	*fakeFileLister
	readCallCount int
}

func (f *fakeFileListerWithCounter) Attach(ctx context.Context, item onepassword.Item, fileParams onepassword.FileCreateParams) (onepassword.Item, error) {
	return onepassword.Item{}, nil
}

func (f *fakeFileListerWithCounter) Read(ctx context.Context, vaultID, itemID string, attr onepassword.FileAttributes) ([]byte, error) {
	f.readCallCount++
	return f.readContent, nil
}

func (f *fakeFileListerWithCounter) Delete(ctx context.Context, item onepassword.Item, sectionID, fieldID string) (onepassword.Item, error) {
	return onepassword.Item{}, nil
}

func (f *fakeFileListerWithCounter) ReplaceDocument(ctx context.Context, item onepassword.Item, docParams onepassword.DocumentCreateParams) (onepassword.Item, error) {
	return onepassword.Item{}, nil
}

// statefulFakeListerWithCounter wraps statefulFakeLister and tracks Get call count.
type statefulFakeListerWithCounter struct {
	*statefulFakeLister
	getCallCount  int
	listCallCount int
}

func (f *statefulFakeListerWithCounter) Get(ctx context.Context, vaultID, itemID string) (onepassword.Item, error) {
	f.getCallCount++
	return f.statefulFakeLister.Get(ctx, vaultID, itemID)
}

func (f *statefulFakeListerWithCounter) Put(ctx context.Context, item onepassword.Item) (onepassword.Item, error) {
	return f.statefulFakeLister.Put(ctx, item)
}

func (f *statefulFakeListerWithCounter) Delete(ctx context.Context, vaultID, itemID string) error {
	return f.statefulFakeLister.Delete(ctx, vaultID, itemID)
}

func (f *statefulFakeListerWithCounter) Archive(ctx context.Context, vaultID, itemID string) error {
	return f.statefulFakeLister.Archive(ctx, vaultID, itemID)
}

func (f *statefulFakeListerWithCounter) List(ctx context.Context, vaultID string, opts ...onepassword.ItemListFilter) ([]onepassword.ItemOverview, error) {
	f.listCallCount++
	return f.statefulFakeLister.List(ctx, vaultID, opts...)
}

func (f *statefulFakeListerWithCounter) Shares() onepassword.ItemsSharesAPI {
	return f.statefulFakeLister.Shares()
}

func (f *statefulFakeListerWithCounter) Files() onepassword.ItemsFilesAPI {
	return f.statefulFakeLister.Files()
}

func (f *statefulFakeListerWithCounter) Create(ctx context.Context, item onepassword.ItemCreateParams) (onepassword.Item, error) {
	return f.statefulFakeLister.Create(ctx, item)
}

var _ onepassword.SecretsAPI = &fakeClient{}
var _ onepassword.VaultsAPI = &fakeClient{}
var _ onepassword.ItemsAPI = &fakeLister{}
var _ onepassword.SecretsAPI = &fakeClientWithCounter{}
var _ onepassword.ItemsAPI = &fakeListerWithCounter{}

func TestSecretExists(t *testing.T) {
	fc := &fakeClient{
		listAllResult: []onepassword.VaultOverview{
			{ID: "vault-id", Title: "vault"},
		},
	}

	itemWithPassword := &fakeLister{
		listAllResult: []onepassword.ItemOverview{
			{ID: "item-id", Title: "key", VaultID: "vault-id"},
		},
		getResult: onepassword.Item{
			ID: "item-id", Title: "key", VaultID: "vault-id",
			Fields: []onepassword.ItemField{
				{Title: "password", Value: "s3cr3t"},
			},
		},
	}

	tests := []struct {
		name        string
		ref         v1alpha1.PushSecretRemoteRef
		lister      *fakeLister
		wantExists  bool
		assertError func(t *testing.T, err error)
	}{
		{
			name:        "item does not exist returns false",
			ref:         v1alpha1.PushSecretRemoteRef{RemoteKey: "missing"},
			lister:      &fakeLister{listAllResult: []onepassword.ItemOverview{}},
			wantExists:  false,
			assertError: func(t *testing.T, err error) { require.NoError(t, err) },
		},
		{
			name:        "item exists no property returns true",
			ref:         v1alpha1.PushSecretRemoteRef{RemoteKey: "key"},
			lister:      itemWithPassword,
			wantExists:  true,
			assertError: func(t *testing.T, err error) { require.NoError(t, err) },
		},
		{
			name:        "item exists field present returns true",
			ref:         v1alpha1.PushSecretRemoteRef{RemoteKey: "key", Property: "password"},
			lister:      itemWithPassword,
			wantExists:  true,
			assertError: func(t *testing.T, err error) { require.NoError(t, err) },
		},
		{
			name:        "item exists field absent returns false",
			ref:         v1alpha1.PushSecretRemoteRef{RemoteKey: "key", Property: "api-token"},
			lister:      itemWithPassword,
			wantExists:  false,
			assertError: func(t *testing.T, err error) { require.NoError(t, err) },
		},
		{
			name: "pushAllKeys scenario: item exists with no fields returns true",
			ref:  v1alpha1.PushSecretRemoteRef{RemoteKey: "key"},
			lister: &fakeLister{
				listAllResult: []onepassword.ItemOverview{
					{ID: "item-id", Title: "key", VaultID: "vault-id"},
				},
				getResult: onepassword.Item{
					ID: "item-id", Title: "key", VaultID: "vault-id",
					Fields: []onepassword.ItemField{},
				},
			},
			wantExists:  true,
			assertError: func(t *testing.T, err error) { require.NoError(t, err) },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &SecretsClient{
				client: &onepassword.Client{
					SecretsAPI: fc,
					VaultsAPI:  fc,
					ItemsAPI:   tt.lister,
				},
				targetID: "vault-id",
			}
			exists, err := p.SecretExists(t.Context(), tt.ref)
			tt.assertError(t, err)
			assert.Equal(t, tt.wantExists, exists)
		})
	}
}

func TestResolveFieldType(t *testing.T) {
	tests := []struct {
		input    string
		expected onepassword.ItemFieldType
	}{
		{"text", onepassword.ItemFieldTypeText},
		{"Text", onepassword.ItemFieldTypeText},
		{"TEXT", onepassword.ItemFieldTypeText},
		{"concealed", onepassword.ItemFieldTypeConcealed},
		{"Concealed", onepassword.ItemFieldTypeConcealed},
		{"url", onepassword.ItemFieldTypeURL},
		{"URL", onepassword.ItemFieldTypeURL},
		{"email", onepassword.ItemFieldTypeEmail},
		{"Email", onepassword.ItemFieldTypeEmail},
		{"phone", onepassword.ItemFieldTypePhone},
		{"date", onepassword.ItemFieldTypeDate},
		{"monthYear", onepassword.ItemFieldTypeMonthYear},
		{"monthyear", onepassword.ItemFieldTypeMonthYear},
		{"MONTHYEAR", onepassword.ItemFieldTypeMonthYear},
		{"", onepassword.ItemFieldTypeConcealed},
		{"unknown", onepassword.ItemFieldTypeConcealed},
		{"otp", onepassword.ItemFieldTypeConcealed},
		{"file", onepassword.ItemFieldTypeConcealed},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := resolveFieldType(tt.input)
			assert.Equal(t, tt.expected, got)
		})
	}
}

func TestPushSecretFieldType(t *testing.T) {
	fc := &fakeClient{
		listAllResult: []onepassword.VaultOverview{
			{ID: "vault-id", Title: "vault"},
		},
	}

	tests := []struct {
		name          string
		metadataJSON  string
		wantFieldType onepassword.ItemFieldType
	}{
		{
			name:          "no metadata defaults to Concealed",
			metadataJSON:  "",
			wantFieldType: onepassword.ItemFieldTypeConcealed,
		},
		{
			name:          "fieldType text creates Text field",
			metadataJSON:  `{"apiVersion":"kubernetes.external-secrets.io/v1alpha1","kind":"PushSecretMetadata","spec":{"fieldType":"text"}}`,
			wantFieldType: onepassword.ItemFieldTypeText,
		},
		{
			name:          "fieldType URL case-insensitive",
			metadataJSON:  `{"apiVersion":"kubernetes.external-secrets.io/v1alpha1","kind":"PushSecretMetadata","spec":{"fieldType":"URL"}}`,
			wantFieldType: onepassword.ItemFieldTypeURL,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fl := &fakeLister{
				listAllResult: []onepassword.ItemOverview{},
			}
			p := &SecretsClient{
				client: &onepassword.Client{
					SecretsAPI: fc,
					VaultsAPI:  fc,
					ItemsAPI:   fl,
				},
				targetID: "vault-id",
			}

			ref := v1alpha1.PushSecretData{
				Match: v1alpha1.PushSecretMatch{
					SecretKey: "key",
					RemoteRef: v1alpha1.PushSecretRemoteRef{RemoteKey: "item", Property: "field"},
				},
			}
			if tt.metadataJSON != "" {
				raw := apiextensionsv1.JSON{Raw: []byte(tt.metadataJSON)}
				ref.Metadata = &raw
			}

			secret := &corev1.Secret{
				Data: map[string][]byte{"key": []byte("value")},
			}

			err := p.PushSecret(t.Context(), secret, ref)
			require.NoError(t, err)
			require.True(t, fl.createCalled, "Create should have been called")
			assert.Equal(t, tt.wantFieldType, fl.createdFieldType)
		})
	}
}

func TestUpdateFieldValueChangesFieldType(t *testing.T) {
	// Regression test: updateFieldValue must update FieldType when spec.fieldType changes,
	// not only when Value changes.
	fields := []onepassword.ItemField{
		{Title: "myfield", Value: "secret", FieldType: onepassword.ItemFieldTypeConcealed},
	}

	updated, err := updateFieldValue(fields, "myfield", "secret", onepassword.ItemFieldTypeText, onepassword.ItemCategoryServer)
	require.NoError(t, err)
	require.Len(t, updated, 1)
	assert.Equal(t, onepassword.ItemFieldTypeText, updated[0].FieldType, "FieldType should be updated even when Value is unchanged")
	assert.Equal(t, "secret", updated[0].Value)
}

func TestResolveItemCategory(t *testing.T) {
	tests := []struct {
		input    string
		expected onepassword.ItemCategory
		wantErr  bool
	}{
		{"", onepassword.ItemCategoryServer, false},
		{"Login", onepassword.ItemCategoryLogin, false},
		{"login", onepassword.ItemCategoryLogin, false},
		{"PASSWORD", onepassword.ItemCategoryPassword, false},
		{"apiCredentials", onepassword.ItemCategoryAPICredentials, false},
		{"Server", onepassword.ItemCategoryServer, false},
		{"Document", "", true},
		{"Unsupported", "", true},
		{"unknown", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got, err := resolveItemCategory(tt.input)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.expected, got)
		})
	}
}

func TestPushSecretItemCategoryAndWebsites(t *testing.T) {
	fc := &fakeClient{listAllResult: []onepassword.VaultOverview{{ID: "vault-id", Title: "vault"}}}
	loginMeta := `{"apiVersion":"kubernetes.external-secrets.io/v1alpha1","kind":"PushSecretMetadata","spec":{"category":"Login","websites":["https://example.com"]}}`
	wantWebsites := []onepassword.Website{
		{URL: "https://example.com", Label: "website", AutofillBehavior: onepassword.AutofillBehaviorAnywhereOnWebsite},
	}

	newClient := func(fl *fakeLister) *SecretsClient {
		return &SecretsClient{client: &onepassword.Client{SecretsAPI: fc, VaultsAPI: fc, ItemsAPI: fl}, targetID: "vault-id"}
	}
	ref := func(secretKey, meta string) v1alpha1.PushSecretData {
		d := v1alpha1.PushSecretData{Match: v1alpha1.PushSecretMatch{
			SecretKey: secretKey,
			RemoteRef: v1alpha1.PushSecretRemoteRef{RemoteKey: "item", Property: secretKey},
		}}
		if meta != "" {
			d.Metadata = &apiextensionsv1.JSON{Raw: []byte(meta)}
		}
		return d
	}
	secret := &corev1.Secret{Data: map[string][]byte{"password": []byte("value")}}

	t.Run("defaults to Server category without websites", func(t *testing.T) {
		fl := &fakeLister{}
		require.NoError(t, newClient(fl).PushSecret(t.Context(), secret, ref("password", "")))
		require.True(t, fl.createCalled)
		assert.Equal(t, onepassword.ItemCategoryServer, fl.createdParams.Category)
		assert.Nil(t, fl.createdParams.Websites)
	})

	t.Run("creates item with category and websites from metadata", func(t *testing.T) {
		fl := &fakeLister{}
		require.NoError(t, newClient(fl).PushSecret(t.Context(), secret, ref("password", loginMeta)))
		require.True(t, fl.createCalled)
		assert.Equal(t, onepassword.ItemCategoryLogin, fl.createdParams.Category)
		assert.Equal(t, wantWebsites, fl.createdParams.Websites)
	})

	t.Run("creates all-keys item with category and websites from metadata", func(t *testing.T) {
		fl := &fakeLister{}
		require.NoError(t, newClient(fl).PushSecret(t.Context(), secret, ref("", loginMeta)))
		require.True(t, fl.createCalled)
		assert.Equal(t, onepassword.ItemCategoryLogin, fl.createdParams.Category)
		assert.Equal(t, wantWebsites, fl.createdParams.Websites)
	})

	t.Run("rejects unsupported category", func(t *testing.T) {
		fl := &fakeLister{}
		meta := `{"apiVersion":"kubernetes.external-secrets.io/v1alpha1","kind":"PushSecretMetadata","spec":{"category":"Document"}}`
		err := newClient(fl).PushSecret(t.Context(), secret, ref("password", meta))
		require.ErrorContains(t, err, "unsupported item category")
		assert.False(t, fl.createCalled)
	})

	t.Run("updates websites but keeps category of existing item", func(t *testing.T) {
		existing := onepassword.Item{ID: "item-id", Title: "item", VaultID: "vault-id", Category: onepassword.ItemCategoryPassword}
		fl := &fakeLister{
			listAllResult: []onepassword.ItemOverview{{ID: existing.ID, Title: existing.Title, VaultID: existing.VaultID}},
			getResult:     existing,
		}
		require.NoError(t, newClient(fl).PushSecret(t.Context(), secret, ref("password", loginMeta)))
		assert.False(t, fl.createCalled)
		require.True(t, fl.putCalled)
		assert.Equal(t, onepassword.ItemCategoryPassword, fl.putItem.Category)
		assert.Equal(t, wantWebsites, fl.putItem.Websites)
	})

	t.Run("rejects websites on create for categories without websites", func(t *testing.T) {
		fl := &fakeLister{}
		meta := `{"apiVersion":"kubernetes.external-secrets.io/v1alpha1","kind":"PushSecretMetadata","spec":{"websites":["https://example.com"]}}`
		err := newClient(fl).PushSecret(t.Context(), secret, ref("password", meta))
		require.ErrorContains(t, err, "websites are only supported on Login and Password items")
		assert.False(t, fl.createCalled)
	})

	t.Run("rejects websites on update of an item without websites", func(t *testing.T) {
		existing := onepassword.Item{ID: "item-id", Title: "item", VaultID: "vault-id", Category: onepassword.ItemCategoryServer}
		fl := &fakeLister{
			listAllResult: []onepassword.ItemOverview{{ID: existing.ID, Title: existing.Title, VaultID: existing.VaultID}},
			getResult:     existing,
		}
		err := newClient(fl).PushSecret(t.Context(), secret, ref("", loginMeta))
		require.ErrorContains(t, err, "websites are only supported on Login and Password items")
		assert.False(t, fl.putCalled)
	})

	t.Run("uses built-in field types for all-keys Login items", func(t *testing.T) {
		fl := &fakeLister{}
		loginSecret := &corev1.Secret{Data: map[string][]byte{"username": []byte("u"), "password": []byte("p"), "token": []byte("t")}}
		require.NoError(t, newClient(fl).PushSecret(t.Context(), loginSecret, ref("", loginMeta)))
		require.True(t, fl.createCalled)
		got := map[string]onepassword.ItemFieldType{}
		for _, f := range fl.createdParams.Fields {
			got[f.Title] = f.FieldType
		}
		assert.Equal(t, map[string]onepassword.ItemFieldType{
			"username": onepassword.ItemFieldTypeText,
			"password": onepassword.ItemFieldTypeConcealed,
			"token":    onepassword.ItemFieldTypeConcealed,
		}, got)
	})

	t.Run("uses built-in field type for a single username key of a Login item", func(t *testing.T) {
		fl := &fakeLister{}
		loginSecret := &corev1.Secret{Data: map[string][]byte{"username": []byte("u")}}
		require.NoError(t, newClient(fl).PushSecret(t.Context(), loginSecret, ref("username", loginMeta)))
		require.True(t, fl.createCalled)
		assert.Equal(t, onepassword.ItemFieldTypeText, fl.createdFieldType)
	})

	existingLogin := func(fields ...onepassword.ItemField) *fakeLister {
		item := onepassword.Item{ID: "item-id", Title: "item", VaultID: "vault-id", Category: onepassword.ItemCategoryLogin, Fields: fields}
		return &fakeLister{
			listAllResult: []onepassword.ItemOverview{{ID: item.ID, Title: item.Title, VaultID: item.VaultID}},
			getResult:     item,
		}
	}

	t.Run("keeps configured type on update of a custom field titled like a built-in field", func(t *testing.T) {
		fl := existingLogin(
			onepassword.ItemField{ID: "generated-id", Title: "username", Value: "old", FieldType: onepassword.ItemFieldTypeConcealed},
		)
		meta := `{"apiVersion":"kubernetes.external-secrets.io/v1alpha1","kind":"PushSecretMetadata","spec":{"fieldType":"concealed"}}`
		loginSecret := &corev1.Secret{Data: map[string][]byte{"username": []byte("u")}}
		require.NoError(t, newClient(fl).PushSecret(t.Context(), loginSecret, ref("username", meta)))
		require.True(t, fl.putCalled)
		require.Len(t, fl.putItem.Fields, 1)
		assert.Equal(t, "generated-id", fl.putItem.Fields[0].ID)
		assert.Equal(t, onepassword.ItemFieldTypeConcealed, fl.putItem.Fields[0].FieldType)
	})

	t.Run("uses field IDs for built-in field types on all-keys update", func(t *testing.T) {
		fl := existingLogin(
			onepassword.ItemField{ID: "username", Title: "username", FieldType: onepassword.ItemFieldTypeText},
			onepassword.ItemField{ID: "generated-id", Title: "password", FieldType: onepassword.ItemFieldTypeConcealed},
		)
		meta := `{"apiVersion":"kubernetes.external-secrets.io/v1alpha1","kind":"PushSecretMetadata","spec":{"fieldType":"url"}}`
		loginSecret := &corev1.Secret{Data: map[string][]byte{"username": []byte("u"), "password": []byte("p")}}
		require.NoError(t, newClient(fl).PushSecret(t.Context(), loginSecret, ref("", meta)))
		require.True(t, fl.putCalled)
		got := map[string]onepassword.ItemFieldType{}
		for _, f := range fl.putItem.Fields {
			got[f.ID] = f.FieldType
		}
		assert.Equal(t, map[string]onepassword.ItemFieldType{
			"username":     onepassword.ItemFieldTypeText,
			"generated-id": onepassword.ItemFieldTypeURL,
		}, got)
	})
}

func TestItemFieldType(t *testing.T) {
	login, server := onepassword.ItemCategoryLogin, onepassword.ItemCategoryServer
	url := onepassword.ItemFieldTypeURL
	assert.Equal(t, onepassword.ItemFieldTypeText, itemFieldType(login, "username", url))
	assert.Equal(t, onepassword.ItemFieldTypeConcealed, itemFieldType(login, "password", url))
	assert.Equal(t, url, itemFieldType(login, "other", url))
	assert.Equal(t, url, itemFieldType(server, "username", url))
}

func TestGenerateNewItemFieldHasNonEmptyID(t *testing.T) {
	// Regression test: fields created without an ID cause "duplicate field ids" errors
	// when two PushSecret data entries target the same 1Password item.
	// See: generateNewItemField must always produce a non-empty ID.
	tests := []struct {
		title     string
		fieldType onepassword.ItemFieldType
	}{
		{"password", onepassword.ItemFieldTypeConcealed},
		{"api-endpoint", onepassword.ItemFieldTypeURL},
		{"username", onepassword.ItemFieldTypeText},
	}
	for _, tt := range tests {
		field := generateNewItemField(tt.title, "value", tt.fieldType)
		assert.NotEmpty(t, field.ID, "field ID must be non-empty to avoid duplicate ID errors on Put")
		assert.Equal(t, tt.title, field.Title)
		assert.Equal(t, "value", field.Value)
	}
}

func TestNormalizeItemFields(t *testing.T) {
	// Regression test: fields fetched from 1Password can have SectionID pointing to ""
	// instead of nil. The SDK rejects Put when a field references a section ID that
	// doesn't exist in item.Sections — even an empty-string pointer triggers this.
	emptyStr := ""
	realSection := "extra"
	fields := []onepassword.ItemField{
		{ID: "a", Title: "a", SectionID: &emptyStr},
		{ID: "b", Title: "b", SectionID: nil},
		{ID: "c", Title: "c", SectionID: &realSection},
	}
	got := normalizeItemFields(fields)
	assert.Nil(t, got[0].SectionID, "empty-string SectionID should be normalized to nil")
	assert.Nil(t, got[1].SectionID, "nil SectionID should remain nil")
	assert.Equal(t, &realSection, got[2].SectionID, "non-empty SectionID should be unchanged")
}

func TestIsNativeID(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected bool
	}{
		{"valid native ID", "gdpvdudxrico74msloimk7qjna", true},
		{"valid native ID all letters", "abcdefghijklmnopqrstuvwxyz", true},
		{"valid native ID with digits", "abcdefghij0123456789abcdef", true},
		{"too short", "gdpvdudxrico74msloimk7qjn", false},
		{"too long", "gdpvdudxrico74msloimk7qjnaa", false},
		{"empty string", "", false},
		{"contains uppercase", "Gdpvdudxrico74msloimk7qjna", false},
		{"contains special char", "gdpvdudxrico7-msloimk7qjna", false},
		{"RFC 4122 UUID", "687adbe7-e6d2-4059-9a62-dbb95d291143", false},
		{"item title", "My App (Production)", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isNativeID(tt.input)
			if got != tt.expected {
				t.Errorf("isNativeID(%q) = %v, want %v", tt.input, got, tt.expected)
			}
		})
	}
}

func TestGetAllSecrets(t *testing.T) {
	item1 := onepassword.Item{
		ID:       "item-1",
		Title:    "key1",
		Category: "login",
		VaultID:  "vault-id",
		Tags:     []string{"tag1"},
		Fields: []onepassword.ItemField{
			{
				ID:        "field-1",
				Title:     "username",
				FieldType: onepassword.ItemFieldTypeConcealed,
				Value:     "testuser",
			},
			{
				ID:        "field-2",
				Title:     "password",
				FieldType: onepassword.ItemFieldTypeConcealed,
				Value:     "testpass",
			},
		},
	}
	item2 := onepassword.Item{
		ID:       "item-2",
		Title:    "key2",
		Category: "login",
		VaultID:  "vault-id",
		Tags:     []string{"tag2"},
		Fields: []onepassword.ItemField{
			{
				ID:        "field-3",
				Title:     "db-host",
				FieldType: onepassword.ItemFieldTypeConcealed,
				Value:     "testdb",
			},
		},
	}
	item3 := onepassword.Item{
		ID:       "item-3",
		Title:    "file1",
		Category: "login",
		VaultID:  "vault-id",
		Tags:     []string{"tag1"},
		Files: []onepassword.ItemFile{
			{
				Attributes: onepassword.FileAttributes{
					Name: "certfile",
					ID:   "file-id",
				},
				FieldID: "field-4",
			},
		},
	}

	createLister := func(items ...onepassword.Item) *statefulFakeLister {
		fl := &statefulFakeLister{
			items: make(map[string]onepassword.Item),
			fileLister: &fakeFileLister{
				readContent: []byte("content"),
			},
		}
		for _, it := range items {
			fl.items[it.ID] = it
			fl.listAllResult = append(fl.listAllResult, onepassword.ItemOverview{
				ID:      it.ID,
				Title:   it.Title,
				VaultID: it.VaultID,
				Tags:    it.Tags,
			})
		}
		return fl
	}

	tests := []struct {
		name        string
		ref         v1.ExternalSecretFind
		want        map[string][]byte
		assertError func(t *testing.T, err error)
		client      func() *onepassword.Client
	}{
		{
			name: "returns all fields and files from all items",
			client: func() *onepassword.Client {
				return &onepassword.Client{
					SecretsAPI: &fakeClient{},
					VaultsAPI:  &fakeClient{},
					ItemsAPI:   createLister(item1, item2, item3),
				}
			},
			assertError: func(t *testing.T, err error) {
				require.NoError(t, err)
			},
			ref: v1.ExternalSecretFind{},
			want: map[string][]byte{
				"username": []byte("testuser"),
				"password": []byte("testpass"),
				"db-host":  []byte("testdb"),
				"certfile": []byte("content"),
			},
		},
		{
			name: "filters items by path",
			client: func() *onepassword.Client {
				return &onepassword.Client{
					SecretsAPI: &fakeClient{},
					VaultsAPI:  &fakeClient{},
					ItemsAPI:   createLister(item1, item2, item3),
				}
			},
			assertError: func(t *testing.T, err error) {
				require.NoError(t, err)
			},
			ref: v1.ExternalSecretFind{
				Path: &item1.Title,
			},
			want: map[string][]byte{
				"username": []byte("testuser"),
				"password": []byte("testpass"),
			},
		},
		{
			name: "filters items by tag",
			client: func() *onepassword.Client {
				return &onepassword.Client{
					SecretsAPI: &fakeClient{},
					VaultsAPI:  &fakeClient{},
					ItemsAPI:   createLister(item1, item2, item3),
				}
			},
			assertError: func(t *testing.T, err error) {
				require.NoError(t, err)
			},
			ref: v1.ExternalSecretFind{
				Tags: map[string]string{"tag1": "true"},
			},
			want: map[string][]byte{
				"username": []byte("testuser"),
				"password": []byte("testpass"),
				"certfile": []byte("content"),
			},
		},
		{
			name: "filters fields by name regex",
			client: func() *onepassword.Client {
				return &onepassword.Client{
					SecretsAPI: &fakeClient{},
					VaultsAPI:  &fakeClient{},
					ItemsAPI:   createLister(item1, item2, item3),
				}
			},
			assertError: func(t *testing.T, err error) {
				require.NoError(t, err)
			},
			ref: v1.ExternalSecretFind{
				Name: &v1.FindName{RegExp: "e"},
			},
			want: map[string][]byte{
				"username": []byte("testuser"),
				"certfile": []byte("content"),
			},
		},
		{
			name: "returns error on duplicate field name",
			client: func() *onepassword.Client {
				item2dup := onepassword.Item{
					ID:       "item-2-dup",
					Title:    "key2-dup",
					Category: "login",
					VaultID:  "vault-id",
					Tags:     []string{"tag2"},
					Fields: []onepassword.ItemField{
						{
							ID:        "field-3-dup",
							Title:     "db-host",
							FieldType: onepassword.ItemFieldTypeConcealed,
							Value:     "testdb-dup",
						},
					},
				}
				return &onepassword.Client{
					SecretsAPI: &fakeClient{},
					VaultsAPI:  &fakeClient{},
					ItemsAPI:   createLister(item2, item2dup),
				}
			},
			assertError: func(t *testing.T, err error) {
				require.ErrorContains(t, err, "found multiple labels with the same key")
			},
			ref: v1.ExternalSecretFind{},
		},
		{
			name: "returns error on duplicate file name",
			client: func() *onepassword.Client {
				item3dup := onepassword.Item{
					ID:       "item-3",
					Title:    "file1-dup",
					Category: "login",
					VaultID:  "vault-id",
					Tags:     []string{"tag1"},
					Files: []onepassword.ItemFile{
						{
							Attributes: onepassword.FileAttributes{
								Name: "certfile",
								ID:   "file-id-dup",
							},
							FieldID: "field-4-dup",
						},
					},
				}
				return &onepassword.Client{
					SecretsAPI: &fakeClient{},
					VaultsAPI:  &fakeClient{},
					ItemsAPI:   createLister(item3, item3dup),
				}
			},
			assertError: func(t *testing.T, err error) {
				require.ErrorContains(t, err, "found multiple labels with the same key")
			},
			ref: v1.ExternalSecretFind{},
		},
		{
			name: "returns error if field name matches file name",
			client: func() *onepassword.Client {
				item2filedup := onepassword.Item{
					ID:       "item-2-dup",
					Title:    "key2-dup",
					Category: "login",
					VaultID:  "vault-id",
					Tags:     []string{"tag1"},
					Files: []onepassword.ItemFile{
						{
							Attributes: onepassword.FileAttributes{
								Name: "db-host",
								ID:   "file-id-dup",
							},
							FieldID: "field-3-dup",
						},
					},
				}
				return &onepassword.Client{
					SecretsAPI: &fakeClient{},
					VaultsAPI:  &fakeClient{},
					ItemsAPI:   createLister(item2, item2filedup),
				}
			},
			assertError: func(t *testing.T, err error) {
				require.ErrorContains(t, err, "found multiple labels with the same key")
			},
			ref: v1.ExternalSecretFind{},
		},
		{
			name: "returns error when list fails",
			client: func() *onepassword.Client {
				fl := &fakeLister{listAllResult: nil}
				fl.listErr = errors.New("list error")
				return &onepassword.Client{
					SecretsAPI: &fakeClient{},
					VaultsAPI:  &fakeClient{},
					ItemsAPI:   fl,
				}
			},
			assertError: func(t *testing.T, err error) {
				require.ErrorContains(t, err, "list error")
			},
			ref: v1.ExternalSecretFind{},
		},
		{
			name: "returns error when get fails",
			client: func() *onepassword.Client {
				fl := &fakeLister{
					listAllResult: []onepassword.ItemOverview{{ID: "item-1", Title: "app-secrets", VaultID: "vault-id"}},
					getErr:        errors.New("get error"),
				}
				return &onepassword.Client{
					SecretsAPI: &fakeClient{},
					VaultsAPI:  &fakeClient{},
					ItemsAPI:   fl,
				}
			},
			assertError: func(t *testing.T, err error) {
				require.ErrorContains(t, err, "get error")
			},
			ref: v1.ExternalSecretFind{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &SecretsClient{
				client:       tt.client(),
				targetPrefix: "op://vault/",
			}
			got, err := p.GetAllSecrets(t.Context(), tt.ref)
			tt.assertError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestCachingGetAllSecrets(t *testing.T) {
	item1 := onepassword.Item{
		ID:       "item1aaaaaaaaaaaaaaaaaaaaa",
		Title:    "key1",
		Category: "login",
		VaultID:  "vault-id",
		Tags:     []string{"tag1"},
		Fields: []onepassword.ItemField{
			{
				ID:        "field1aaaaaaaaaaaaaaaaaaaa",
				Title:     "username",
				FieldType: onepassword.ItemFieldTypeConcealed,
				Value:     "testuser",
			},
			{
				ID:        "field2aaaaaaaaaaaaaaaaaaaa",
				Title:     "password",
				FieldType: onepassword.ItemFieldTypeConcealed,
				Value:     "testpass",
			},
		},
	}
	item2 := onepassword.Item{
		ID:       "item2bbbbbbbbbbbbbbbbbbbbb",
		Title:    "file1",
		Category: "login",
		VaultID:  "vault-id",
		Tags:     []string{"tag2"},
		Files: []onepassword.ItemFile{
			{
				Attributes: onepassword.FileAttributes{
					Name: "certfile",
					ID:   "item2filebbbbbbbbbbbbbbbbb",
				},
				FieldID: "field3bbbbbbbbbbbbbbbbbbbb",
			},
		},
	}

	createLister := func(items ...onepassword.Item) *statefulFakeListerWithCounter {
		fl := &statefulFakeListerWithCounter{
			statefulFakeLister: &statefulFakeLister{
				items: make(map[string]onepassword.Item),
				fileLister: &fakeFileListerWithCounter{
					fakeFileLister: &fakeFileLister{
						readContent: []byte("content"),
					},
				},
			},
		}
		for _, it := range items {
			fl.items[it.ID] = it
			fl.listAllResult = append(fl.listAllResult, onepassword.ItemOverview{
				ID:      it.ID,
				Title:   it.Title,
				VaultID: it.VaultID,
				Tags:    it.Tags,
			})
		}
		return fl
	}

	newCachedClient := func(fl *statefulFakeListerWithCounter) *SecretsClient {
		fc := &fakeClientWithCounter{
			fakeClient: &fakeClient{
				listAllResult: []onepassword.VaultOverview{{ID: "vault-id", Title: "vault"}},
				resolveResult: "testpass",
			},
		}
		return &SecretsClient{
			client:   &onepassword.Client{SecretsAPI: fc, VaultsAPI: fc, ItemsAPI: fl},
			targetID: "vault-id",
			cache:    expirable.NewLRU[string, []byte](100, nil, time.Minute),
		}
	}

	t.Run("second GetAllSecrets call does not re-fetch item list from API", func(t *testing.T) {
		fl := createLister(item1, item2)
		p := newCachedClient(fl)
		find := v1.ExternalSecretFind{}

		_, err := p.GetAllSecrets(t.Context(), find)
		require.NoError(t, err)
		// There can be quite a few list calls depending on the items, so we'll just make sure
		// at least one was made, and that the count doesn't increase on the second call.
		assert.NotZero(t, fl.listCallCount, "first call should list from API")

		previousCallCount := fl.listCallCount
		_, err = p.GetAllSecrets(t.Context(), find)
		require.NoError(t, err)
		assert.Equal(t, previousCallCount, fl.listCallCount, "second call should use item cache, not re-fetch list from API")
	})

	t.Run("second GetAllSecrets call does not re-fetch items from API", func(t *testing.T) {
		fl := createLister(item1)
		p := newCachedClient(fl)
		find := v1.ExternalSecretFind{}

		_, err := p.GetAllSecrets(t.Context(), find)
		require.NoError(t, err)
		assert.Equal(t, 1, fl.getCallCount, "first call should fetch from API")

		_, err = p.GetAllSecrets(t.Context(), find)
		require.NoError(t, err)
		assert.Equal(t, 1, fl.getCallCount, "second call should use item cache, not re-fetch")
	})

	t.Run("second GetAllSecrets call does not re-read files from API", func(t *testing.T) {
		fl := createLister(item2)
		ffl := fl.fileLister.(*fakeFileListerWithCounter)
		p := newCachedClient(fl)
		find := v1.ExternalSecretFind{}

		_, err := p.GetAllSecrets(t.Context(), find)
		require.NoError(t, err)
		assert.Equal(t, 1, ffl.readCallCount, "first call should read file from API")

		_, err = p.GetAllSecrets(t.Context(), find)
		require.NoError(t, err)
		assert.Equal(t, 1, ffl.readCallCount, "second call should use file cache, not re-read")
	})

	t.Run("item fetched by GetAllSecrets is reused by GetSecretMap", func(t *testing.T) {
		fl := createLister(item1)
		p := newCachedClient(fl)

		want := map[string][]byte{"username": []byte("testuser"), "password": []byte("testpass")}
		got, err := p.GetAllSecrets(t.Context(), v1.ExternalSecretFind{})
		require.NoError(t, err)
		assert.Equal(t, 1, fl.getCallCount, "GetAllSecrets fetches item once")
		assert.Equal(t, want, got, "GetAllSecrets should return expected secrets")

		got, err = p.GetSecretMap(t.Context(), v1.ExternalSecretDataRemoteRef{Key: item1.Title})
		require.NoError(t, err)
		assert.Equal(t, 1, fl.getCallCount, "GetSecretMap should use cached item from GetAllSecrets")
		assert.Equal(t, want, got, "GetSecretMap should return expected secrets")

		want = map[string][]byte{"username": []byte("testuser")}
		got, err = p.GetSecretMap(t.Context(), v1.ExternalSecretDataRemoteRef{Key: item1.Title, Property: "username"})
		require.NoError(t, err)
		assert.Equal(t, 1, fl.getCallCount, "GetSecretMap with Property should use cached item from GetAllSecrets")
		assert.Equal(t, want, got, "GetSecretMap with Property should return expected secrets")
	})

	t.Run("item fetched by GetAllSecrets is reused by GetSecret", func(t *testing.T) {
		fl := createLister(item1)
		p := newCachedClient(fl)
		fc := p.client.SecretsAPI.(*fakeClientWithCounter)

		wantAllSecrets := map[string][]byte{"username": []byte("testuser"), "password": []byte("testpass")}
		gotAllSecrets, err := p.GetAllSecrets(t.Context(), v1.ExternalSecretFind{})
		require.NoError(t, err)
		assert.Equal(t, 1, fl.getCallCount, "GetAllSecrets fetches item once")
		assert.Equal(t, 0, fc.resolveCallCount, "GetAllSecrets should not call Resolve")
		assert.Equal(t, wantAllSecrets, gotAllSecrets, "GetAllSecrets should return expected secrets")

		wantSecret := []byte("testpass")
		gotSecret, err := p.GetSecret(t.Context(), v1.ExternalSecretDataRemoteRef{Key: fmt.Sprintf("%s/password", item1.Title)})
		require.NoError(t, err)
		assert.Equal(t, 1, fl.getCallCount, "GetSecret should use cached item from GetAllSecrets")
		assert.Equal(t, 0, fc.resolveCallCount, "GetSecret should not call Resolve due to cached value")
		assert.Equal(t, wantSecret, gotSecret, "GetSecret should return expected secrets")
	})
}

func TestPushAllKeys(t *testing.T) {
	const (
		testExistingItem = "existing-item"
		testOldKey       = "old-key"
	)

	fc := &fakeClient{listAllResult: []onepassword.VaultOverview{{ID: "vault-id", Title: "vault"}}}

	existingItem := onepassword.Item{
		ID: "item-id", Title: testExistingItem, VaultID: "vault-id",
		Fields: []onepassword.ItemField{
			{ID: testOldKey, Title: testOldKey, Value: "old-val", FieldType: onepassword.ItemFieldTypeConcealed},
		},
	}

	newLister := func(existing ...onepassword.Item) *fakeLister {
		fl := &fakeLister{listAllResult: []onepassword.ItemOverview{}}
		if len(existing) > 0 {
			fl.getResult = existing[0]
			fl.listAllResult = []onepassword.ItemOverview{{ID: existing[0].ID, Title: existing[0].Title, VaultID: existing[0].VaultID}}
		}
		return fl
	}

	fieldsMap := func(fields []onepassword.ItemField) map[string]onepassword.ItemField {
		m := make(map[string]onepassword.ItemField, len(fields))
		for _, f := range fields {
			m[f.Title] = f
		}
		return m
	}

	ref := func(key, remoteKey string, meta ...string) v1alpha1.PushSecretData {
		d := v1alpha1.PushSecretData{Match: v1alpha1.PushSecretMatch{SecretKey: key, RemoteRef: v1alpha1.PushSecretRemoteRef{RemoteKey: remoteKey}}}
		if len(meta) > 0 {
			raw := apiextensionsv1.JSON{Raw: []byte(meta[0])}
			d.Metadata = &raw
		}
		return d
	}

	secret := func(kv ...string) *corev1.Secret {
		s := &corev1.Secret{Data: map[string][]byte{}}
		for i := 0; i+1 < len(kv); i += 2 {
			s.Data[kv[i]] = []byte(kv[i+1])
		}
		return s
	}

	t.Run("creates new item with all secret keys as concealed fields", func(t *testing.T) {
		fl := newLister()
		p := &SecretsClient{client: &onepassword.Client{SecretsAPI: fc, VaultsAPI: fc, ItemsAPI: fl}, targetID: "vault-id"}
		require.NoError(t, p.PushSecret(t.Context(), secret("alpha", "val-alpha", "beta", "val-beta"), ref("", "my-item")))
		require.True(t, fl.createCalled)
		assert.False(t, fl.putCalled)
		fm := fieldsMap(fl.createdParams.Fields)
		assert.Equal(t, "val-alpha", fm["alpha"].Value)
		assert.Equal(t, onepassword.ItemFieldTypeConcealed, fm["alpha"].FieldType)
		assert.Equal(t, "val-beta", fm["beta"].Value)
	})

	t.Run("updates existing item with all secret keys", func(t *testing.T) {
		fl := newLister(onepassword.Item{ID: "item-id", Title: testExistingItem, VaultID: "vault-id"})
		p := &SecretsClient{client: &onepassword.Client{SecretsAPI: fc, VaultsAPI: fc, ItemsAPI: fl}, targetID: "vault-id"}
		require.NoError(t, p.PushSecret(t.Context(), secret("key1", "value1", "key2", "value2"), ref("", testExistingItem)))
		assert.False(t, fl.createCalled)
		require.True(t, fl.putCalled)
		fm := fieldsMap(fl.putItem.Fields)
		assert.Equal(t, "value1", fm["key1"].Value)
		assert.Equal(t, "value2", fm["key2"].Value)
	})

	t.Run("applies tags from metadata on create", func(t *testing.T) {
		fl := newLister()
		p := &SecretsClient{client: &onepassword.Client{SecretsAPI: fc, VaultsAPI: fc, ItemsAPI: fl}, targetID: "vault-id"}
		meta := `{"apiVersion":"kubernetes.external-secrets.io/v1alpha1","kind":"PushSecretMetadata","spec":{"tags":["env:prod","team:backend"]}}`
		require.NoError(t, p.PushSecret(t.Context(), secret("k", "v"), ref("", "tagged-item", meta)))
		require.True(t, fl.createCalled)
		assert.Equal(t, []string{"env:prod", "team:backend"}, fl.createdParams.Tags)
	})

	t.Run("removes fields deleted from the secret", func(t *testing.T) {
		fl := newLister(existingItem) // existingItem has field testOldKey
		p := &SecretsClient{client: &onepassword.Client{SecretsAPI: fc, VaultsAPI: fc, ItemsAPI: fl}, targetID: "vault-id"}
		// secret no longer contains testOldKey, only "new-key"
		require.NoError(t, p.PushSecret(t.Context(), secret("new-key", "new-val"), ref("", testExistingItem)))
		require.True(t, fl.putCalled)
		fm := fieldsMap(fl.putItem.Fields)
		assert.Equal(t, "new-val", fm["new-key"].Value, "new field must be added")
		_, stillThere := fm[testOldKey]
		assert.False(t, stillThere, "deleted key must be removed from the 1Password item")
	})
}

func newEnvClient(fc *fakeEnvironmentsClient) *SecretsClient {
	return &SecretsClient{
		client:       &onepassword.Client{EnvironmentsAPI: fc},
		source:       sourceEnvironment,
		targetID:     "env-id",
		targetPrefix: "op://env/env-id/",
	}
}

func TestEnvironmentGetSecret(t *testing.T) {
	t.Run("returns variable value", func(t *testing.T) {
		fc := &fakeEnvironmentsClient{
			envVariables: []onepassword.EnvironmentVariable{
				{Name: "DB_PASSWORD", Value: "s3cret"},
				{Name: "API_KEY", Value: "xyz"},
			},
		}
		p := newEnvClient(fc)

		got, err := p.GetSecret(t.Context(), v1.ExternalSecretDataRemoteRef{Key: "DB_PASSWORD"})
		require.NoError(t, err)
		require.Equal(t, []byte("s3cret"), got)
	})

	t.Run("returns ErrKeyNotFound when variable absent", func(t *testing.T) {
		fc := &fakeEnvironmentsClient{
			envVariables: []onepassword.EnvironmentVariable{
				{Name: "OTHER", Value: "v"},
			},
		}
		p := newEnvClient(fc)

		_, err := p.GetSecret(t.Context(), v1.ExternalSecretDataRemoteRef{Key: "MISSING"})
		require.ErrorIs(t, err, ErrKeyNotFound)
	})

	t.Run("propagates SDK errors", func(t *testing.T) {
		fc := &fakeEnvironmentsClient{envError: errors.New("upstream boom")}
		p := newEnvClient(fc)

		_, err := p.GetSecret(t.Context(), v1.ExternalSecretDataRemoteRef{Key: "ANY"})
		require.ErrorContains(t, err, "upstream boom")
	})

	t.Run("rejects ref.Version", func(t *testing.T) {
		p := newEnvClient(&fakeEnvironmentsClient{})
		_, err := p.GetSecret(t.Context(), v1.ExternalSecretDataRemoteRef{Key: "K", Version: "1"})
		require.ErrorContains(t, err, "is not implemented")
	})

	t.Run("uses cache on subsequent reads", func(t *testing.T) {
		fc := &fakeEnvironmentsClient{
			envVariables: []onepassword.EnvironmentVariable{
				{Name: "K1", Value: "v1"},
				{Name: "K2", Value: "v2"},
			},
		}
		p := newEnvClient(fc)
		p.cache = expirable.NewLRU[string, []byte](100, nil, time.Minute)

		_, err := p.GetSecret(t.Context(), v1.ExternalSecretDataRemoteRef{Key: "K1"})
		require.NoError(t, err)
		_, err = p.GetSecret(t.Context(), v1.ExternalSecretDataRemoteRef{Key: "K2"})
		require.NoError(t, err)
		require.Equal(t, 1, fc.envGetVariablesCalls, "second lookup must hit the cached fetch, not the API")
	})
}

func TestEnvironmentGetSecretMap(t *testing.T) {
	fc := &fakeEnvironmentsClient{
		envVariables: []onepassword.EnvironmentVariable{
			{Name: "K1", Value: "v1"},
			{Name: "K2", Value: "v2"},
		},
	}
	p := newEnvClient(fc)

	t.Run("returns all variables when no property", func(t *testing.T) {
		got, err := p.GetSecretMap(t.Context(), v1.ExternalSecretDataRemoteRef{})
		require.NoError(t, err)
		require.Equal(t, map[string][]byte{"K1": []byte("v1"), "K2": []byte("v2")}, got)
	})

	t.Run("filters by property when set", func(t *testing.T) {
		got, err := p.GetSecretMap(t.Context(), v1.ExternalSecretDataRemoteRef{Property: "K2"})
		require.NoError(t, err)
		require.Equal(t, map[string][]byte{"K2": []byte("v2")}, got)
	})

	t.Run("returns ErrKeyNotFound when property missing", func(t *testing.T) {
		_, err := p.GetSecretMap(t.Context(), v1.ExternalSecretDataRemoteRef{Property: "missing"})
		require.ErrorIs(t, err, ErrKeyNotFound)
	})
}

func TestEnvironmentGetAllSecrets(t *testing.T) {
	fc := &fakeEnvironmentsClient{
		envVariables: []onepassword.EnvironmentVariable{
			{Name: "K1", Value: "v1"},
			{Name: "K2", Value: "v2"},
		},
	}
	p := newEnvClient(fc)

	got, err := p.GetAllSecrets(t.Context(), v1.ExternalSecretFind{})
	require.NoError(t, err)
	require.Equal(t, map[string][]byte{"K1": []byte("v1"), "K2": []byte("v2")}, got)
}

func TestEnvironmentRejectsWrites(t *testing.T) {
	p := newEnvClient(&fakeEnvironmentsClient{})

	t.Run("PushSecret", func(t *testing.T) {
		err := p.PushSecret(t.Context(), &corev1.Secret{Data: map[string][]byte{"k": []byte("v")}}, &fakePushSecretData{secretKey: "k", remoteKey: "rk"})
		require.ErrorContains(t, err, "read-only")
		require.ErrorContains(t, err, "PushSecret")
	})

	t.Run("DeleteSecret", func(t *testing.T) {
		err := p.DeleteSecret(t.Context(), &fakePushSecretData{remoteKey: "rk"})
		require.ErrorContains(t, err, "read-only")
		require.ErrorContains(t, err, "DeleteSecret")
	})

	t.Run("SecretExists", func(t *testing.T) {
		_, err := p.SecretExists(t.Context(), &fakePushSecretData{remoteKey: "rk"})
		require.ErrorContains(t, err, "read-only")
		require.ErrorContains(t, err, "SecretExists")
	})
}

type fakePushSecretData struct {
	secretKey string
	remoteKey string
	property  string
	metadata  *apiextensionsv1.JSON
}

func (f *fakePushSecretData) GetSecretKey() string               { return f.secretKey }
func (f *fakePushSecretData) GetRemoteKey() string               { return f.remoteKey }
func (f *fakePushSecretData) GetProperty() string                { return f.property }
func (f *fakePushSecretData) GetMetadata() *apiextensionsv1.JSON { return f.metadata }

func TestEnvironmentVsVaultCacheIsolation(t *testing.T) {
	fc := &fakeClient{resolveResult: "from-vault"}
	efc := &fakeEnvironmentsClient{
		envVariables: []onepassword.EnvironmentVariable{
			{Name: "shared", Value: "from-env"},
		},
	}

	vault := &SecretsClient{
		client:       &onepassword.Client{SecretsAPI: fc, VaultsAPI: fc},
		source:       sourceVault,
		targetID:     "vault-id",
		targetPrefix: "op://myvault/",
		cache:        expirable.NewLRU[string, []byte](100, nil, time.Minute),
	}
	env := &SecretsClient{
		client:       &onepassword.Client{EnvironmentsAPI: efc},
		source:       sourceEnvironment,
		targetID:     "env-id",
		targetPrefix: "op://env/env-id/",
		cache:        expirable.NewLRU[string, []byte](100, nil, time.Minute),
	}

	gotVault, err := vault.GetSecret(t.Context(), v1.ExternalSecretDataRemoteRef{Key: "shared"})
	require.NoError(t, err)
	require.Equal(t, []byte("from-vault"), gotVault)

	gotEnv, err := env.GetSecret(t.Context(), v1.ExternalSecretDataRemoteRef{Key: "shared"})
	require.NoError(t, err)
	require.Equal(t, []byte("from-env"), gotEnv, "vault and environment must not share cache entries for the same key")
}

func TestProviderValidateStore(t *testing.T) {
	baseAuth := &v1.OnePasswordSDKAuth{
		ServiceAccountSecretRef: esmeta.SecretKeySelector{
			Name: "sa-secret",
			Key:  "token",
		},
	}
	provider := &Provider{}

	mkStore := func(p *v1.OnePasswordSDKProvider) *v1.SecretStore {
		return &v1.SecretStore{
			Kind: "SecretStore",
			Spec: v1.SecretStoreSpec{
				Provider: &v1.SecretStoreProvider{OnePasswordSDK: p},
			},
		}
	}

	tests := []struct {
		name    string
		spec    *v1.OnePasswordSDKProvider
		wantErr string
	}{
		{
			name: "vault only is valid",
			spec: &v1.OnePasswordSDKProvider{Auth: baseAuth, Vault: "myvault"},
		},
		{
			name: "environment only is valid",
			spec: &v1.OnePasswordSDKProvider{Auth: baseAuth, Environment: "env-id"},
		},
		{
			name:    "neither set is invalid",
			spec:    &v1.OnePasswordSDKProvider{Auth: baseAuth},
			wantErr: "exactly one of",
		},
		{
			name:    "both set is invalid",
			spec:    &v1.OnePasswordSDKProvider{Auth: baseAuth, Vault: "v", Environment: "e"},
			wantErr: "mutually exclusive",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := provider.ValidateStore(mkStore(tt.spec))
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestCapabilitiesEnvironmentIsReadOnly(t *testing.T) {
	store := func(config v1.OnePasswordSDKProvider) v1.GenericStore {
		return &v1.SecretStore{Spec: v1.SecretStoreSpec{Provider: &v1.SecretStoreProvider{OnePasswordSDK: &config}}}
	}
	p := &Provider{}
	assert.Contains(t, p.Capabilities(store(v1.OnePasswordSDKProvider{Vault: "vault"})), v1.CapabilityPushSecret)
	assert.NotContains(t, p.Capabilities(store(v1.OnePasswordSDKProvider{Environment: "env"})), v1.CapabilityPushSecret)
	assert.Contains(t, p.Capabilities(store(v1.OnePasswordSDKProvider{Environment: "env"})), v1.CapabilityGetSecret)
}
