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

package pushsecret

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esapi "github.com/external-secrets/external-secrets/apis/externalsecrets/v1alpha1"
	"github.com/external-secrets/external-secrets/runtime/testing/fake"
)

type groupedPushClient struct {
	*fake.Client
	pushGroup func([]esv1.PushSecretWrite) ([]esv1.PushSecretData, error)
}

func (c groupedPushClient) PushSecretGroup(_ context.Context, writes []esv1.PushSecretWrite) ([]esv1.PushSecretData, error) {
	return c.pushGroup(writes)
}

type groupedPushTestCase struct {
	name          string
	legacyClient  bool
	ifNotExists   bool
	exists        bool
	groupErr      error
	partialSynced int
	mappings      []esapi.PushSecretData
	wantGroups    int
	wantSingle    int
	wantSynced    []esapi.PushSecretData
}

func newPushMapping(key, property, source string) esapi.PushSecretData {
	return esapi.PushSecretData{Match: esapi.PushSecretMatch{
		SecretKey: source,
		RemoteRef: esapi.PushSecretRemoteRef{RemoteKey: key, Property: property},
	}}
}

func TestPushStoreEntriesGroupedPush(t *testing.T) {
	url := newPushMapping("web", "url", "a_b")
	url.ConversionStrategy = esapi.PushSecretConversionReverseUnicode
	username := newPushMapping("web", "username", "a_U005f_b")
	other := newPushMapping("other", "username", "a_U005f_b")
	defaultMappings := []esapi.PushSecretData{url, other, username}
	wholeSecretMappings := []esapi.PushSecretData{url, username, newPushMapping("web", "", "")}
	source := &v1.Secret{Data: map[string][]byte{"a_U005f_b": []byte("test value")}}
	rejected := errors.New("API_RequiredFieldMissing")

	tests := []groupedPushTestCase{
		{name: "group same remote key and isolate another", mappings: defaultMappings, wantGroups: 1, wantSingle: 1, wantSynced: defaultMappings},
		{name: "record no mappings for rejected group", mappings: defaultMappings, groupErr: rejected, wantGroups: 1},
		{name: "retain completed mappings on partial group failure", mappings: defaultMappings, groupErr: rejected, partialSynced: 1, wantGroups: 1, wantSynced: []esapi.PushSecretData{url}},
		{name: "push missing target under IfNotExists", mappings: defaultMappings, ifNotExists: true, wantGroups: 1, wantSingle: 1, wantSynced: defaultMappings},
		{name: "skip existing target under IfNotExists", mappings: defaultMappings, ifNotExists: true, exists: true, wantSingle: 1, wantSynced: defaultMappings},
		{name: "keep legacy provider path", mappings: defaultMappings, legacyClient: true, wantSingle: 3, wantSynced: defaultMappings},
		{name: "preserve whole-secret mapping", mappings: wholeSecretMappings, wantSingle: 3, wantSynced: wholeSecretMappings},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runGroupedPushTestCase(t, tt, source, url, username)
		})
	}
}

func runGroupedPushTestCase(t *testing.T, tt groupedPushTestCase, source *v1.Secret, url, username esapi.PushSecretData) {
	t.Helper()

	singleCalls := 0
	base := fake.New().WithSecretExistsFn(func(_ context.Context, ref esv1.PushSecretRemoteRef) (bool, error) {
		return tt.exists && ref.GetRemoteKey() == "web", nil
	}).WithSetSecretFn(func() error {
		singleCalls++
		return nil
	})

	groupCalls := 0
	var provider esv1.SecretsClient = base
	if !tt.legacyClient {
		provider = groupedPushClient{Client: base, pushGroup: func(writes []esv1.PushSecretWrite) ([]esv1.PushSecretData, error) {
			groupCalls++
			require.Len(t, writes, 2)
			require.Equal(t, url, writes[0].Data)
			require.Equal(t, username, writes[1].Data)
			require.Equal(t, []byte("test value"), writes[0].Value)
			require.Equal(t, []byte("test value"), writes[1].Value)
			return completedWrites(writes, tt.groupErr, tt.partialSynced), tt.groupErr
		}}
	}

	params := pushEntryParams{originalData: source.Data}
	if tt.ifNotExists {
		params.updatePolicy = esapi.PushSecretUpdatePolicyIfNotExists
	}

	synced := make(map[string]esapi.PushSecretData)
	err := (&Reconciler{}).pushStoreEntries(t.Context(), provider, source, params, tt.mappings, nil, synced)
	if tt.groupErr != nil {
		require.ErrorContains(t, err, tt.groupErr.Error())
	} else {
		require.NoError(t, err)
	}
	require.Equal(t, tt.wantGroups, groupCalls)
	require.Equal(t, tt.wantSingle, singleCalls)
	assertSyncedMappings(t, tt.wantSynced, synced)
}

func completedWrites(writes []esv1.PushSecretWrite, groupErr error, partialSynced int) []esv1.PushSecretData {
	count := len(writes)
	if groupErr != nil {
		count = partialSynced
	}
	out := make([]esv1.PushSecretData, 0, count)
	for _, w := range writes[:count] {
		out = append(out, w.Data)
	}
	return out
}

func assertSyncedMappings(t *testing.T, want []esapi.PushSecretData, synced map[string]esapi.PushSecretData) {
	t.Helper()
	require.Len(t, synced, len(want))
	for _, entry := range want {
		require.Equal(t, entry, synced[statusRef(entry)])
	}
}

func TestRemoveUnmanagedStoresWithMixedKinds(t *testing.T) {
	clusterRef := esapi.PushSecretStoreRef{Name: "shared", Kind: esv1.ClusterSecretStoreKind}
	foreignRef := esapi.PushSecretStoreRef{Name: "foreign", Kind: esv1.SecretStoreKind}
	managedRef := esapi.PushSecretStoreRef{Name: "managed", Kind: esv1.SecretStoreKind}
	shared := &esv1.ClusterSecretStore{}
	foreign := &esv1.SecretStore{Spec: esv1.SecretStoreSpec{Controller: "other"}}
	managed := &esv1.SecretStore{Spec: esv1.SecretStoreSpec{Controller: "mine"}}
	stores := map[esapi.PushSecretStoreRef]esv1.GenericStore{
		clusterRef: shared, foreignRef: foreign, managedRef: managed,
	}

	filtered := removeUnmanagedStores(&Reconciler{ControllerClass: "mine"}, stores)
	if len(filtered) != 2 || filtered[clusterRef] != shared || filtered[managedRef] != managed {
		t.Errorf("managed stores = %v, want shared cluster and managed namespaced stores", filtered)
	}
	if _, ok := filtered[foreignRef]; ok {
		t.Error("foreign store was not filtered")
	}
}

func TestSkipDisabledClusterSecretStore(t *testing.T) {
	clusterRef := esapi.PushSecretStoreRef{Name: "shared", Kind: esv1.ClusterSecretStoreKind}
	clusterSelectorRef := esapi.PushSecretStoreRef{Kind: esv1.ClusterSecretStoreKind, LabelSelector: &metav1.LabelSelector{}}
	localRef := esapi.PushSecretStoreRef{Name: "local", Kind: esv1.SecretStoreKind}
	tests := []struct {
		name    string
		refs    []esapi.PushSecretStoreRef
		dataTo  []esapi.PushSecretDataTo
		synced  esapi.SyncedPushSecretsMap
		enabled bool
		skip    bool
	}{
		{name: "cluster store", refs: []esapi.PushSecretStoreRef{clusterRef}, skip: true},
		{name: "mixed stores", refs: []esapi.PushSecretStoreRef{localRef, clusterRef}, skip: true},
		{name: "cluster selector", refs: []esapi.PushSecretStoreRef{clusterSelectorRef}, skip: true},
		{name: "dataTo cluster store", refs: []esapi.PushSecretStoreRef{localRef}, dataTo: []esapi.PushSecretDataTo{{StoreRef: &clusterRef}}, skip: true},
		{name: "dataTo cluster selector",
			refs: []esapi.PushSecretStoreRef{localRef}, dataTo: []esapi.PushSecretDataTo{{StoreRef: &clusterSelectorRef}}, skip: true},
		{name: "dataTo without storeRef", refs: []esapi.PushSecretStoreRef{localRef}, dataTo: []esapi.PushSecretDataTo{{}}, skip: false},
		{name: "previously synced cluster store", refs: []esapi.PushSecretStoreRef{localRef}, synced: esapi.SyncedPushSecretsMap{"ClusterSecretStore/shared": {}}, skip: true},
		{name: "namespaced store", refs: []esapi.PushSecretStoreRef{localRef}, skip: false},
		{name: "previously synced namespaced store", synced: esapi.SyncedPushSecretsMap{"SecretStore/local": {}}, skip: false},
		{name: "enabled cluster store", refs: []esapi.PushSecretStoreRef{clusterRef}, enabled: true, skip: false},
		{name: "enabled dataTo cluster store", dataTo: []esapi.PushSecretDataTo{{StoreRef: &clusterRef}}, enabled: true, skip: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ps := &esapi.PushSecret{Spec: esapi.PushSecretSpec{SecretStoreRefs: tt.refs, DataTo: tt.dataTo}, Status: esapi.PushSecretStatus{SyncedPushSecrets: tt.synced}}
			r := &Reconciler{ClusterSecretStoreEnabled: tt.enabled}
			if got := r.shouldSkipClusterSecretStore(ps); got != tt.skip {
				t.Errorf("shouldSkipClusterSecretStore() = %t, want %t", got, tt.skip)
			}
		})
	}
}
