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

package vault

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	vault "github.com/hashicorp/vault/api"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/external-secrets/external-secrets/providers/v1/vault/fake"
	vaultutil "github.com/external-secrets/external-secrets/providers/v1/vault/util"
	testingfake "github.com/external-secrets/external-secrets/runtime/testing/fake"
)

// capturedWrite is one recorded WriteWithContext call. Tests need it to read metadata writes.
type capturedWrite struct {
	path string
	data map[string]any
}

// withWriteRecorder returns a copy of logical that records each write, then
// delegates. Needed because fake.ExpectWriteWithContextValue ignores metadata paths.
func withWriteRecorder(logical vaultutil.Logical) (vaultutil.Logical, *[]capturedWrite) {
	fl, ok := logical.(*fake.Logical)
	if !ok {
		return logical, nil
	}
	calls := &[]capturedWrite{}
	wrapped := *fl
	original := fl.WriteWithContextFn
	wrapped.WriteWithContextFn = func(ctx context.Context, path string, data map[string]any) (*vault.Secret, error) {
		*calls = append(*calls, capturedWrite{path: path, data: data})
		return original(ctx, path, data)
	}
	return &wrapped, calls
}

const (
	fakeKey      = "fake-key"
	fakeValue    = "fake-value"
	managedBy    = "managed-by"
	managedByESO = "external-secrets"
)

func TestDeleteSecret(t *testing.T) {
	type args struct {
		store    *esv1.VaultProvider
		vLogical vaultutil.Logical
	}

	type want struct {
		err error
	}
	tests := map[string]struct {
		reason string
		args   args
		ref    *testingfake.PushSecretData
		want   want
		value  []byte
	}{
		"DeleteSecretNoOpKV1": {
			reason: "delete secret is a no-op if v1 secret does not exist",
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV1).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(nil, nil),
					WriteWithContextFn:        fake.ExpectWriteWithContextNoCall(),
					DeleteWithContextFn:       fake.ExpectDeleteWithContextNoCall(),
				},
			},
			want: want{
				err: nil,
			},
		},
		"DeleteSecretNoOpKV2": {
			reason: "delete secret is a no-op if v2 secret does not exist",
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(nil, nil),
					WriteWithContextFn:        fake.ExpectWriteWithContextNoCall(),
					DeleteWithContextFn:       fake.ExpectDeleteWithContextNoCall(),
				},
			},
			want: want{
				err: nil,
			},
		},
		"DeleteSecretFailIfErrorKV1": {
			reason: "delete v1 secret fails if error occurs",
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV1).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(nil, errors.New("failed to read")),
					WriteWithContextFn:        fake.ExpectWriteWithContextNoCall(),
					DeleteWithContextFn:       fake.ExpectDeleteWithContextNoCall(),
				},
			},
			want: want{
				err: errors.New("failed to read"),
			},
		},
		"DeleteSecretFailIfErrorKV2": {
			reason: "delete v2 secret fails if error occurs",
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(nil, errors.New("failed to read")),
					WriteWithContextFn:        fake.ExpectWriteWithContextNoCall(),
					DeleteWithContextFn:       fake.ExpectDeleteWithContextNoCall(),
				},
			},
			want: want{
				err: errors.New("failed to read"),
			},
		},
		"DeleteSecretNotManagedKV1": {
			reason: "delete v1 secret when not managed by ESO",
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV1).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						fakeKey: fakeValue,
						"custom_metadata": map[string]any{
							managedBy: "another-secret-tool",
						},
					}, nil),
					WriteWithContextFn:  fake.ExpectWriteWithContextNoCall(),
					DeleteWithContextFn: fake.NewDeleteWithContextFn(nil, nil),
				},
			},
			want: want{
				err: nil,
			},
		},
		"DeleteSecretNotManagedKV2": {
			reason: "delete v2 secret when not managed by eso",
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						"data": map[string]any{
							fakeKey: fakeValue,
						},
						"custom_metadata": map[string]any{
							managedBy: "another-secret-tool",
						},
					}, nil),
					WriteWithContextFn:  fake.ExpectWriteWithContextNoCall(),
					DeleteWithContextFn: fake.NewDeleteWithContextFn(nil, nil),
				},
			},
			want: want{
				err: nil,
			},
		},
		"DeleteSecretSuccessKV1": {
			reason: "delete secret succeeds if secret is managed by ESO and exists in vault v1",
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV1).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						fakeKey: fakeValue,
						"custom_metadata": map[string]any{
							managedBy: managedByESO,
						},
					}, nil),
					WriteWithContextFn:  fake.ExpectWriteWithContextNoCall(),
					DeleteWithContextFn: fake.NewDeleteWithContextFn(nil, nil),
				},
			},
			want: want{
				err: nil,
			},
		},
		"DeleteSecretSuccessKV2": {
			reason: "delete secret succeeds if secret is managed by ESO and exists in vault v2",
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						"data": map[string]any{
							fakeKey: fakeValue,
						},
						"custom_metadata": map[string]any{
							managedBy: managedByESO,
						},
					}, nil),
					WriteWithContextFn:  fake.ExpectWriteWithContextNoCall(),
					DeleteWithContextFn: fake.NewDeleteWithContextFn(nil, nil),
				},
			},
			want: want{
				err: nil,
			},
		},
		"DeleteSecretErrorKV1": {
			reason: "delete secret fails if error occurs v1",
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV1).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						fakeKey: fakeValue,
						"custom_metadata": map[string]any{
							managedBy: managedByESO,
						},
					}, nil),
					WriteWithContextFn:  fake.ExpectWriteWithContextNoCall(),
					DeleteWithContextFn: fake.NewDeleteWithContextFn(nil, errors.New("failed to delete")),
				},
			},
			want: want{
				err: errors.New("failed to delete"),
			},
		},
		"DeleteSecretErrorKV2": {
			reason: "delete secret fails if error occurs v2",
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						"data": map[string]any{
							fakeKey: fakeValue,
						},
						"custom_metadata": map[string]any{
							managedBy: managedByESO,
						},
					}, nil),
					WriteWithContextFn:  fake.ExpectWriteWithContextNoCall(),
					DeleteWithContextFn: fake.NewDeleteWithContextFn(nil, errors.New("failed to delete")),
				},
			},
			want: want{
				err: errors.New("failed to delete"),
			},
		},
		"DeleteSecretUpdatePropertyKV1": {
			reason: "Secret should only be updated if Property is set v1",
			ref:    &testingfake.PushSecretData{RemoteKey: "secret", Property: fakeKey},
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV1).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						fakeKey: fakeValue,
						"foo":   "bar",
						"custom_metadata": map[string]any{
							managedBy: managedByESO,
						},
					}, nil),
					WriteWithContextFn: fake.ExpectWriteWithContextValue(map[string]any{
						"foo": "bar",
						"custom_metadata": map[string]any{
							managedBy: managedByESO,
						}}),
					DeleteWithContextFn: fake.ExpectDeleteWithContextNoCall(),
				},
			},
			want: want{
				err: nil,
			},
		},
		"DeleteSecretUpdatePropertyKV2": {
			reason: "Secret should only be updated if Property is set v2",
			ref:    &testingfake.PushSecretData{RemoteKey: "secret", Property: fakeKey},
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						"data": map[string]any{
							fakeKey: fakeValue,
							"foo":   "bar",
						},
						"custom_metadata": map[string]any{
							managedBy: managedByESO,
						},
					}, nil),
					WriteWithContextFn:  fake.ExpectWriteWithContextValue(map[string]any{"data": map[string]any{"foo": "bar"}}),
					DeleteWithContextFn: fake.ExpectDeleteWithContextNoCall(),
				},
			},
			want: want{
				err: nil,
			},
		},
		"DeleteSecretIfNoOtherPropertiesKV1": {
			reason: "Secret should only be deleted if no other properties are set v1",
			ref:    &testingfake.PushSecretData{RemoteKey: "secret", Property: "foo"},
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV1).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						"foo": "bar",
						"custom_metadata": map[string]any{
							managedBy: managedByESO,
						},
					}, nil),
					WriteWithContextFn:  fake.ExpectWriteWithContextNoCall(),
					DeleteWithContextFn: fake.NewDeleteWithContextFn(nil, nil),
				},
			},
			want: want{
				err: nil,
			},
		},
		"DeleteSecretIfNoOtherPropertiesKV2": {
			reason: "Secret should only be deleted if no other properties are set v2",
			ref:    &testingfake.PushSecretData{RemoteKey: "secret", Property: "foo"},
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						"data": map[string]any{
							"foo": "bar",
						},
						"custom_metadata": map[string]any{
							managedBy: managedByESO,
						},
					}, nil),
					WriteWithContextFn:  fake.ExpectWriteWithContextNoCall(),
					DeleteWithContextFn: fake.NewDeleteWithContextFn(nil, nil),
				},
			},
			want: want{
				err: nil,
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			ref := testingfake.PushSecretData{RemoteKey: "secret", Property: ""}
			if tc.ref != nil {
				ref = *tc.ref
			}
			client := &client{
				logical: tc.args.vLogical,
				store:   tc.args.store,
			}
			err := client.DeleteSecret(context.Background(), ref)

			// Error nil XOR tc.want.err nil
			if ((err == nil) || (tc.want.err == nil)) && !((err == nil) && (tc.want.err == nil)) {
				t.Errorf("\nTesting DeleteSecret:\nName: %v\nReason: %v\nWant error: %v\nGot error: %v", name, tc.reason, tc.want.err, err)
			}

			// if errors are the same type but their contents do not match
			if err != nil && tc.want.err != nil {
				if !strings.Contains(err.Error(), tc.want.err.Error()) {
					t.Errorf("\nTesting DeleteSecret:\nName: %v\nReason: %v\nWant error: %v\nGot error got nil", name, tc.reason, tc.want.err)
				}
			}
		})
	}
}
func TestPushSecret(t *testing.T) {
	secretKey := "secret-key"
	noPermission := errors.New("no permission")
	type args struct {
		store    *esv1.VaultProvider
		vLogical vaultutil.Logical
	}

	type want struct {
		err           error
		metadataWrite map[string]any
		noDataWrite   bool
	}
	tests := map[string]struct {
		reason string
		args   args
		want   want
		data   *testingfake.PushSecretData
		value  []byte
		secret *corev1.Secret
	}{
		"SetSecretKV1": {
			reason: "secret is successfully set, with no existing vault secret",
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV1).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(nil, nil),
					WriteWithContextFn:        fake.NewWriteWithContextFn(nil, nil),
				},
			},
			want: want{
				err: nil,
			},
		},
		"SetSecretKV2": {
			reason: "secret is successfully set, with no existing vault secret",
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(nil, nil),
					WriteWithContextFn:        fake.NewWriteWithContextFn(nil, nil),
				},
			},
			want: want{
				err: nil,
			},
		},
		"SetSecretWithWriteErrorKV1": {
			reason: "secret cannot be pushed if write fails",
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV1).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(nil, nil),
					WriteWithContextFn:        fake.NewWriteWithContextFn(nil, noPermission),
				},
			},
			want: want{
				err: noPermission,
			},
		},
		"SetSecretWithWriteErrorKV2": {
			reason: "secret cannot be pushed if write fails",
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(nil, nil),
					WriteWithContextFn:        fake.NewWriteWithContextFn(nil, noPermission),
				},
			},
			want: want{
				err: noPermission,
			},
		},
		"SetSecretEqualsPushSecretV1": {
			reason: "vault secret kv equals secret to push kv",
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV1).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						fakeKey: fakeValue,
						"custom_metadata": map[string]any{
							managedBy: managedByESO,
						},
					}, nil),
				},
			},
			want: want{
				err: nil,
			},
		},
		"SetSecretEqualsPushSecretV2": {
			reason: "vault secret kv equals secret to push kv",
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						"data": map[string]any{
							fakeKey: fakeValue,
						},
						"custom_metadata": map[string]any{
							managedBy: managedByESO,
						},
					}, nil),
				},
			},
			want: want{
				err: nil,
			},
		},
		"SetSecretEqualsNestedPushSecretV1": {
			reason: "vault secret with nested JSON equals secret to push, so it is not written again",
			value:  []byte(`{"grant_type":"x","uaa":{"url":"https://uaa.example.com","clientid":"abc"}}`),
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV1).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						"grant_type": "x",
						"uaa": map[string]any{
							"url":      "https://uaa.example.com",
							"clientid": "abc",
						},
						"custom_metadata": map[string]any{
							managedBy: managedByESO,
						},
					}, nil),
					WriteWithContextFn: fake.ExpectWriteWithContextNoCall(),
				},
			},
			want: want{
				err: nil,
			},
		},
		"SetSecretEqualsNestedPushSecretV2": {
			reason: "vault secret with nested JSON equals secret to push, so it is not written again",
			value:  []byte(`{"grant_type":"x","uaa":{"url":"https://uaa.example.com","clientid":"abc"}}`),
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						"data": map[string]any{
							"grant_type": "x",
							"uaa": map[string]any{
								"url":      "https://uaa.example.com",
								"clientid": "abc",
							},
						},
						"custom_metadata": map[string]any{
							managedBy: managedByESO,
						},
					}, nil),
					WriteWithContextFn: fake.ExpectWriteWithContextNoCall(),
				},
			},
			want: want{
				err: nil,
			},
		},
		"SetSecretChangedNestedPushSecretV2": {
			reason: "vault secret with a different nested value is overwritten",
			value:  []byte(`{"grant_type":"x","uaa":{"url":"https://uaa.example.com","clientid":"new"}}`),
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						"data": map[string]any{
							"grant_type": "x",
							"uaa": map[string]any{
								"url":      "https://uaa.example.com",
								"clientid": "abc",
							},
						},
						"custom_metadata": map[string]any{
							managedBy: managedByESO,
						},
					}, nil),
					WriteWithContextFn: fake.ExpectWriteWithContextValue(map[string]any{
						"data": map[string]any{
							"grant_type": "x",
							"uaa": map[string]any{
								"url":      "https://uaa.example.com",
								"clientid": "new",
							},
						},
					}),
				},
			},
			want: want{
				err: nil,
			},
		},
		"SetSecretEqualsNestedArrayAndNumberPushSecretV2": {
			reason: "vault secret with nested arrays and numbers equals secret to push, so it is not written again",
			value:  []byte(`{"port":8080,"hosts":["a","b"],"pools":[{"name":"p1","size":3}]}`),
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					// The Vault API client decodes numbers as json.Number.
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						"data": map[string]any{
							"port":  json.Number("8080"),
							"hosts": []any{"a", "b"},
							"pools": []any{map[string]any{"name": "p1", "size": json.Number("3")}},
						},
						"custom_metadata": map[string]any{
							managedBy: managedByESO,
						},
					}, nil),
					WriteWithContextFn: fake.ExpectWriteWithContextNoCall(),
				},
			},
			want: want{
				err: nil,
			},
		},
		"SetSecretTrailingDataPushSecretV2": {
			reason: "a whole secret value with data after the JSON object is rejected",
			value:  []byte(`{"fake-key":"fake-value"} trailing`),
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						"data": map[string]any{
							fakeKey: fakeValue,
						},
						"custom_metadata": map[string]any{
							managedBy: managedByESO,
						},
					}, nil),
				},
			},
			want: want{
				err: errors.New("invalid JSON format"),
			},
		},
		"SetSecretLargeNumberPushSecretV2": {
			reason: "integers above 2^53 are written to vault without losing precision",
			value:  []byte(`{"id":9007199254740993,"nested":{"id":9007199254740993}}`),
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(nil, nil),
					WriteWithContextFn: fake.ExpectWriteWithContextValue(map[string]any{
						"data": map[string]any{
							"id":     json.Number("9007199254740993"),
							"nested": map[string]any{"id": json.Number("9007199254740993")},
						},
					}),
				},
			},
			want: want{
				err: nil,
			},
		},
		"SetSecretNullPushSecretV1": {
			reason: "a whole secret value of JSON null is rejected instead of panicking",
			value:  []byte(`null`),
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV1).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(nil, nil),
					WriteWithContextFn:        fake.ExpectWriteWithContextNoCall(),
				},
			},
			want: want{
				err: errors.New("error unmarshalling vault secret: invalid JSON format"),
			},
		},
		"PushSecretPropertyKV1": {
			reason: "push secret with property adds the property",
			value:  []byte(fakeValue),
			data:   &testingfake.PushSecretData{SecretKey: secretKey, RemoteKey: "secret", Property: "foo"},
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV1).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						fakeKey: fakeValue,
						"custom_metadata": map[string]any{
							managedBy: managedByESO,
						},
					}, nil),
					WriteWithContextFn: fake.ExpectWriteWithContextValue(map[string]any{
						fakeKey: fakeValue,
						"custom_metadata": map[string]string{
							managedBy: managedByESO,
						},
						"foo": fakeValue,
					}),
				},
			},
			want: want{
				err: nil,
			},
		},
		"PushSecretPropertyKV2": {
			reason: "push secret with property adds the property",
			value:  []byte(fakeValue),
			data:   &testingfake.PushSecretData{SecretKey: secretKey, RemoteKey: "secret", Property: "foo"},
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						"data": map[string]any{
							fakeKey: fakeValue,
						},
						"custom_metadata": map[string]any{
							managedBy: managedByESO,
						},
					}, nil),
					WriteWithContextFn: fake.ExpectWriteWithContextValue(map[string]any{"data": map[string]any{fakeKey: fakeValue, "foo": fakeValue}}),
				},
			},
			want: want{
				err: nil,
			},
		},
		"PushSecretUpdatePropertyKV1": {
			reason: "push secret with property only updates the property",
			value:  []byte("new-value"),
			data:   &testingfake.PushSecretData{SecretKey: secretKey, RemoteKey: "secret", Property: "foo"},
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV1).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						"foo": fakeValue,
						"custom_metadata": map[string]any{
							managedBy: managedByESO,
						},
					}, nil),
					WriteWithContextFn: fake.ExpectWriteWithContextValue(map[string]any{
						"foo": "new-value",
						"custom_metadata": map[string]string{
							managedBy: managedByESO,
						},
					}),
				},
			},
			want: want{
				err: nil,
			},
		},
		"PushSecretUpdatePropertyKV2": {
			reason: "push secret with property only updates the property",
			value:  []byte("new-value"),
			data:   &testingfake.PushSecretData{SecretKey: secretKey, RemoteKey: "secret", Property: "foo"},
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						"data": map[string]any{
							"foo": fakeValue,
						},
						"custom_metadata": map[string]any{
							managedBy: managedByESO,
						},
					}, nil),
					WriteWithContextFn: fake.ExpectWriteWithContextValue(map[string]any{"data": map[string]any{"foo": "new-value"}}),
				},
			},
			want: want{
				err: nil,
			},
		},
		"PushSecretPropertyNoUpdateKV1": {
			reason: "push secret with property only updates the property",
			value:  []byte(fakeValue),
			data:   &testingfake.PushSecretData{SecretKey: secretKey, RemoteKey: "secret", Property: "foo"},
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV1).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						"foo": fakeValue,
						"custom_metadata": map[string]any{
							managedBy: managedByESO,
						},
					}, nil),
					WriteWithContextFn: fake.ExpectWriteWithContextNoCall(),
				},
			},
			want: want{
				err: nil,
			},
		},
		"PushSecretPropertyNoUpdateKV2": {
			reason: "push secret with property only updates the property",
			value:  []byte(fakeValue),
			data:   &testingfake.PushSecretData{SecretKey: secretKey, RemoteKey: "secret", Property: "foo"},
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						"data": map[string]any{
							"foo": fakeValue,
						},
						"custom_metadata": map[string]any{
							managedBy: managedByESO,
						},
					}, nil),
					WriteWithContextFn: fake.ExpectWriteWithContextNoCall(),
				},
			},
			want: want{
				err: nil,
			},
		},
		"SetSecretErrorReadingSecretKV1": {
			reason: "error occurs if secret cannot be read",
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV1).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(nil, noPermission),
				},
			},
			want: want{
				err: fmt.Errorf(errReadSecret, noPermission),
			},
		},
		"SetSecretErrorReadingSecretKV2": {
			reason: "error occurs if secret cannot be read",
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(nil, noPermission),
				},
			},
			want: want{
				err: fmt.Errorf(errReadSecret, noPermission),
			},
		},
		"SetSecretNotManagedByESOV1": {
			reason: "a secret not managed by ESO cannot be updated",
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV1).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						fakeKey: "fake-value2",
						"custom_metadata": map[string]any{
							managedBy: "not-external-secrets",
						},
					}, nil),
				},
			},
			want: want{
				err: errors.New("secret not managed by external-secrets"),
			},
		},
		"SetSecretNotManagedByESOV2": {
			reason: "a secret not managed by ESO cannot be updated",
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						"data": map[string]any{
							fakeKey: "fake-value2",
							"custom_metadata": map[string]any{
								managedBy: "not-external-secrets",
							},
						},
					}, nil),
				},
			},
			want: want{
				err: errors.New("secret not managed by external-secrets"),
			},
		},
		"WholeSecretKV2": {
			reason: "secret is successfully set, with no existing vault secret",
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(nil, nil),
					WriteWithContextFn:        fake.ExpectWriteWithContextValue(map[string]any{"data": map[string]any{"key1": "value1", "key2": "value2"}}),
				},
			},
			data:   &testingfake.PushSecretData{SecretKey: "", RemoteKey: "secret", Property: ""},
			secret: &corev1.Secret{Data: map[string][]byte{"key1": []byte(`value1`), "key2": []byte(`value2`)}},
			want: want{
				err: nil,
			},
		},
		"CASRequiredNewSecretKV2": {
			reason: "CAS required: new secret should be created with cas=0",
			args: args{
				store: makeValidSecretStoreWithCASRequired(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(nil, nil),
					WriteWithContextFn: fake.ExpectWriteWithContextValue(map[string]any{
						"options": map[string]any{
							"cas": 0,
						},
						"data": map[string]any{fakeKey: fakeValue},
					}),
				},
			},
			want: want{
				err: nil,
			},
		},
		"CASRequiredExistingSecretKV2": {
			reason: "CAS required: existing secret should be updated with current version",
			args: args{
				store: makeValidSecretStoreWithCASRequired(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithDataAndMetadataFn(
						map[string]any{
							"data": map[string]any{
								"existing": "value",
							},
						},
						map[string]any{
							"custom_metadata": map[string]any{
								managedBy: managedByESO,
							},
							"current_version": 3,
						},
						nil, nil,
					),
					WriteWithContextFn: fake.ExpectWriteWithContextValue(map[string]any{
						"options": map[string]any{
							"cas": 3,
						},
						"data": map[string]any{fakeKey: fakeValue},
					}),
				},
			},
			want: want{
				err: nil,
			},
		},
		"CASRequiredPropertyUpdateKV2": {
			reason: "CAS required: property update should use current version",
			value:  []byte("property-value"),
			data:   &testingfake.PushSecretData{SecretKey: "secret-key", RemoteKey: "secret", Property: "new-prop"},
			args: args{
				store: makeValidSecretStoreWithCASRequired(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithDataAndMetadataFn(
						map[string]any{
							"data": map[string]any{
								"existing": "value",
							},
						},
						map[string]any{
							"custom_metadata": map[string]any{
								managedBy: managedByESO,
							},
							"current_version": 2,
						},
						nil, nil,
					),
					WriteWithContextFn: fake.ExpectWriteWithContextValue(map[string]any{
						"options": map[string]any{
							"cas": 2,
						},
						"data": map[string]any{
							"existing": "value",
							"new-prop": "property-value",
						},
					}),
				},
			},
			want: want{
				err: nil,
			},
		},
		"CASNotRequiredKV2": {
			reason: "CAS not required: should work without CAS options",
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(nil, nil),
					WriteWithContextFn: fake.ExpectWriteWithContextValue(map[string]any{
						"data": map[string]any{fakeKey: fakeValue},
					}),
				},
			},
			want: want{
				err: nil,
			},
		},
		"CASIgnoredKV1": {
			reason: "CAS ignored for KV v1: should work without CAS options even when required",
			args: args{
				store: makeValidSecretStoreWithCASRequired(esv1.VaultKVStoreV1).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(nil, nil),
					WriteWithContextFn: fake.ExpectWriteWithContextValue(map[string]any{
						fakeKey: fakeValue,
						"custom_metadata": map[string]string{
							managedBy: managedByESO,
						},
					}),
				},
			},
			want: want{
				err: nil,
			},
		},
		"PushSecretNoMetadataDataChangeKV2": {
			reason: "without a metadata block, a data change writes only managed-by, as before custom metadata support",
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithDataAndMetadataFn(
						map[string]any{"data": map[string]any{fakeKey: "old-value"}},
						map[string]any{"custom_metadata": map[string]any{managedBy: managedByESO, "team": "payments"}},
						nil, nil,
					),
					WriteWithContextFn: fake.NewWriteWithContextFn(nil, nil),
				},
			},
			want: want{
				metadataWrite: map[string]any{
					"custom_metadata": map[string]string{managedBy: managedByESO},
				},
			},
		},
		"PushSecretNoMetadataDataUnchangedKV2": {
			reason: "without a metadata block, unchanged data means no write, even if the remote has other custom metadata",
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithDataAndMetadataFn(
						map[string]any{"data": map[string]any{fakeKey: fakeValue}},
						map[string]any{"custom_metadata": map[string]any{managedBy: managedByESO, "team": "payments"}},
						nil, nil,
					),
					WriteWithContextFn: fake.ExpectWriteWithContextNoCall(),
				},
			},
		},
		"PushSecretMergePolicyMergeKV2": {
			reason: "custom metadata merge policy keeps existing remote keys and merges in the new ones, data is left untouched since it is already up to date",
			data: &testingfake.PushSecretData{
				SecretKey: secretKey,
				RemoteKey: "secret",
				Metadata: &apiextensionsv1.JSON{Raw: []byte(`{
					"kind": "PushSecretMetadata",
					"apiVersion": "kubernetes.external-secrets.io/v1alpha1",
					"spec": {
						"mergePolicy": "Merge",
						"customMetadata": {
							"namespace": "test-namespace"
						}
					}
				}`)},
			},
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithDataAndMetadataFn(
						map[string]any{
							"data": map[string]any{
								fakeKey: fakeValue,
							},
						},
						map[string]any{
							"custom_metadata": map[string]any{
								managedBy: managedByESO,
								"team":    "payments",
							},
						},
						nil, nil,
					),
					WriteWithContextFn: fake.NewWriteWithContextFn(nil, nil),
				},
			},
			want: want{
				err: nil,
				metadataWrite: map[string]any{
					"custom_metadata": map[string]string{
						managedBy:   managedByESO,
						"team":      "payments",
						"namespace": "test-namespace",
					},
				},
				noDataWrite: true,
			},
		},
		"PushSecretMergePolicyReplaceKV2": {
			reason: "custom metadata replace policy drops remote keys that are not in the new metadata spec",
			data: &testingfake.PushSecretData{
				SecretKey: secretKey,
				RemoteKey: "secret",
				Metadata: &apiextensionsv1.JSON{Raw: []byte(`{
					"kind": "PushSecretMetadata",
					"apiVersion": "kubernetes.external-secrets.io/v1alpha1",
					"spec": {
						"mergePolicy": "Replace",
						"customMetadata": {
							"namespace": "test-namespace"
						}
					}
				}`)},
			},
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithDataAndMetadataFn(
						map[string]any{
							"data": map[string]any{
								fakeKey: fakeValue,
							},
						},
						map[string]any{
							"custom_metadata": map[string]any{
								managedBy:   managedByESO,
								"team":      "payments",
								"namespace": "test-namespace",
							},
						},
						nil, nil,
					),
					WriteWithContextFn: fake.NewWriteWithContextFn(nil, nil),
				},
			},
			// "team" is intentionally absent here: it is present on the remote
			// secret but not in the pushed spec, so it must be dropped under
			// Replace. If the policy above were wrongly set to "Merge", "team"
			// would survive into the write and this assertion would fail.
			want: want{
				err: nil,
				metadataWrite: map[string]any{
					"custom_metadata": map[string]string{
						managedBy:   managedByESO,
						"namespace": "test-namespace",
					},
				},
				noDataWrite: true,
			},
		},
		"PushSecretInvalidMetadataKindKV2": {
			reason: "a PushSecretMetadata with the wrong kind must be rejected before any write",
			data: &testingfake.PushSecretData{
				SecretKey: secretKey,
				RemoteKey: "secret",
				Metadata: &apiextensionsv1.JSON{Raw: []byte(`{
					"kind": "NotPushSecretMetadata",
					"apiVersion": "kubernetes.external-secrets.io/v1alpha1",
					"spec": {
						"mergePolicy": "Merge"
					}
				}`)},
			},
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(nil, nil),
					WriteWithContextFn:        fake.ExpectWriteWithContextNoCall(),
				},
			},
			want: want{
				err: errors.New("failed to parse push secret metadata"),
			},
		},
		// Security regression tests: ensure json.Unmarshal errors don't leak secret data
		"InvalidJSONDoesNotLeakSecretDataKV1": {
			reason: "json.Unmarshal error should not leak secret data in error message",
			value:  []byte(`not-valid-json-contains-secret-8019210420527506405`),
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV1).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(nil, nil),
				},
			},
			want: want{
				err: errors.New("error unmarshalling vault secret: invalid JSON format"),
			},
		},
		"InvalidJSONDoesNotLeakSecretDataKV2": {
			reason: "json.Unmarshal error should not leak secret data in error message",
			value:  []byte(`not-valid-json-contains-secret-8019210420527506405`),
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(nil, nil),
				},
			},
			want: want{
				err: errors.New("error unmarshalling vault secret: invalid JSON format"),
			},
		},
		"InvalidJSONCompareDoesNotLeakSecretDataKV1": {
			reason: "json.Unmarshal error during comparison should not leak secret data",
			value:  []byte(`invalid-json-with-api-key-12345`),
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV1).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						fakeKey: fakeValue,
						"custom_metadata": map[string]any{
							managedBy: managedByESO,
						},
					}, nil),
				},
			},
			want: want{
				err: errors.New("error unmarshalling incoming secret value: invalid JSON format"),
			},
		},
		"InvalidJSONCompareDoesNotLeakSecretDataKV2": {
			reason: "json.Unmarshal error during comparison should not leak secret data",
			value:  []byte(`invalid-json-with-api-key-12345`),
			args: args{
				store: makeValidSecretStoreWithVersion(esv1.VaultKVStoreV2).Spec.Provider.Vault,
				vLogical: &fake.Logical{
					ReadWithDataWithContextFn: fake.NewReadWithContextFn(map[string]any{
						"data": map[string]any{
							fakeKey: fakeValue,
						},
						"custom_metadata": map[string]any{
							managedBy: managedByESO,
						},
					}, nil),
				},
			},
			want: want{
				err: errors.New("error unmarshalling incoming secret value: invalid JSON format"),
			},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			data := testingfake.PushSecretData{SecretKey: secretKey, RemoteKey: "secret", Property: ""}
			if tc.data != nil {
				data = *tc.data
			}
			vLogical := tc.args.vLogical
			var writes *[]capturedWrite
			if tc.want.metadataWrite != nil || tc.want.noDataWrite {
				vLogical, writes = withWriteRecorder(vLogical)
			}
			client := &client{
				logical: vLogical,
				store:   tc.args.store,
			}
			s := tc.secret
			if s == nil {
				val := tc.value
				if val == nil {
					val = []byte(`{"fake-key":"fake-value"}`)
				}
				s = &corev1.Secret{Data: map[string][]byte{secretKey: val}}
			}
			err := client.PushSecret(context.Background(), s, data)

			// Error nil XOR tc.want.err nil
			if ((err == nil) || (tc.want.err == nil)) && !((err == nil) && (tc.want.err == nil)) {
				t.Errorf("\nTesting SetSecret:\nName: %v\nReason: %v\nWant error: %v\nGot error: %v", name, tc.reason, tc.want.err, err)
			}

			// if errors are the same type but their contents do not match
			if err != nil && tc.want.err != nil {
				if !strings.Contains(err.Error(), tc.want.err.Error()) {
					t.Errorf("\nTesting SetSecret:\nName: %v\nReason: %v\nWant error: %v\nGot error got nil", name, tc.reason, tc.want.err)
				}
			}

			// Security regression: ensure error messages don't leak secret data
			if err != nil && tc.value != nil {
				secretData := string(tc.value)
				if strings.Contains(err.Error(), secretData) {
					t.Errorf("\nSECURITY REGRESSION: Error message contains secret data!\nName: %v\nSecret data: %v\nError: %v", name, secretData, err)
				}
			}

			// Custom metadata merge policies write to the metadata path, which
			// fake.ExpectWriteWithContextValue does not validate. Cases that set
			// want.metadataWrite record every write and assert on the metadata one directly.
			if tc.want.metadataWrite != nil {
				found := false
				for _, call := range *writes {
					if !strings.Contains(call.path, "metadata") {
						continue
					}
					found = true
					if !reflect.DeepEqual(call.data, tc.want.metadataWrite) {
						t.Errorf("\nTesting PushSecret metadata write:\nName: %v\nReason: %v\nWant: %#v\nGot: %#v", name, tc.reason, tc.want.metadataWrite, call.data)
					}
				}
				if !found {
					t.Errorf("\nTesting PushSecret metadata write:\nName: %v\nReason: %v\nWant a metadata write, but none was recorded", name, tc.reason)
				}
			}

			// Metadata-only updates must not touch the data path. Any captured
			// write whose path is not the metadata path is a data write that
			// should have been skipped because the remote data already matched.
			if tc.want.noDataWrite {
				for _, call := range *writes {
					if !strings.Contains(call.path, "metadata") {
						t.Errorf("\nTesting PushSecret:\nName: %v\nReason: %v\nWant no data write, but a write to %q was recorded: %#v", name, tc.reason, call.path, call.data)
					}
				}
			}
		})
	}
}

func TestReconcileKV2Metadata(t *testing.T) {
	type want struct {
		meta   map[string]string
		update bool
		err    error
	}
	tests := map[string]struct {
		reason     string
		remoteMeta map[string]string
		spec       PushSecretMetadataSpec
		want       want
	}{
		"NewSecretManagedByOnly": {
			reason: "an empty spec on a new secret writes only the ownership tag",
			want:   want{meta: map[string]string{managedBy: managedByESO}, update: true},
		},
		"NewSecretMergesSuppliedCustomMetadata": {
			reason: "custom metadata supplied on a new secret is merged alongside the ownership tag",
			spec:   PushSecretMetadataSpec{CustomMetadata: map[string]string{"team": "payments"}},
			want:   want{meta: map[string]string{managedBy: managedByESO, "team": "payments"}, update: true},
		},
		"NewSecretCannotOverrideManagedBy": {
			reason: "managed-by is reserved and always re-asserted after merging user-supplied metadata",
			spec:   PushSecretMetadataSpec{CustomMetadata: map[string]string{managedBy: "someone-else"}},
			want:   want{meta: map[string]string{managedBy: managedByESO}, update: true},
		},
		"NewSecretUnsupportedMergePolicyErrors": {
			reason: "an invalid merge policy is rejected for a new secret",
			spec:   PushSecretMetadataSpec{MergePolicy: "NotSupportedMergePolicy"},
			want:   want{err: errors.New("unsupported merge policy")},
		},
		"ExistingSecretAlreadyUpToDateNeedsNoUpdate": {
			reason:     "when the desired metadata matches the remote metadata exactly, no write is required",
			remoteMeta: map[string]string{managedBy: managedByESO},
			want:       want{meta: map[string]string{managedBy: managedByESO}, update: false},
		},
		"ExistingSecretDefaultMergePolicyIsReplace": {
			reason:     "an empty mergePolicy defaults to Replace, as in the GCP provider",
			remoteMeta: map[string]string{managedBy: managedByESO, "team": "payments"},
			spec:       PushSecretMetadataSpec{CustomMetadata: map[string]string{"namespace": "test-namespace"}},
			want:       want{meta: map[string]string{managedBy: managedByESO, "namespace": "test-namespace"}, update: true},
		},
		"ExistingSecretMergePolicyReplaceDropsKeysNotInSpec": {
			reason:     "Replace should discard remote keys that are not part of the new custom metadata",
			remoteMeta: map[string]string{managedBy: managedByESO, "team": "payments"},
			spec:       PushSecretMetadataSpec{MergePolicy: MergePolicyReplace, CustomMetadata: map[string]string{"namespace": "test-namespace"}},
			want:       want{meta: map[string]string{managedBy: managedByESO, "namespace": "test-namespace"}, update: true},
		},
		"ExistingSecretMergePolicyMergeWithNoChangesNeedsNoUpdate": {
			reason:     "when the merged result is identical to the remote metadata, no write is required",
			remoteMeta: map[string]string{managedBy: managedByESO, "team": "payments"},
			spec:       PushSecretMetadataSpec{MergePolicy: MergePolicyMerge, CustomMetadata: map[string]string{"team": "payments"}},
			want:       want{meta: map[string]string{managedBy: managedByESO, "team": "payments"}, update: false},
		},
		"ExistingSecretCannotOverrideManagedByViaMerge": {
			reason:     "managed-by is reserved and always re-asserted after merging into an existing secret's metadata",
			remoteMeta: map[string]string{managedBy: managedByESO, "team": "payments"},
			spec:       PushSecretMetadataSpec{MergePolicy: MergePolicyMerge, CustomMetadata: map[string]string{managedBy: "someone-else", "namespace": "test-namespace"}},
			want:       want{meta: map[string]string{managedBy: managedByESO, "team": "payments", "namespace": "test-namespace"}, update: true},
		},
		"ExistingSecretCannotOverrideManagedByViaReplace": {
			reason:     "managed-by is reserved and always re-asserted after replacing an existing secret's metadata",
			remoteMeta: map[string]string{managedBy: managedByESO, "team": "payments"},
			spec:       PushSecretMetadataSpec{MergePolicy: MergePolicyReplace, CustomMetadata: map[string]string{managedBy: "someone-else", "namespace": "test-namespace"}},
			want:       want{meta: map[string]string{managedBy: managedByESO, "namespace": "test-namespace"}, update: true},
		},
		"ExistingSecretUnsupportedMergePolicyErrors": {
			reason:     "an invalid merge policy must be rejected even for an already-managed secret",
			remoteMeta: map[string]string{managedBy: managedByESO},
			spec:       PushSecretMetadataSpec{MergePolicy: "NotSupportedMergePolicy"},
			want:       want{err: errors.New("unsupported merge policy")},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			gotMeta, gotUpdate, err := reconcileKV2Metadata(tc.remoteMeta, tc.spec)

			if tc.want.err != nil {
				if err == nil || !strings.Contains(err.Error(), tc.want.err.Error()) {
					t.Errorf("\nName: %v\nReason: %v\nWant error containing: %v\nGot error: %v", name, tc.reason, tc.want.err, err)
				}
				return
			}
			if err != nil {
				t.Errorf("\nName: %v\nReason: %v\nWant no error\nGot error: %v", name, tc.reason, err)
				return
			}

			if !reflect.DeepEqual(tc.want.meta, gotMeta) {
				t.Errorf("\nName: %v\nReason: %v\nWant metadata: %#v\nGot metadata: %#v", name, tc.reason, tc.want.meta, gotMeta)
			}

			if gotUpdate != tc.want.update {
				t.Errorf("\nName: %v\nReason: %v\nWant update: %v\nGot update: %v", name, tc.reason, tc.want.update, gotUpdate)
			}
		})
	}
}

func makeValidSecretStoreWithCASRequired(version esv1.VaultKVStoreVersion) *esv1.SecretStore {
	store := makeValidSecretStoreWithVersion(version)
	store.Spec.Provider.Vault.CheckAndSet = &esv1.VaultCheckAndSet{
		Required: true,
	}
	return store
}
