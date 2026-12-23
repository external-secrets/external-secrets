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
	"fmt"
	"regexp"
	"sync"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/external-secrets/external-secrets/runtime/cache"
)

func TestManagerGet(t *testing.T) {
	scheme := runtime.NewScheme()

	// add kubernetes schemes
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(apiextensionsv1.AddToScheme(scheme))

	// add external-secrets schemes
	utilruntime.Must(esv1.AddToScheme(scheme))

	// We have a test provider to control
	// the behavior of the NewClient func.
	fakeProvider := &WrapProvider{}
	esv1.ForceRegister(fakeProvider, &esv1.SecretStoreProvider{
		AWS: &esv1.AWSProvider{},
	}, esv1.MaintenanceStatusMaintained)

	// fake clients are re-used to compare the
	// in-memory reference
	clientA := &MockFakeClient{id: "1"}
	clientB := &MockFakeClient{id: "2"}

	const testNamespace = "foo"

	readyStatus := esv1.SecretStoreStatus{
		Conditions: []esv1.SecretStoreStatusCondition{
			{
				Type:   esv1.SecretStoreReady,
				Status: corev1.ConditionTrue,
			},
		},
	}

	fakeSpec := esv1.SecretStoreSpec{
		Provider: &esv1.SecretStoreProvider{
			AWS: &esv1.AWSProvider{},
		},
	}

	defaultStore := &esv1.SecretStore{
		Kind:      esv1.SecretStoreKind,
		Name:      "foo",
		Namespace: testNamespace,
		Spec:      fakeSpec,
		Status:    readyStatus,
	}

	otherStore := &esv1.SecretStore{
		Kind:      esv1.SecretStoreKind,
		Name:      "other",
		Namespace: testNamespace,
		Spec:      fakeSpec,
		Status:    readyStatus,
	}

	var mgr *Manager

	provKey := clientKey{
		providerType: "*secretstore.WrapProvider",
	}

	type fields struct {
		client    client.Client
		clientMap map[clientKey]*clientVal
	}
	type args struct {
		storeRef  esv1.SecretStoreRef
		namespace string
		sourceRef *esv1.StoreGeneratorSourceRef
	}
	tests := []struct {
		name              string
		fields            fields
		args              args
		clientConstructor func(
			ctx context.Context,
			store esv1.GenericStore,
			kube client.Client,
			namespace string) (esv1.SecretsClient, error)
		verify     func(esv1.SecretsClient)
		afterClose func()
		want       esv1.SecretsClient
		wantErr    bool
	}{
		{
			name:    "creates a new client from storeRef and stores it",
			wantErr: false,
			fields: fields{
				client: fakeclient.NewClientBuilder().
					WithScheme(scheme).
					WithObjects(defaultStore).
					Build(),
				clientMap: make(map[clientKey]*clientVal),
			},
			args: args{
				storeRef: esv1.SecretStoreRef{
					Name: defaultStore.Name,
					Kind: esv1.SecretStoreKind,
				},
				namespace: defaultStore.Namespace,
				sourceRef: nil,
			},
			clientConstructor: func(_ context.Context, _ esv1.GenericStore, _ client.Client, _ string) (esv1.SecretsClient, error) {
				return clientA, nil
			},
			verify: func(sc esv1.SecretsClient) {
				// we now must have this provider in the clientMap
				// and it mustbe the client defined in clientConstructor
				assert.NotNil(t, sc)
				c, ok := mgr.clientMap[provKey]
				require.True(t, ok)
				assert.Same(t, c.client, clientA)
			},

			afterClose: func() {
				v, ok := mgr.clientMap[provKey]
				assert.False(t, ok)
				assert.Nil(t, v)
			},
		},
		{
			name:    "creates a new client using both storeRef and sourceRef",
			wantErr: false,
			fields: fields{
				client: fakeclient.NewClientBuilder().
					WithScheme(scheme).
					WithObjects(otherStore).
					Build(),
				clientMap: make(map[clientKey]*clientVal),
			},
			args: args{
				storeRef: esv1.SecretStoreRef{
					Name: defaultStore.Name,
					Kind: esv1.SecretStoreKind,
				},
				// this should take precedence
				sourceRef: &esv1.StoreGeneratorSourceRef{
					SecretStoreRef: &esv1.SecretStoreRef{
						Name: otherStore.Name,
						Kind: esv1.SecretStoreKind,
					},
				},
				namespace: defaultStore.Namespace,
			},
			clientConstructor: func(_ context.Context, _ esv1.GenericStore, _ client.Client, _ string) (esv1.SecretsClient, error) {
				return clientB, nil
			},
			verify: func(sc esv1.SecretsClient) {
				// we now must have this provider in the clientMap
				// and it mustbe the client defined in clientConstructor
				assert.NotNil(t, sc)
				c, ok := mgr.clientMap[provKey]
				assert.True(t, ok)
				assert.Same(t, c.client, clientB)
			},

			afterClose: func() {
				v, ok := mgr.clientMap[provKey]
				assert.False(t, ok)
				assert.True(t, clientB.closeCalled)
				assert.Nil(t, v)
			},
		},
		{
			name:    "sourceRef overrides storeRef if both configured",
			wantErr: false,
			fields: fields{
				client: fakeclient.NewClientBuilder().
					WithScheme(scheme).
					WithObjects(defaultStore, otherStore).
					Build(),
				clientMap: make(map[clientKey]*clientVal),
			},
			args: args{
				storeRef: esv1.SecretStoreRef{
					Name: defaultStore.Name,
					Kind: esv1.SecretStoreKind,
				},
				sourceRef: &esv1.StoreGeneratorSourceRef{
					SecretStoreRef: &esv1.SecretStoreRef{
						Name: otherStore.Name,
						Kind: esv1.SecretStoreKind,
					},
				},
				namespace: testNamespace,
			},
			clientConstructor: func(_ context.Context, store esv1.GenericStore, _ client.Client, _ string) (esv1.SecretsClient, error) {
				// Assert that NewClient receives the *referenced* store, not the primary
				assert.Equal(t, otherStore.Name, store.GetName(),
					"NewClient should receive the sourceRef store, not the primary storeRef")
				assert.Equal(t, esv1.SecretStoreKind, store.GetKind())
				return clientB, nil
			},
			verify: func(sc esv1.SecretsClient) {
				assert.NotNil(t, sc)
				assert.Same(t, sc, clientB)
			},
			afterClose: func() {
				_, ok := mgr.clientMap[provKey]
				assert.False(t, ok)
			},
		},
		{
			name:    "retrieve cached client when store matches",
			wantErr: false,
			fields: fields{
				client: fakeclient.NewClientBuilder().
					WithScheme(scheme).
					WithObjects(defaultStore).
					Build(),
				clientMap: map[clientKey]*clientVal{
					provKey: {
						client: clientA,
						store:  defaultStore,
					},
				},
			},
			args: args{
				storeRef: esv1.SecretStoreRef{
					Name: defaultStore.Name,
					Kind: esv1.SecretStoreKind,
				},
				namespace: defaultStore.Namespace,
				sourceRef: nil,
			},
			clientConstructor: func(_ context.Context, _ esv1.GenericStore, _ client.Client, _ string) (esv1.SecretsClient, error) {
				// constructor should not be called,
				// the client from the cache should be returned instead
				t.Fail()
				return nil, nil
			},
			verify: func(sc esv1.SecretsClient) {
				// verify that the secretsClient is the one from cache
				assert.NotNil(t, sc)
				c, ok := mgr.clientMap[provKey]
				assert.True(t, ok)
				assert.Same(t, c.client, clientA)
				assert.Same(t, sc, clientA)
			},

			afterClose: func() {
				v, ok := mgr.clientMap[provKey]
				assert.False(t, ok)
				assert.True(t, clientA.closeCalled)
				assert.Nil(t, v)
			},
		},
		{
			name:    "create new client when store doesn't match",
			wantErr: false,
			fields: fields{
				client: fakeclient.NewClientBuilder().
					WithScheme(scheme).
					WithObjects(otherStore).
					Build(),
				clientMap: map[clientKey]*clientVal{
					provKey: {
						// we have clientA in cache pointing at defaultStore
						client: clientA,
						store:  defaultStore,
					},
				},
			},
			args: args{
				storeRef: esv1.SecretStoreRef{
					Name: otherStore.Name,
					Kind: esv1.SecretStoreKind,
				},
				namespace: otherStore.Namespace,
				sourceRef: nil,
			},
			clientConstructor: func(_ context.Context, _ esv1.GenericStore, _ client.Client, _ string) (esv1.SecretsClient, error) {
				// because there is a store mismatch
				// we create a new client
				return clientB, nil
			},
			verify: func(sc esv1.SecretsClient) {
				// verify that SecretsClient is NOT the one from cache
				assert.NotNil(t, sc)
				c, ok := mgr.clientMap[provKey]
				assert.True(t, ok)
				assert.Same(t, c.client, clientB)
				assert.Same(t, sc, clientB)
				assert.True(t, clientA.closeCalled)
			},
			afterClose: func() {
				v, ok := mgr.clientMap[provKey]
				assert.False(t, ok)
				assert.True(t, clientB.closeCalled)
				assert.Nil(t, v)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr = &Manager{
				log:             logr.Discard(),
				client:          tt.fields.client,
				enableFloodgate: true,
				clientMap:       tt.fields.clientMap,
			}
			fakeProvider.newClientFunc = tt.clientConstructor
			clientA.closeCalled = false
			clientB.closeCalled = false
			got, err := mgr.Get(context.Background(), tt.args.storeRef, tt.args.namespace, tt.args.sourceRef)
			if (err != nil) != tt.wantErr {
				t.Errorf("Manager.Get() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			tt.verify(got)
			mgr.Close(context.Background())
			tt.afterClose()
		})
	}
}

func TestShouldProcessSecret(t *testing.T) {
	scheme := runtime.NewScheme()

	// add kubernetes schemes
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(apiextensionsv1.AddToScheme(scheme))

	// add external-secrets schemes
	utilruntime.Must(esv1.AddToScheme(scheme))

	testNamespace := "test-a"
	testCases := []struct {
		name       string
		conditions []esv1.ClusterSecretStoreCondition
		namespace  *corev1.Namespace
		wantErr    string
		want       bool
	}{
		{
			name: "processes a regex condition",
			conditions: []esv1.ClusterSecretStoreCondition{
				{
					NamespaceRegexes: []string{`test-*`},
				},
			},
			namespace: &corev1.Namespace{
				Name: testNamespace,
			},
			want: true,
		},
		{
			name: "process multiple regexes",
			conditions: []esv1.ClusterSecretStoreCondition{
				{
					NamespaceRegexes: []string{`nope`, `test-*`},
				},
			},
			namespace: &corev1.Namespace{
				Name: testNamespace,
			},
			want: true,
		},
		{
			name: "shouldn't process if nothing matches",
			conditions: []esv1.ClusterSecretStoreCondition{
				{
					NamespaceRegexes: []string{`nope`},
				},
			},
			namespace: &corev1.Namespace{
				Name: testNamespace,
			},
			want: false,
		},
	}

	for _, tt := range testCases {
		t.Run(tt.name, func(t *testing.T) {
			fakeSpec := esv1.SecretStoreSpec{
				Conditions: tt.conditions,
			}

			defaultStore := &esv1.ClusterSecretStore{
				Kind:      esv1.ClusterSecretStoreKind,
				Name:      "foo",
				Namespace: tt.namespace.Name,
				Spec:      fakeSpec,
			}

			client := fakeclient.NewClientBuilder().WithScheme(scheme).WithObjects(defaultStore, tt.namespace).Build()
			clientMap := make(map[clientKey]*clientVal)
			mgr := &Manager{
				log:             logr.Discard(),
				client:          client,
				enableFloodgate: true,
				clientMap:       clientMap,
			}

			got, err := mgr.shouldProcessSecret(defaultStore, tt.namespace.Name)
			require.NoError(t, err)

			assert.Equal(t, tt.want, got)
		})
	}
}

// resetNamespaceRegexCache swaps in an empty cache for the test, so results do not depend on run order.
func resetNamespaceRegexCache(t *testing.T) {
	t.Helper()
	orig := namespaceRegexCache
	namespaceRegexCache = cache.Must[*regexp.Regexp](namespaceRegexCacheSize, nil)
	t.Cleanup(func() { namespaceRegexCache = orig })
}

func TestMatchNamespaceRegex(t *testing.T) {
	resetNamespaceRegexCache(t)

	patterns := []string{`test-*`, `^test-a$`, `^prod-[a-z]+$`, `nope`, `(`, `[a-`, `a{2,1}`, ``}
	namespaces := []string{"test-a", "test-b", "prod-x", "other", ""}

	// The first pass compiles, the second pass is served from the cache.
	// compiled holds the regexp each valid pattern had after its first call, so a later
	// call that recompiles instead of hitting the cache is caught by pointer equality.
	compiled := map[string]*regexp.Regexp{}
	for pass := range 2 {
		for _, pattern := range patterns {
			for _, ns := range namespaces {
				want, wantErr := regexp.MatchString(pattern, ns)
				got, err := matchNamespaceRegex(pattern, ns)
				assert.Equal(t, want, got, "pass %d pattern %q namespace %q", pass, pattern, ns)
				re, found := namespaceRegexCache.Get("", cache.Key{Name: pattern})
				if wantErr != nil {
					assert.EqualError(t, err, wantErr.Error(), "pass %d pattern %q", pass, pattern)
					assert.False(t, found, "invalid pattern %q must not be cached", pattern)
					continue
				}
				assert.NoError(t, err, "pass %d pattern %q", pass, pattern)
				require.True(t, found, "pass %d pattern %q must be cached after a call", pass, pattern)
				if first, seen := compiled[pattern]; seen {
					assert.Same(t, first, re, "pass %d pattern %q namespace %q: cached regexp was replaced", pass, pattern, ns)
				}
				compiled[pattern] = re
			}
		}
	}
}

func TestShouldProcessSecretUsesRegexCache(t *testing.T) {
	resetNamespaceRegexCache(t)

	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(esv1.AddToScheme(scheme))

	pattern := `^test-a$`
	namespace := &corev1.Namespace{Name: "test-a"}
	store := &esv1.ClusterSecretStore{
		Kind: esv1.ClusterSecretStoreKind,
		Spec: esv1.SecretStoreSpec{
			Conditions: []esv1.ClusterSecretStoreCondition{{NamespaceRegexes: []string{pattern}}},
		},
	}
	mgr := &Manager{
		log:    logr.Discard(),
		client: fakeclient.NewClientBuilder().WithScheme(scheme).WithObjects(namespace).Build(),
	}

	require.False(t, namespaceRegexCache.Contains(cache.Key{Name: pattern}))
	got, err := mgr.shouldProcessSecret(store, namespace.Name)
	require.NoError(t, err)
	assert.True(t, got)
	assert.True(t, namespaceRegexCache.Contains(cache.Key{Name: pattern}), "shouldProcessSecret must compile namespaceRegexes through the cache")
}

func TestShouldProcessSecretInvalidRegex(t *testing.T) {
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(esv1.AddToScheme(scheme))

	namespace := &corev1.Namespace{Name: "test-a"}
	store := &esv1.ClusterSecretStore{
		Kind: esv1.ClusterSecretStoreKind,
		Spec: esv1.SecretStoreSpec{
			Conditions: []esv1.ClusterSecretStoreCondition{{NamespaceRegexes: []string{`nope`, `(`}}},
		},
	}
	mgr := &Manager{
		log:    logr.Discard(),
		client: fakeclient.NewClientBuilder().WithScheme(scheme).WithObjects(namespace).Build(),
	}

	_, matchErr := regexp.MatchString(`(`, namespace.Name)
	want := fmt.Sprintf("failed to compile regex %v: %v", `(`, matchErr)
	for range 2 {
		got, err := mgr.shouldProcessSecret(store, namespace.Name)
		require.EqualError(t, err, want)
		assert.False(t, got)
	}
}

func TestNamespaceRegexCacheEvictsOldestPattern(t *testing.T) {
	resetNamespaceRegexCache(t)

	require.NoError(t, SetNamespaceRegexCacheSize(2))
	require.EqualError(t, SetNamespaceRegexCacheSize(0), "invalid --namespace-regex-cache-size 0: unable to create lru: must provide a positive size")
	require.EqualError(t, SetNamespaceRegexCacheSize(-1), "invalid --namespace-regex-cache-size -1: unable to create lru: must provide a positive size")

	first := cache.Key{Name: "^ns-0$"}
	second := cache.Key{Name: "^ns-1$"}
	var last cache.Key
	for i := range 3 {
		last = cache.Key{Name: fmt.Sprintf("^ns-%d$", i)}
		got, err := matchNamespaceRegex(last.Name, fmt.Sprintf("ns-%d", i))
		require.NoError(t, err)
		assert.True(t, got)
	}

	assert.False(t, namespaceRegexCache.Contains(first), "oldest pattern must be evicted once the bound is exceeded")
	assert.True(t, namespaceRegexCache.Contains(second), "only the oldest pattern must be evicted")
	assert.True(t, namespaceRegexCache.Contains(last), "latest pattern must be cached")
}

func TestMatchNamespaceRegexConcurrent(t *testing.T) {
	resetNamespaceRegexCache(t)

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for i := range 2 * namespaceRegexCacheSize {
				pattern := fmt.Sprintf("^ns-%d$", i)
				got, err := matchNamespaceRegex(pattern, fmt.Sprintf("ns-%d", i))
				assert.NoError(t, err)
				assert.True(t, got)
			}
		})
	}
	wg.Wait()
}

type WrapProvider struct {
	newClientFunc func(
		context.Context,
		esv1.GenericStore,
		client.Client,
		string) (esv1.SecretsClient, error)
}

// NewClient constructs a SecretsManager Provider.
func (f *WrapProvider) NewClient(
	ctx context.Context,
	store esv1.GenericStore,
	kube client.Client,
	namespace string) (esv1.SecretsClient, error) {
	return f.newClientFunc(ctx, store, kube, namespace)
}

func (f *WrapProvider) Capabilities(_ esv1.GenericStore) esv1.SecretStoreFineCapabilities {
	return esv1.SecretStoreFineCapabilities{
		esv1.CapabilityGetSecret,
	}
}

// ValidateStore checks if the provided store is valid.
func (f *WrapProvider) ValidateStore(_ esv1.GenericStore) (admission.Warnings, error) {
	return nil, nil
}

type MockFakeClient struct {
	id          string
	closeCalled bool
}

func (c *MockFakeClient) PushSecret(_ context.Context, _ *corev1.Secret, _ esv1.PushSecretData) error {
	return nil
}

func (c *MockFakeClient) DeleteSecret(_ context.Context, _ esv1.PushSecretRemoteRef) error {
	return nil
}

func (c *MockFakeClient) SecretExists(_ context.Context, _ esv1.PushSecretRemoteRef) (bool, error) {
	return false, nil
}

func (c *MockFakeClient) GetSecret(_ context.Context, _ esv1.ExternalSecretDataRemoteRef) ([]byte, error) {
	return nil, nil
}

func (c *MockFakeClient) Validate() (esv1.ValidationResult, error) {
	return esv1.ValidationResultReady, nil
}

// GetSecretMap returns multiple k/v pairs from the provider.
func (c *MockFakeClient) GetSecretMap(_ context.Context, _ esv1.ExternalSecretDataRemoteRef) (map[string][]byte, error) {
	return nil, nil
}

// GetAllSecrets returns multiple k/v pairs from the provider.
func (c *MockFakeClient) GetAllSecrets(_ context.Context, _ esv1.ExternalSecretFind) (map[string][]byte, error) {
	return nil, nil
}

func (c *MockFakeClient) Close(_ context.Context) error {
	c.closeCalled = true
	return nil
}

func TestCoarseCapabilities(t *testing.T) {
	for want, fine := range map[esv1.SecretStoreCoarseCapabilities]esv1.SecretStoreFineCapabilities{
		esv1.SecretStoreReadOnly:  {esv1.CapabilityGetSecretMap, esv1.CapabilitySecretExists, esv1.CapabilityValidate},
		esv1.SecretStoreWriteOnly: {esv1.CapabilityPushSecret, esv1.CapabilityDeleteSecret},
		esv1.SecretStoreReadWrite: {esv1.CapabilityGetAllSecrets, esv1.CapabilityPushSecret},
		"":                        {esv1.CapabilityDeleteSecret, esv1.CapabilityValidate, esv1.CapabilityClose},
	} {
		assert.Equal(t, want, coarseCapabilities(fine), "fine capabilities %v", fine)
	}
}
