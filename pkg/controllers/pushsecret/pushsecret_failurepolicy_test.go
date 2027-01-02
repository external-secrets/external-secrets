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
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	ctrlfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esapi "github.com/external-secrets/external-secrets/apis/externalsecrets/v1alpha1"
	"github.com/external-secrets/external-secrets/pkg/controllers/secretstore"
	ctrlutil "github.com/external-secrets/external-secrets/pkg/controllers/util"
	"github.com/external-secrets/external-secrets/runtime/util/locks"
)

var errBoomForTest = errors.New("boom-provider")

const (
	failurePolicyStore      = "test-store"
	failurePolicySecretKey  = "key"
	failurePolicySecretVal  = "value"
	failurePolicyOtherKey   = "other-key"
	failurePolicyOtherVal   = "other-value"
	failurePolicyMissingKey = "missing-key"
)

func failurePolicyData(secretKey, remoteKey string) esapi.PushSecretData {
	return esapi.PushSecretData{
		Match: esapi.PushSecretMatch{
			SecretKey: secretKey,
			RemoteRef: esapi.PushSecretRemoteRef{RemoteKey: remoteKey},
		},
	}
}

func failurePolicyFixture(
	t *testing.T,
	policy esapi.PushSecretFailurePolicy,
	data []esapi.PushSecretData,
) (*Reconciler, map[esapi.PushSecretStoreRef]esv1.GenericStore, *secretstore.Manager, esapi.PushSecret, *corev1.Secret) {
	t.Helper()

	scheme := k8sruntime.NewScheme()
	if err := esv1.AddToScheme(scheme); err != nil {
		t.Fatalf("add esv1 to scheme: %v", err)
	}
	if err := esapi.AddToScheme(scheme); err != nil {
		t.Fatalf("add esapi to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("add corev1 to scheme: %v", err)
	}

	store := &esv1.SecretStore{
		Name:      failurePolicyStore,
		Namespace: "test-ns",
		Spec: esv1.SecretStoreSpec{
			Provider: &esv1.SecretStoreProvider{
				Fake: &esv1.FakeProvider{Data: []esv1.FakeProviderData{}},
			},
		},
	}
	cl := ctrlfake.NewClientBuilder().WithScheme(scheme).WithObjects(store).Build()
	mgr := secretstore.NewManager(cl, "", false)
	r := &Reconciler{Client: cl, Log: logr.Discard(), Scheme: scheme}

	ps := esapi.PushSecret{
		Name:      "test-ps",
		Namespace: "test-ns",
		Spec: esapi.PushSecretSpec{
			FailurePolicy: policy,
			SecretStoreRefs: []esapi.PushSecretStoreRef{
				{Name: failurePolicyStore, Kind: "SecretStore"},
			},
			Data: data,
		},
	}
	secret := &corev1.Secret{
		Name:      "test-secret",
		Namespace: "test-ns",
		Data: map[string][]byte{
			failurePolicySecretKey: []byte(failurePolicySecretVal),
			failurePolicyOtherKey:  []byte(failurePolicyOtherVal),
		},
	}
	stores := map[esapi.PushSecretStoreRef]esv1.GenericStore{
		{Name: failurePolicyStore, Kind: "SecretStore"}: store,
	}
	return r, stores, mgr, ps, secret
}

const (
	failurePolicyStoreKey    = "SecretStore/test-store"
	failurePolicyGoodPath    = "path/to/key"
	failurePolicyOtherPath   = "path/to/other-key"
	failurePolicyMissingPath = "path/to/missing"
)

func TestPushSecretFailurePolicyFailContinueAttemptsRemainingEntries(t *testing.T) {
	fakeProvider.Reset()
	r, stores, mgr, ps, secret := failurePolicyFixture(t, esapi.PushSecretFailurePolicyFailContinue, []esapi.PushSecretData{
		failurePolicyData(failurePolicyMissingKey, failurePolicyMissingPath),
		failurePolicyData(failurePolicySecretKey, failurePolicyGoodPath),
		failurePolicyData(failurePolicyOtherKey, failurePolicyOtherPath),
	})

	out, err := r.PushSecretToProviders(context.Background(), stores, ps, secret, mgr)
	if err == nil {
		t.Fatal("expected aggregated error for the failed entry")
	}
	if !strings.Contains(err.Error(), failurePolicyMissingPath) {
		t.Errorf("aggregated error should reference the failed entry, got: %v", err)
	}

	synced := out[failurePolicyStoreKey]
	if _, ok := synced[failurePolicyGoodPath]; !ok {
		t.Errorf("expected %q in synced entries, got %v", failurePolicyGoodPath, synced)
	}
	if _, ok := synced[failurePolicyOtherPath]; !ok {
		t.Errorf("expected %q in synced entries, got %v", failurePolicyOtherPath, synced)
	}
	if _, ok := synced[failurePolicyMissingPath]; ok {
		t.Errorf("failed entry %q must not be recorded as synced", failurePolicyMissingPath)
	}

	pushed := fakeProvider.GetPushSecretData()
	if _, ok := pushed[failurePolicyGoodPath]; !ok {
		t.Errorf("expected later entry %q to be attempted, provider data: %v", failurePolicyGoodPath, pushed)
	}
	if _, ok := pushed[failurePolicyOtherPath]; !ok {
		t.Errorf("expected later entry %q to be attempted, provider data: %v", failurePolicyOtherPath, pushed)
	}

	msgs := pushErrorMessages(err)
	if len(msgs) != 1 {
		t.Fatalf("expected one vetted message for the failed entry, got %v", msgs)
	}
	if !strings.Contains(msgs[0], failurePolicyMissingPath) || !strings.Contains(msgs[0], failurePolicyMissingKey) {
		t.Errorf("vetted message should include failed entry references, got: %q", msgs[0])
	}
	for _, msg := range msgs {
		if strings.Contains(msg, failurePolicySecretVal) || strings.Contains(msg, failurePolicyOtherVal) {
			t.Errorf("vetted message must not contain secret values, got: %q", msg)
		}
	}
}

func TestPushSecretFailurePolicyFailContinueAggregatesMultipleFailures(t *testing.T) {
	fakeProvider.Reset()
	r, stores, mgr, ps, secret := failurePolicyFixture(t, esapi.PushSecretFailurePolicyFailContinue, []esapi.PushSecretData{
		failurePolicyData(failurePolicyMissingKey, failurePolicyMissingPath),
		failurePolicyData(failurePolicySecretKey, failurePolicyGoodPath),
		failurePolicyData("also-missing", "path/to/also-missing"),
		failurePolicyData(failurePolicyOtherKey, failurePolicyOtherPath),
	})

	out, err := r.PushSecretToProviders(context.Background(), stores, ps, secret, mgr)
	if err == nil {
		t.Fatal("expected aggregated error for the failed entries")
	}

	msgs := pushErrorMessages(err)
	if len(msgs) != 2 {
		t.Fatalf("expected two vetted messages, got %v", msgs)
	}
	if !strings.Contains(msgs[0], failurePolicyMissingPath) || !strings.Contains(msgs[1], "path/to/also-missing") {
		t.Errorf("vetted messages should include every failed entry reference, got %v", msgs)
	}

	synced := out[failurePolicyStoreKey]
	if len(synced) != 2 {
		t.Errorf("expected only the two successful entries to be synced, got %v", synced)
	}
	if len(fakeProvider.GetPushSecretData()) != 2 {
		t.Errorf("expected both successful entries to reach the provider, got %v", fakeProvider.GetPushSecretData())
	}
}

func TestPushSecretFailurePolicyFailContinueProviderError(t *testing.T) {
	fakeProvider.Reset()
	var attempts atomic.Int32
	fakeProvider.WithSetSecretFn(func() error {
		if attempts.Add(1) == 1 {
			return errBoomForTest
		}
		return nil
	})
	defer fakeProvider.Reset()

	r, stores, mgr, ps, secret := failurePolicyFixture(t, esapi.PushSecretFailurePolicyFailContinue, []esapi.PushSecretData{
		failurePolicyData(failurePolicySecretKey, failurePolicyGoodPath),
		failurePolicyData(failurePolicyOtherKey, failurePolicyOtherPath),
	})

	out, err := r.PushSecretToProviders(context.Background(), stores, ps, secret, mgr)
	if err == nil {
		t.Fatal("expected aggregated error for the failed entry")
	}
	if attempts.Load() != 2 {
		t.Errorf("expected both entries to be attempted, got %d attempts", attempts.Load())
	}
	synced := out[failurePolicyStoreKey]
	if _, ok := synced[failurePolicyGoodPath]; ok {
		t.Errorf("failed entry %q must not be recorded as synced", failurePolicyGoodPath)
	}
	if _, ok := synced[failurePolicyOtherPath]; !ok {
		t.Errorf("expected %q to be synced after an earlier failure, got %v", failurePolicyOtherPath, synced)
	}

	msgs := pushErrorMessages(err)
	if len(msgs) != 1 || !strings.Contains(msgs[0], failurePolicyGoodPath) {
		t.Fatalf("expected one vetted message referencing the failed entry, got %v", msgs)
	}
	if strings.Contains(msgs[0], errBoomForTest.Error()) {
		t.Errorf("vetted message must not publish the raw provider error, got: %q", msgs[0])
	}
	if !strings.Contains(msgs[0], errFailedSetSecret) {
		t.Errorf("vetted message should fall back to generic detail, got: %q", msgs[0])
	}
}

func TestPushSecretFailurePolicyFailFastStopsAtFirstFailure(t *testing.T) {
	for _, policy := range []esapi.PushSecretFailurePolicy{
		esapi.PushSecretFailurePolicyFailFast,
		"",
	} {
		t.Run("policy="+string(policy), func(t *testing.T) {
			fakeProvider.Reset()
			r, stores, mgr, ps, secret := failurePolicyFixture(t, policy, []esapi.PushSecretData{
				failurePolicyData(failurePolicyMissingKey, failurePolicyMissingPath),
				failurePolicyData(failurePolicySecretKey, failurePolicyGoodPath),
				failurePolicyData(failurePolicyOtherKey, failurePolicyOtherPath),
			})

			out, err := r.PushSecretToProviders(context.Background(), stores, ps, secret, mgr)
			if err == nil {
				t.Fatal("expected error for the failed entry")
			}
			if len(out[failurePolicyStoreKey]) != 0 {
				t.Errorf("expected no synced entries under FailFast, got %v", out[failurePolicyStoreKey])
			}
			if len(fakeProvider.GetPushSecretData()) != 0 {
				t.Errorf("expected later entries not to be attempted under FailFast, provider data: %v", fakeProvider.GetPushSecretData())
			}
		})
	}
}

func TestPushSecretFailurePolicyStoreLevelFailureNamesStore(t *testing.T) {
	fakeProvider.Reset()
	r, stores, mgr, ps, secret := failurePolicyFixture(t, esapi.PushSecretFailurePolicyFailContinue, []esapi.PushSecretData{
		failurePolicyData(failurePolicySecretKey, failurePolicyGoodPath),
	})
	missingRef := esapi.PushSecretStoreRef{Name: "missing-store", Kind: "SecretStore"}
	stores[missingRef] = &esv1.SecretStore{Name: "missing-store", Namespace: "test-ns"}

	_, err := r.PushSecretToProviders(context.Background(), stores, ps, secret, mgr)
	if err == nil {
		t.Fatal("expected error for the missing store")
	}
	msgs := pushErrorMessages(err)
	var found bool
	for _, msg := range msgs {
		if strings.Contains(msg, "missing-store") {
			found = true
		}
		if strings.Contains(msg, errBoomForTest.Error()) {
			t.Errorf("vetted message must not publish raw provider errors, got: %q", msg)
		}
	}
	if !found {
		t.Errorf("vetted messages should identify the failed store, got %v", msgs)
	}
}

func TestPushSecretFailurePolicyConflictContinues(t *testing.T) {
	fakeProvider.Reset()
	var calls atomic.Int32
	fakeProvider.WithSetSecretFn(func() error {
		if calls.Add(1) == 1 {
			return locks.ErrConflict
		}
		return nil
	})
	defer fakeProvider.Reset()

	r, stores, mgr, ps, secret := failurePolicyFixture(t, esapi.PushSecretFailurePolicyFailContinue, []esapi.PushSecretData{
		failurePolicyData(failurePolicySecretKey, failurePolicyGoodPath),
		failurePolicyData(failurePolicyOtherKey, failurePolicyOtherPath),
		failurePolicyData(failurePolicySecretKey, "path/to/third"),
	})

	_, err := r.PushSecretToProviders(context.Background(), stores, ps, secret, mgr)
	if !errors.Is(err, locks.ErrConflict) {
		t.Fatalf("expected aggregated conflict error, got %v", err)
	}
	if calls.Load() != 3 {
		t.Errorf("expected all 3 entries to be attempted after a conflict, got %d", calls.Load())
	}
	if msgs := strings.Join(pushErrorMessages(err), "; "); !strings.Contains(msgs, failurePolicyGoodPath) {
		t.Errorf("conflict should retain the vetted entry reference, got %q", msgs)
	}
	pushed := fakeProvider.GetPushSecretData()
	for _, key := range []string{failurePolicyGoodPath, failurePolicyOtherPath, "path/to/third"} {
		if _, ok := pushed[key]; !ok {
			t.Errorf("expected later entry %q to be attempted after a conflict, got %v", key, pushed)
		}
	}
}

func TestPushSecretFailurePolicyCleanupKeepsFailedAndDeletesRemoved(t *testing.T) {
	fakeProvider.Reset()
	var deletes atomic.Int32
	fakeProvider.WithDeleteSecretFn(func() error {
		deletes.Add(1)
		return nil
	})
	defer fakeProvider.Reset()

	r, _, mgr, ps, _ := failurePolicyFixture(t, esapi.PushSecretFailurePolicyFailContinue, nil)
	ps.Spec.DeletionPolicy = esapi.PushSecretDeletionPolicyDelete
	ps.Status.SyncedPushSecrets = esapi.SyncedPushSecretsMap{
		failurePolicyStoreKey: {
			"path/to/removed":        failurePolicyData(failurePolicySecretKey, "path/to/removed"),
			failurePolicyMissingPath: failurePolicyData(failurePolicyMissingKey, failurePolicyMissingPath),
		},
	}
	desired := esapi.SyncedPushSecretsMap{
		failurePolicyStoreKey: {
			failurePolicyGoodPath:    failurePolicyData(failurePolicySecretKey, failurePolicyGoodPath),
			failurePolicyMissingPath: failurePolicyData(failurePolicyMissingKey, failurePolicyMissingPath),
		},
	}

	out, err := r.DeleteSecretFromProviders(context.Background(), &ps, desired, mgr)
	if err != nil {
		t.Fatalf("unexpected cleanup error: %v", err)
	}
	if deletes.Load() != 1 {
		t.Errorf("expected only the removed entry to be deleted, got %d deletions", deletes.Load())
	}
	if _, ok := out[failurePolicyStoreKey][failurePolicyMissingPath]; !ok {
		t.Errorf("failed entry must be kept in synced state, got %v", out[failurePolicyStoreKey])
	}
	if _, ok := out[failurePolicyStoreKey]["path/to/removed"]; ok {
		t.Errorf("removed entry must not remain in synced state, got %v", out[failurePolicyStoreKey])
	}
}

func TestPushSecretFailurePolicyFinishReconcilePersistsCleanupState(t *testing.T) {
	fakeProvider.Reset()
	var deletes atomic.Int32
	fakeProvider.WithDeleteSecretFn(func() error {
		deletes.Add(1)
		return nil
	})
	defer fakeProvider.Reset()

	r, _, mgr, ps, _ := failurePolicyFixture(t, esapi.PushSecretFailurePolicyFailContinue, nil)
	r.recorder = record.NewFakeRecorder(10)
	ps.Spec.DeletionPolicy = esapi.PushSecretDeletionPolicyDelete
	ps.Status.SyncedPushSecrets = esapi.SyncedPushSecretsMap{
		failurePolicyStoreKey: {
			"path/to/removed":  failurePolicyData(failurePolicySecretKey, "path/to/removed"),
			"path/to/previous": failurePolicyData(failurePolicySecretKey, "path/to/previous"),
		},
	}
	synced := esapi.SyncedPushSecretsMap{
		failurePolicyStoreKey: {
			failurePolicyGoodPath: failurePolicyData(failurePolicySecretKey, failurePolicyGoodPath),
		},
	}
	attempted := esapi.SyncedPushSecretsMap{
		failurePolicyStoreKey: {
			failurePolicyGoodPath:    failurePolicyData(failurePolicySecretKey, failurePolicyGoodPath),
			failurePolicyMissingPath: failurePolicyData(failurePolicyMissingKey, failurePolicyMissingPath),
			"path/to/previous":       failurePolicyData(failurePolicySecretKey, "path/to/previous"),
		},
	}
	tracker := newPushFailureTracker(esapi.PushSecretFailurePolicyFailContinue)
	tracker.handleError(errBoomForTest,
		ctrlutil.Safe(errors.New(`remoteKey "path/to/missing" store "test-store": set secret failed`)),
		logr.Discard(), "failed to push entry")

	if _, err := r.finishReconcile(context.Background(), &ps, mgr, time.Now(), time.Minute, synced, attempted, tracker); err == nil {
		t.Fatal("expected aggregated error to be returned")
	}
	if deletes.Load() != 1 {
		t.Errorf("expected only the removed entry to be deleted, got %d", deletes.Load())
	}
	status := ps.Status.SyncedPushSecrets[failurePolicyStoreKey]
	if _, ok := status[failurePolicyGoodPath]; !ok {
		t.Errorf("successful entry must be persisted, got %v", status)
	}
	if _, ok := status["path/to/previous"]; !ok {
		t.Errorf("previous surviving entry must be persisted, got %v", status)
	}
	if _, ok := status["path/to/removed"]; ok {
		t.Errorf("deleted entry must be removed from status, got %v", status)
	}
	if _, ok := status[failurePolicyMissingPath]; ok {
		t.Errorf("attempted-only failed entry must not be stored, got %v", status)
	}
}

func TestPushSecretFailurePolicyCleanupKeepsSuppressedPreviousRefWhenReplacementFails(t *testing.T) {
	fakeProvider.Reset()
	var deletes atomic.Int32
	fakeProvider.WithDeleteSecretFn(func() error {
		deletes.Add(1)
		return nil
	})
	defer fakeProvider.Reset()

	r, _, mgr, ps, _ := failurePolicyFixture(t, esapi.PushSecretFailurePolicyFailContinue, nil)
	ps.Spec.DeletionPolicy = esapi.PushSecretDeletionPolicyDelete
	oldRef := failurePolicyData(failurePolicySecretKey, failurePolicyGoodPath)
	oldRef.Match.RemoteRef.Property = "old"
	ps.Status.SyncedPushSecrets = esapi.SyncedPushSecretsMap{
		failurePolicyStoreKey: {
			"path/to/old-property": oldRef,
			"path/to/removed":      failurePolicyData(failurePolicySecretKey, "path/to/removed"),
		},
	}
	desired := esapi.SyncedPushSecretsMap{
		failurePolicyStoreKey: {
			failurePolicyGoodPath: failurePolicyData(failurePolicySecretKey, failurePolicyGoodPath),
		},
	}

	// The whole-secret replacement was attempted but did not succeed, so
	// nothing was synced this pass.
	out, err := r.deleteSecretFromProviders(context.Background(), &ps, desired, esapi.SyncedPushSecretsMap{}, mgr)
	if err != nil {
		t.Fatalf("unexpected cleanup error: %v", err)
	}
	if deletes.Load() != 1 {
		t.Errorf("expected only the obsolete entry to be deleted, got %d deletions", deletes.Load())
	}
	if _, ok := out[failurePolicyStoreKey]["path/to/old-property"]; !ok {
		t.Errorf("suppressed previous reference must be kept in synced state, got %v", out[failurePolicyStoreKey])
	}

	status := syncedAfterCleanup(esapi.SyncedPushSecretsMap{}, ps.Status.SyncedPushSecrets, out)
	if _, ok := status[failurePolicyStoreKey]["path/to/old-property"]; !ok {
		t.Errorf("suppressed previous reference must be kept in status, got %v", status[failurePolicyStoreKey])
	}
	if _, ok := status[failurePolicyStoreKey][failurePolicyGoodPath]; ok {
		t.Errorf("attempted-only replacement must not be stored, got %v", status[failurePolicyStoreKey])
	}
	if _, ok := status[failurePolicyStoreKey]["path/to/removed"]; ok {
		t.Errorf("deleted entry must not remain in status, got %v", status[failurePolicyStoreKey])
	}
}

func TestPushSecretFailurePolicyCleanupDropsSuppressedPreviousRefAfterSuccessfulReplacement(t *testing.T) {
	fakeProvider.Reset()
	var deletes atomic.Int32
	fakeProvider.WithDeleteSecretFn(func() error {
		deletes.Add(1)
		return nil
	})
	defer fakeProvider.Reset()

	r, _, mgr, ps, _ := failurePolicyFixture(t, esapi.PushSecretFailurePolicyFailContinue, nil)
	ps.Spec.DeletionPolicy = esapi.PushSecretDeletionPolicyDelete
	oldRef := failurePolicyData(failurePolicySecretKey, failurePolicyGoodPath)
	oldRef.Match.RemoteRef.Property = "old"
	ps.Status.SyncedPushSecrets = esapi.SyncedPushSecretsMap{
		failurePolicyStoreKey: {
			"path/to/old-property": oldRef,
			"path/to/removed":      failurePolicyData(failurePolicySecretKey, "path/to/removed"),
		},
	}
	synced := esapi.SyncedPushSecretsMap{
		failurePolicyStoreKey: {
			failurePolicyGoodPath: failurePolicyData(failurePolicySecretKey, failurePolicyGoodPath),
		},
	}

	out, err := r.deleteSecretFromProviders(context.Background(), &ps, synced, synced, mgr)
	if err != nil {
		t.Fatalf("unexpected cleanup error: %v", err)
	}
	if deletes.Load() != 1 {
		t.Errorf("expected only the obsolete entry to be deleted, got %d deletions", deletes.Load())
	}
	if _, ok := out[failurePolicyStoreKey]["path/to/old-property"]; ok {
		t.Errorf("replaced previous reference must be dropped from synced state, got %v", out[failurePolicyStoreKey])
	}

	status := syncedAfterCleanup(synced, ps.Status.SyncedPushSecrets, out)
	if len(status[failurePolicyStoreKey]) != 1 {
		t.Fatalf("status must track only the replacement entry, got %v", status[failurePolicyStoreKey])
	}
	if _, ok := status[failurePolicyStoreKey][failurePolicyGoodPath]; !ok {
		t.Errorf("replacement entry must be kept in status, got %v", status[failurePolicyStoreKey])
	}
}

func TestPushSecretFailurePolicySyncedAfterCleanupRemovesEmptyStore(t *testing.T) {
	oldStatus := esapi.SyncedPushSecretsMap{
		"SecretStore/removed-store": {
			"path/to/entry": failurePolicyData(failurePolicySecretKey, "path/to/entry"),
		},
	}
	cleaned := esapi.SyncedPushSecretsMap{}

	status := syncedAfterCleanup(esapi.SyncedPushSecretsMap{}, oldStatus, cleaned)
	if _, ok := status["SecretStore/removed-store"]; ok {
		t.Errorf("cleaned-up store must not remain in status, got %v", status)
	}
}

func TestPushSecretFailurePolicyFinishReconcileCurrentPushOverridesStatus(t *testing.T) {
	fakeProvider.Reset()
	defer fakeProvider.Reset()

	r, _, mgr, ps, _ := failurePolicyFixture(t, esapi.PushSecretFailurePolicyFailContinue, nil)
	r.recorder = record.NewFakeRecorder(10)
	ps.Status.SyncedPushSecrets = esapi.SyncedPushSecretsMap{
		failurePolicyStoreKey: {
			failurePolicyGoodPath: failurePolicyData(failurePolicyOtherKey, failurePolicyGoodPath),
		},
	}
	synced := esapi.SyncedPushSecretsMap{
		failurePolicyStoreKey: {
			failurePolicyGoodPath: failurePolicyData(failurePolicySecretKey, failurePolicyGoodPath),
		},
	}
	tracker := newPushFailureTracker(esapi.PushSecretFailurePolicyFailContinue)

	if _, err := r.finishReconcile(context.Background(), &ps, mgr, time.Now(), time.Minute, synced, synced, tracker); err != nil {
		t.Fatalf("unexpected reconcile error: %v", err)
	}
	got := ps.Status.SyncedPushSecrets[failurePolicyStoreKey][failurePolicyGoodPath]
	if got.Match.SecretKey != failurePolicySecretKey {
		t.Errorf("current successful push must override previous status, got %q", got.Match.SecretKey)
	}
}

func TestPushSecretFailurePolicyFinishReconcileNoneDropsObsoleteStatus(t *testing.T) {
	fakeProvider.Reset()
	defer fakeProvider.Reset()

	r, _, mgr, ps, _ := failurePolicyFixture(t, esapi.PushSecretFailurePolicyFailContinue, nil)
	r.recorder = record.NewFakeRecorder(10)
	ps.Spec.DeletionPolicy = esapi.PushSecretDeletionPolicyNone
	ps.Status.SyncedPushSecrets = esapi.SyncedPushSecretsMap{
		failurePolicyStoreKey: {
			failurePolicyGoodPath: failurePolicyData(failurePolicySecretKey, failurePolicyGoodPath),
			"path/to/obsolete":    failurePolicyData(failurePolicySecretKey, "path/to/obsolete"),
		},
		"SecretStore/removed-store": {
			"path/to/old": failurePolicyData(failurePolicySecretKey, "path/to/old"),
		},
	}
	synced := esapi.SyncedPushSecretsMap{
		failurePolicyStoreKey: {
			failurePolicyGoodPath: failurePolicyData(failurePolicySecretKey, failurePolicyGoodPath),
		},
	}
	tracker := newPushFailureTracker(esapi.PushSecretFailurePolicyFailContinue)

	if _, err := r.finishReconcile(context.Background(), &ps, mgr, time.Now(), time.Minute, synced, synced, tracker); err != nil {
		t.Fatalf("unexpected reconcile error: %v", err)
	}
	if len(ps.Status.SyncedPushSecrets) != 1 {
		t.Fatalf("obsolete stores must be dropped after successful None reconciliation, got %v", ps.Status.SyncedPushSecrets)
	}
	if len(ps.Status.SyncedPushSecrets[failurePolicyStoreKey]) != 1 {
		t.Errorf("obsolete entries must be dropped after successful None reconciliation, got %v", ps.Status.SyncedPushSecrets[failurePolicyStoreKey])
	}
}

func TestPushSecretFailurePolicyFinishReconcileMergedCleanupAcrossSourceSecrets(t *testing.T) {
	fakeProvider.Reset()
	var deletes atomic.Int32
	fakeProvider.WithDeleteSecretFn(func() error {
		deletes.Add(1)
		return nil
	})
	defer fakeProvider.Reset()

	r, _, mgr, ps, _ := failurePolicyFixture(t, esapi.PushSecretFailurePolicyFailContinue, nil)
	r.recorder = record.NewFakeRecorder(10)
	ps.Spec.DeletionPolicy = esapi.PushSecretDeletionPolicyDelete
	ps.Status.SyncedPushSecrets = esapi.SyncedPushSecretsMap{
		failurePolicyStoreKey: {
			"path/to/from-first":  failurePolicyData(failurePolicySecretKey, "path/to/from-first"),
			"path/to/from-second": failurePolicyData(failurePolicyOtherKey, "path/to/from-second"),
			"path/to/removed":     failurePolicyData(failurePolicySecretKey, "path/to/removed"),
		},
	}
	// Mirror the reconcile loop: per-source-secret results merged into one map.
	synced := mergeSecretState(
		esapi.SyncedPushSecretsMap{failurePolicyStoreKey: {
			"path/to/from-first": failurePolicyData(failurePolicySecretKey, "path/to/from-first"),
		}},
		esapi.SyncedPushSecretsMap{failurePolicyStoreKey: {
			"path/to/from-second": failurePolicyData(failurePolicyOtherKey, "path/to/from-second"),
		}},
	)
	tracker := newPushFailureTracker(esapi.PushSecretFailurePolicyFailContinue)

	if _, err := r.finishReconcile(context.Background(), &ps, mgr, time.Now(), time.Minute, synced, synced, tracker); err != nil {
		t.Fatalf("unexpected reconcile error: %v", err)
	}
	if deletes.Load() != 1 {
		t.Errorf("expected only the removed entry to be deleted, got %d deletions", deletes.Load())
	}
	status := ps.Status.SyncedPushSecrets[failurePolicyStoreKey]
	if _, ok := status["path/to/from-first"]; !ok {
		t.Errorf("entry from the first source secret must be retained, got %v", status)
	}
	if _, ok := status["path/to/from-second"]; !ok {
		t.Errorf("entry from the second source secret must be retained, got %v", status)
	}
	if _, ok := status["path/to/removed"]; ok {
		t.Errorf("removed entry must not remain in status, got %v", status)
	}
}

func TestPushSecretFailurePolicyFinishReconcileCleanupFailureKeepsPushFailures(t *testing.T) {
	fakeProvider.Reset()
	fakeProvider.WithDeleteSecretFn(func() error {
		return errBoomForTest
	})
	defer fakeProvider.Reset()

	r, _, mgr, ps, _ := failurePolicyFixture(t, esapi.PushSecretFailurePolicyFailContinue, nil)
	r.recorder = record.NewFakeRecorder(10)
	ps.Spec.DeletionPolicy = esapi.PushSecretDeletionPolicyDelete
	ps.Status.SyncedPushSecrets = esapi.SyncedPushSecretsMap{
		failurePolicyStoreKey: {
			"path/to/removed": failurePolicyData(failurePolicySecretKey, "path/to/removed"),
		},
	}
	synced := esapi.SyncedPushSecretsMap{
		failurePolicyStoreKey: {
			failurePolicyGoodPath: failurePolicyData(failurePolicySecretKey, failurePolicyGoodPath),
		},
	}
	tracker := newPushFailureTracker(esapi.PushSecretFailurePolicyFailContinue)
	tracker.handleError(errBoomForTest,
		ctrlutil.Safe(errors.New(`remoteKey "path/to/missing" store "test-store": set secret failed`)),
		logr.Discard(), "failed to push entry")

	if _, err := r.finishReconcile(context.Background(), &ps, mgr, time.Now(), time.Minute, synced, synced, tracker); err == nil {
		t.Fatal("expected cleanup error to be returned")
	}
	cond := GetPushSecretCondition(ps.Status.Conditions, esapi.PushSecretReady)
	if cond == nil {
		t.Fatal("expected a Ready condition")
	}
	if !strings.Contains(cond.Message, `remoteKey "path/to/missing"`) {
		t.Errorf("condition must keep the collected push failure, got %q", cond.Message)
	}
	if !strings.Contains(cond.Message, "failed to delete secrets from provider") {
		t.Errorf("condition must mention the cleanup failure, got %q", cond.Message)
	}
	if _, ok := ps.Status.SyncedPushSecrets[failurePolicyStoreKey][failurePolicyGoodPath]; !ok {
		t.Errorf("successful entry must be persisted, got %v", ps.Status.SyncedPushSecrets[failurePolicyStoreKey])
	}
}
