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

package doppler

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	corev1 "k8s.io/api/core/v1"
	kclient "sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esv1alpha1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1alpha1"
	v1 "github.com/external-secrets/external-secrets/apis/meta/v1"
	"github.com/external-secrets/external-secrets/providers/v1/doppler/client"
	"github.com/external-secrets/external-secrets/providers/v1/doppler/fake"
)

const (
	validSecretName   = "API_KEY"
	validSecretValue  = "3a3ea4f5"
	validRemoteKey    = "REMOTE_KEY"
	dopplerProject    = "DOPPLER_PROJECT"
	dopplerProjectVal = "auth-api"
	missingSecret     = "INVALID_NAME"
	invalidSecret     = "doppler_project"
	invalidRemoteKey  = "INVALID_REMOTE_KEY"
	missingSecretErr  = "could not get secret"
	missingDeleteErr  = "could not delete secrets"
	missingPushErr    = "could not push secrets"

	testNamespace          = "ns"
	dopplerTokenSecretName = "doppler-token-secret"
	defaultHost            = "https://api.doppler.com"
	storeHost              = "https://doppler.internal.example.com"
	envHost                = "https://doppler-env.example.com"
)

type dopplerTestCase struct {
	label          string
	fakeClient     *fake.DopplerClient
	request        client.SecretRequest
	response       *client.SecretResponse
	remoteRef      *esv1.ExternalSecretDataRemoteRef
	apiErr         error
	expectError    string
	expectedSecret string
	expectedData   map[string][]byte
}

type updateSecretCase struct {
	label       string
	fakeClient  *fake.DopplerClient
	request     client.UpdateSecretsRequest
	remoteRef   *esv1alpha1.PushSecretRemoteRef
	secret      corev1.Secret
	secretData  esv1.PushSecretData
	apiErr      error
	expectError string
}

func makeValidAPIRequest() client.SecretRequest {
	return client.SecretRequest{
		Name: validSecretName,
	}
}

func makeValidPushRequest() client.UpdateSecretsRequest {
	return client.UpdateSecretsRequest{
		Secrets: client.Secrets{
			validRemoteKey: validSecretValue,
		},
	}
}

func makeValidDeleteRequest() client.UpdateSecretsRequest {
	return client.UpdateSecretsRequest{
		ChangeRequests: []client.Change{
			{
				Name:         validRemoteKey,
				OriginalName: validRemoteKey,
				ShouldDelete: true,
			},
		},
	}
}

func makeValidAPIOutput() *client.SecretResponse {
	return &client.SecretResponse{
		Name:  validSecretName,
		Value: validSecretValue,
	}
}

func makeValidRemoteRef() *esv1.ExternalSecretDataRemoteRef {
	return &esv1.ExternalSecretDataRemoteRef{
		Key: validSecretName,
	}
}

func makeValidPushRemoteRef() *esv1alpha1.PushSecretRemoteRef {
	return &esv1alpha1.PushSecretRemoteRef{
		RemoteKey: validRemoteKey,
	}
}

func makeValidSecret() corev1.Secret {
	return corev1.Secret{
		Data: map[string][]byte{
			validSecretName: []byte(validSecretValue),
		},
	}
}

func makeValidSecretData() esv1alpha1.PushSecretData {
	return makeSecretData(validSecretName, *makeValidPushRemoteRef())
}

func makeSecretData(key string, ref esv1alpha1.PushSecretRemoteRef) esv1alpha1.PushSecretData {
	return esv1alpha1.PushSecretData{
		Match: esv1alpha1.PushSecretMatch{
			SecretKey: key,
			RemoteRef: ref,
		},
	}
}

func makeValidDopplerTestCase() *dopplerTestCase {
	return &dopplerTestCase{
		fakeClient:     &fake.DopplerClient{},
		request:        makeValidAPIRequest(),
		response:       makeValidAPIOutput(),
		remoteRef:      makeValidRemoteRef(),
		apiErr:         nil,
		expectError:    "",
		expectedSecret: "",
		expectedData:   make(map[string][]byte),
	}
}

func makeValidUpdateSecretTestCase() *updateSecretCase {
	return &updateSecretCase{
		fakeClient:  &fake.DopplerClient{},
		remoteRef:   makeValidPushRemoteRef(),
		secret:      makeValidSecret(),
		secretData:  makeValidSecretData(),
		apiErr:      nil,
		expectError: "",
	}
}

func makeValidDopplerTestCaseCustom(tweaks ...func(pstc *dopplerTestCase)) *dopplerTestCase {
	pstc := makeValidDopplerTestCase()
	for _, fn := range tweaks {
		fn(pstc)
	}
	pstc.fakeClient.WithSecretFunc(func(req client.SecretRequest) (*client.SecretResponse, error) {
		if pstc.apiErr != nil {
			return nil, pstc.apiErr
		}
		if pstc.response == nil {
			return nil, &client.APIError{Message: "secret not found"}
		}
		return &client.SecretResponse{
			Name:     pstc.response.Name,
			Value:    pstc.response.Value,
			Modified: true,
		}, nil
	})
	return pstc
}

func makeValidUpdateSecretCaseCustom(tweaks ...func(pstc *updateSecretCase)) *updateSecretCase {
	pstc := makeValidUpdateSecretTestCase()
	for _, fn := range tweaks {
		fn(pstc)
	}
	pstc.fakeClient.WithUpdateValue(pstc.request, pstc.apiErr)
	return pstc
}

func TestGetSecret(t *testing.T) {
	setSecret := func(pstc *dopplerTestCase) {
		pstc.label = "set secret"
		pstc.request.Name = dopplerProject
		pstc.response.Name = dopplerProject
		pstc.response.Value = dopplerProjectVal
		pstc.expectedSecret = dopplerProjectVal
		pstc.remoteRef.Key = dopplerProject
	}

	setMissingSecret := func(pstc *dopplerTestCase) {
		pstc.label = "invalid missing secret"
		pstc.remoteRef.Key = missingSecret
		pstc.request.Name = missingSecret
		pstc.response = nil
		pstc.expectError = missingSecretErr
		pstc.apiErr = errors.New("")
	}

	setInvalidSecret := func(pstc *dopplerTestCase) {
		pstc.label = "invalid secret name format"
		pstc.remoteRef.Key = invalidSecret
		pstc.request.Name = invalidSecret
		pstc.response = nil
		pstc.expectError = missingSecretErr
		pstc.apiErr = errors.New("")
	}

	setClientError := func(pstc *dopplerTestCase) {
		pstc.label = "invalid client error" //nolint:goconst
		pstc.response = &client.SecretResponse{}
		pstc.expectError = missingSecretErr
		pstc.apiErr = errors.New("")
	}

	testCases := []*dopplerTestCase{
		makeValidDopplerTestCaseCustom(setSecret),
		makeValidDopplerTestCaseCustom(setMissingSecret),
		makeValidDopplerTestCaseCustom(setInvalidSecret),
		makeValidDopplerTestCaseCustom(setClientError),
	}

	c := Client{}
	for k, tc := range testCases {
		c.doppler = tc.fakeClient
		out, err := c.GetSecret(context.Background(), *tc.remoteRef)
		if !ErrorContains(err, tc.expectError) {
			t.Errorf("[%d] unexpected error: %s, expected: '%s'", k, err.Error(), tc.expectError)
		}
		if err == nil && !cmp.Equal(string(out), tc.expectedSecret) {
			t.Errorf("[%d] unexpected secret data: expected %#v, got %#v", k, tc.expectedSecret, string(out))
		}
	}
}

func TestGetSecretMap(t *testing.T) {
	simpleJSON := func(pstc *dopplerTestCase) {
		pstc.label = "valid unmarshalling"
		pstc.response.Value = `{"API_KEY":"3a3ea4f5"}`
		pstc.expectedData["API_KEY"] = []byte("3a3ea4f5")
	}

	complexJSON := func(pstc *dopplerTestCase) {
		pstc.label = "valid unmarshalling for nested json"
		pstc.response.Value = `{"API_KEY": "3a3ea4f5", "AUTH_SA": {"appID": "a1ea-48bd-8749-b6f5ec3c5a1f"}}`
		pstc.expectedData["API_KEY"] = []byte("3a3ea4f5")
		pstc.expectedData["AUTH_SA"] = []byte(`{"appID": "a1ea-48bd-8749-b6f5ec3c5a1f"}`)
	}

	setInvalidJSON := func(pstc *dopplerTestCase) {
		pstc.label = "invalid json"
		pstc.response.Value = `{"API_KEY": "3a3ea4f`
		pstc.expectError = "unable to unmarshal secret"
	}

	setAPIError := func(pstc *dopplerTestCase) {
		pstc.label = "client error"
		pstc.response = &client.SecretResponse{}
		pstc.expectError = missingSecretErr
		pstc.apiErr = errors.New("")
	}

	testCases := []*dopplerTestCase{
		makeValidDopplerTestCaseCustom(simpleJSON),
		makeValidDopplerTestCaseCustom(complexJSON),
		makeValidDopplerTestCaseCustom(setInvalidJSON),
		makeValidDopplerTestCaseCustom(setAPIError),
	}

	d := Client{}
	for k, tc := range testCases {
		t.Run(tc.label, func(t *testing.T) {
			d.doppler = tc.fakeClient
			out, err := d.GetSecretMap(context.Background(), *tc.remoteRef)
			if !ErrorContains(err, tc.expectError) {
				t.Errorf("[%d] unexpected error: %q, expected: %q", k, err.Error(), tc.expectError)
			}
			if err == nil && !cmp.Equal(out, tc.expectedData) {
				t.Errorf("[%d] unexpected secret data: expected %#v, got %#v", k, tc.expectedData, out)
			}
		})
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

func TestDeleteSecret(t *testing.T) {
	deleteSecret := func(pstc *updateSecretCase) {
		pstc.label = "delete secret"
		pstc.request = makeValidDeleteRequest()
	}

	deleteMissingSecret := func(pstc *updateSecretCase) {
		pstc.label = "delete missing secret"
		pstc.request = makeValidDeleteRequest()
		pstc.remoteRef.RemoteKey = invalidRemoteKey
		pstc.expectError = missingDeleteErr
		pstc.apiErr = errors.New("")
	}

	setClientError := func(pstc *updateSecretCase) {
		pstc.label = "invalid client error"
		pstc.request = makeValidDeleteRequest()
		pstc.expectError = missingDeleteErr
		pstc.apiErr = errors.New("")
	}

	testCases := []*updateSecretCase{
		makeValidUpdateSecretCaseCustom(deleteSecret),
		makeValidUpdateSecretCaseCustom(deleteMissingSecret),
		makeValidUpdateSecretCaseCustom(setClientError),
	}

	c := Client{}
	for k, tc := range testCases {
		c.doppler = tc.fakeClient
		err := c.DeleteSecret(context.Background(), tc.remoteRef)

		if !ErrorContains(err, tc.expectError) {
			t.Errorf("[%d] unexpected error: %s, expected: '%s'", k, err.Error(), tc.expectError)
		}
	}
}

func TestPushSecret(t *testing.T) {
	pushSecret := func(pstc *updateSecretCase) {
		pstc.label = "push secret"
		pstc.request = makeValidPushRequest()
	}

	pushMissingSecretKey := func(pstc *updateSecretCase) {
		pstc.label = "push missing secret key"
		pstc.secretData = makeSecretData(invalidSecret, *makeValidPushRemoteRef())
		pstc.expectError = missingPushErr
		pstc.apiErr = errors.New("")
	}

	pushMissingRemoteSecret := func(pstc *updateSecretCase) {
		pstc.label = "push missing remote secret"
		pstc.secretData = makeSecretData(
			validSecretName,
			esv1alpha1.PushSecretRemoteRef{
				RemoteKey: invalidRemoteKey,
			},
		)
		pstc.expectError = missingPushErr
		pstc.apiErr = errors.New("")
	}

	setClientError := func(pstc *updateSecretCase) {
		pstc.label = "invalid client error"
		pstc.expectError = missingPushErr
		pstc.apiErr = errors.New("")
	}

	testCases := []*updateSecretCase{
		makeValidUpdateSecretCaseCustom(pushSecret),
		makeValidUpdateSecretCaseCustom(pushMissingSecretKey),
		makeValidUpdateSecretCaseCustom(pushMissingRemoteSecret),
		makeValidUpdateSecretCaseCustom(setClientError),
	}

	c := Client{}
	for k, tc := range testCases {
		c.doppler = tc.fakeClient
		err := c.PushSecret(context.Background(), &tc.secret, tc.secretData)

		if !ErrorContains(err, tc.expectError) {
			t.Errorf("[%d] unexpected error: %s, expected: '%s'", k, err.Error(), tc.expectError)
		}
	}
}

func TestSecretExists(t *testing.T) {
	testCases := []struct {
		label       string
		remoteKey   string
		apiErr      error
		expectExist bool
		expectError string
	}{
		{label: "secret exists", remoteKey: validRemoteKey, expectExist: true},
		{label: "secret does not exist", remoteKey: invalidRemoteKey},
		{label: "api error", remoteKey: validRemoteKey, apiErr: errors.New("boom"), expectError: "could not get secrets"},
	}

	for _, tc := range testCases {
		t.Run(tc.label, func(t *testing.T) {
			fakeClient := &fake.DopplerClient{}
			fakeClient.WithSecretsFunc(func(request client.SecretsRequest) (*client.SecretsResponse, error) {
				if request.NameTransformer != "" || request.Format != "" || request.ETag != "" {
					t.Errorf("expected a plain lookup, got %+v", request)
				}
				if tc.apiErr != nil {
					return nil, tc.apiErr
				}
				return &client.SecretsResponse{
					Modified: true,
					Secrets:  client.Secrets{validRemoteKey: validSecretValue},
				}, nil
			})

			// A name transformer and format on the store must not change the lookup.
			c := Client{doppler: fakeClient, nameTransformer: "camel", format: "json"}
			exists, err := c.SecretExists(context.Background(), esv1alpha1.PushSecretRemoteRef{RemoteKey: tc.remoteKey})

			if tc.expectError != "" {
				if !ErrorContains(err, tc.expectError) {
					t.Fatalf("unexpected error: %v, expected: %q", err, tc.expectError)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if exists != tc.expectExist {
				t.Errorf("exists = %v, expected %v", exists, tc.expectExist)
			}
		})
	}
}

type storeModifier func(*esv1.SecretStore) *esv1.SecretStore

func makeSecretStore(fn ...storeModifier) *esv1.SecretStore {
	store := &esv1.SecretStore{
		Spec: esv1.SecretStoreSpec{
			Provider: &esv1.SecretStoreProvider{
				Doppler: &esv1.DopplerProvider{
					Auth: &esv1.DopplerAuth{},
				},
			},
		},
	}
	for _, f := range fn {
		store = f(store)
	}
	return store
}

func withAuth(name, key string, namespace *string) storeModifier {
	return func(store *esv1.SecretStore) *esv1.SecretStore {
		store.Spec.Provider.Doppler.Auth.SecretRef = &esv1.DopplerAuthSecretRef{
			DopplerToken: v1.SecretKeySelector{
				Name:      name,
				Key:       key,
				Namespace: namespace,
			},
		}
		return store
	}
}

func withOIDCAuth(identityID, saName string, saNamespace *string) storeModifier {
	return func(store *esv1.SecretStore) *esv1.SecretStore {
		store.Spec.Provider.Doppler.Auth.SecretRef = nil
		store.Spec.Provider.Doppler.Auth.OIDCConfig = &esv1.DopplerOIDCAuth{
			Identity: identityID,
			ServiceAccountRef: v1.ServiceAccountSelector{
				Name:      saName,
				Namespace: saNamespace,
			},
		}
		return store
	}
}

func withHost(host string) storeModifier {
	return func(store *esv1.SecretStore) *esv1.SecretStore {
		store.Spec.Provider.Doppler.Host = host
		return store
	}
}

type ValidateStoreTestCase struct {
	label string
	store *esv1.SecretStore
	err   error
}

func TestValidateStore(t *testing.T) {
	namespace := testNamespace
	secretName := dopplerTokenSecretName
	testCases := []ValidateStoreTestCase{
		{
			label: "invalid store missing dopplerToken.name",
			store: makeSecretStore(withAuth("", "", nil)),
			err:   errors.New("invalid store: dopplerToken.name cannot be empty"),
		},
		{
			label: "invalid store namespace not allowed",
			store: makeSecretStore(withAuth(secretName, "", &namespace)),
			err:   errors.New("invalid store: namespace should either be empty or match the namespace of the SecretStore for a namespaced SecretStore"),
		},
		{
			label: "valid provide optional dopplerToken.key",
			store: makeSecretStore(withAuth(secretName, "customSecretKey", nil)),
			err:   nil,
		},
		{
			label: "valid namespace not set",
			store: makeSecretStore(withAuth(secretName, "", nil)),
			err:   nil,
		},
		{
			label: "invalid store missing both auth methods",
			store: &esv1.SecretStore{
				Spec: esv1.SecretStoreSpec{
					Provider: &esv1.SecretStoreProvider{
						Doppler: &esv1.DopplerProvider{
							Auth: &esv1.DopplerAuth{},
						},
					},
				},
			},
			err: errors.New("invalid store: either auth.secretRef or auth.oidcConfig must be specified"),
		},
		{
			label: "invalid OIDC missing identityId",
			store: makeSecretStore(withOIDCAuth("", "sa-name", nil)),
			err:   errors.New("invalid store: oidcConfig.identity cannot be empty"),
		},
		{
			label: "invalid OIDC missing serviceAccountRef.name",
			store: makeSecretStore(withOIDCAuth("identity-123", "", nil)),
			err:   errors.New("invalid store: oidcConfig.serviceAccountRef.name cannot be empty"),
		},
		{
			label: "valid OIDC auth",
			store: makeSecretStore(withOIDCAuth("identity-123", "sa-name", nil)),
			err:   nil,
		},
		{
			label: "invalid OIDC namespace not allowed",
			store: makeSecretStore(withOIDCAuth("identity-123", "sa-name", &namespace)),
			err:   errors.New("invalid store: namespace should either be empty or match the namespace of the SecretStore for a namespaced SecretStore"),
		},
		{
			label: "valid custom host",
			store: makeSecretStore(withAuth(secretName, "", nil), withHost(storeHost)),
			err:   nil,
		},
		{
			label: "valid bare host with port",
			store: makeSecretStore(withAuth(secretName, "", nil), withHost("doppler.internal.example.com:8443")),
			err:   nil,
		},
		{
			label: "invalid host",
			store: makeSecretStore(withAuth(secretName, "", nil), withHost(storeHost+"/\x7f")),
			err:   errors.New(`invalid store: host is not a valid URL: parse "https://doppler.internal.example.com/\x7f": net/url: invalid control character in URL`),
		},
		{
			label: "invalid host without hostname",
			store: makeSecretStore(withAuth(secretName, "", nil), withHost("/")),
			err:   errors.New("invalid store: host is not a valid URL: missing hostname"),
		},
		{
			label: "invalid host with a query string",
			store: makeSecretStore(withAuth(secretName, "", nil), withHost(storeHost+"?x=1")),
			err:   errors.New("invalid store: host is not a valid URL: unexpected query, fragment or user info"),
		},
		{
			label: "invalid plain http host",
			store: makeSecretStore(withAuth(secretName, "", nil), withHost("http://doppler.internal.example.com")),
			err:   errors.New(`invalid store: host must use https, got "http"`),
		},
	}
	p := Provider{}
	for _, tc := range testCases {
		t.Run(tc.label, func(t *testing.T) {
			_, err := p.ValidateStore(tc.store)
			if tc.err != nil && err != nil && err.Error() != tc.err.Error() {
				t.Errorf("test failed! want %v, got %v", tc.err, err)
			} else if tc.err == nil && err != nil {
				t.Errorf("want nil got err %v", err)
			} else if tc.err != nil && err == nil {
				t.Errorf("want err %v got nil", tc.err)
			}
		})
	}
}

type NewClientBaseURLTestCase struct {
	label           string
	store           *esv1.SecretStore
	envHost         string
	expectedBaseURL string
}

func TestNewClientBaseURL(t *testing.T) {
	testCases := []NewClientBaseURLTestCase{
		{
			label:           "defaults to the public Doppler API",
			store:           makeSecretStore(withAuth(dopplerTokenSecretName, "", nil)),
			expectedBaseURL: defaultHost,
		},
		{
			label:           "uses the host from the store",
			store:           makeSecretStore(withAuth(dopplerTokenSecretName, "", nil), withHost(storeHost)),
			expectedBaseURL: storeHost,
		},
		{
			label:           "falls back to the environment override",
			store:           makeSecretStore(withAuth(dopplerTokenSecretName, "", nil)),
			envHost:         envHost,
			expectedBaseURL: envHost,
		},
		{
			label:           "store host takes precedence over the environment override",
			store:           makeSecretStore(withAuth(dopplerTokenSecretName, "", nil), withHost(storeHost)),
			envHost:         envHost,
			expectedBaseURL: storeHost,
		},
		{
			label:           "defaults the scheme of a bare host",
			store:           makeSecretStore(withAuth(dopplerTokenSecretName, "", nil), withHost(strings.TrimPrefix(storeHost, "https://"))),
			expectedBaseURL: storeHost,
		},
		{
			label:           "defaults the scheme of a bare host with a port",
			store:           makeSecretStore(withAuth(dopplerTokenSecretName, "", nil), withHost("doppler.internal.example.com:8443")),
			expectedBaseURL: "https://doppler.internal.example.com:8443",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.label, func(t *testing.T) {
			// t.Setenv records the original value and restores it on cleanup,
			// so unsetting afterwards pins the variable as absent without
			// leaking an inherited DOPPLER_BASE_URL into the assertion.
			t.Setenv(customBaseURLEnvVar, tc.envHost)
			if tc.envHost == "" {
				os.Unsetenv(customBaseURLEnvVar)
			}

			p := Provider{}
			secretsClient, err := p.NewClient(context.Background(), tc.store, newFakeKubeClient(), testNamespace)
			if err != nil {
				t.Fatalf("want nil got err %v", err)
			}

			baseURL := secretsClient.(*Client).doppler.BaseURL().String()
			if baseURL != tc.expectedBaseURL {
				t.Errorf("test failed! want %v, got %v", tc.expectedBaseURL, baseURL)
			}
		})
	}
}

func newFakeKubeClient() kclient.Client {
	secret := &corev1.Secret{
		Data: map[string][]byte{
			"dopplerToken": []byte("dp.st.test"),
		},
	}
	secret.Name = dopplerTokenSecretName
	secret.Namespace = testNamespace

	return clientfake.NewClientBuilder().WithObjects(secret).Build()
}

func TestNewClientRejectsBadHostBeforeAuth(t *testing.T) {
	testCases := []struct {
		label string
		store *esv1.SecretStore
	}{
		{
			label: "token auth",
			store: makeSecretStore(withAuth(dopplerTokenSecretName, "", nil), withHost("http://doppler.internal.example.com")),
		},
		{
			label: "oidc auth",
			store: makeSecretStore(withOIDCAuth("identity-123", "sa-name", nil), withHost("http://doppler.internal.example.com")),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.label, func(t *testing.T) {
			t.Setenv(customBaseURLEnvVar, "")
			os.Unsetenv(customBaseURLEnvVar)

			p := Provider{}
			_, err := p.NewClient(context.Background(), tc.store, newFakeKubeClient(), testNamespace)

			if err == nil {
				t.Fatal("want an error for a plain http host, got nil")
			}
			if !strings.Contains(err.Error(), "must use https") {
				t.Errorf("error %q does not name the scheme rejection", err)
			}
		})
	}
}
