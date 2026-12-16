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

package externalsecret

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	ctrlutil "github.com/external-secrets/external-secrets/pkg/controllers/util"
	"github.com/external-secrets/external-secrets/runtime/conditional"
	"github.com/external-secrets/external-secrets/runtime/esutils"
)

const conditionalTestStore = "store"

// conditionalFixture returns an eligible, fully synced ExternalSecret and its valid target Secret.
// The UID is unique per test because conditional state is keyed by it.
func conditionalFixture(t *testing.T) (*esv1.ExternalSecret, *v1.Secret) {
	t.Helper()

	es := &esv1.ExternalSecret{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "es",
			Namespace:   "ns",
			UID:         types.UID(t.Name()),
			Generation:  1,
			Annotations: map[string]string{annotationWebhookETag: "true"},
		},
		Spec: esv1.ExternalSecretSpec{
			Target: esv1.ExternalSecretTarget{CreationPolicy: esv1.CreatePolicyOwner},
			Data: []esv1.ExternalSecretData{
				{SecretKey: "k", RemoteRef: esv1.ExternalSecretDataRemoteRef{Key: "remote"}},
			},
		},
	}
	data := map[string][]byte{"k": []byte("v")}
	secret := &v1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "es",
			Namespace:   "ns",
			UID:         "secret-uid",
			Labels:      map[string]string{esv1.LabelManaged: esv1.LabelManagedValue},
			Annotations: map[string]string{esv1.AnnotationDataHash: esutils.ObjectHash(data)},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: esv1.SchemeGroupVersion.String(),
				Kind:       esv1.ExtSecretKind,
				Name:       es.Name,
				UID:        es.UID,
				Controller: ptr.To(true),
			}},
		},
		Data: data,
	}
	markConditionalSynced(es)
	return es, secret
}

// markConditionalSynced records a successful sync of the ExternalSecret's current version.
func markConditionalSynced(es *esv1.ExternalSecret) {
	es.Status.SyncedResourceVersion = ctrlutil.GetResourceVersion(es.ObjectMeta)
	es.Status.Conditions = []esv1.ExternalSecretStatusCondition{
		{Type: esv1.ExternalSecretReady, Status: v1.ConditionTrue, Reason: esv1.ConditionReasonSecretSynced},
	}
}

// prepareRequest does what a provider does before calling the remote: it asks the state to
// make the request conditional and reports whether it did.
func prepareRequest(t *testing.T, state *conditional.State) bool {
	t.Helper()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://provider.invalid/secret", http.NoBody)
	if err != nil {
		t.Fatalf("building request: %v", err)
	}
	return state.Prepare(req, conditionalTestStore)
}

// syncOnce plays one full sync where the provider returned etag and the secret was written:
// fetch, record the etag, then commit the applied hash like the reconciler does after the write.
func syncOnce(t *testing.T, es *esv1.ExternalSecret, secret *v1.Secret, existing *v1.Secret, etag string) {
	t.Helper()

	_, state := beginConditionalFetch(context.Background(), es, secret.Name, existing)
	if state == nil {
		t.Fatal("eligible ExternalSecret got no conditional state")
	}
	prepareRequest(t, state)
	state.Record(etag)
	state.Commit(appliedConditionalHash(es, secret))
}

func TestConditionalFetchEligible(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(es *esv1.ExternalSecret)
		want   bool
	}{
		{name: "single data entry", mutate: func(*esv1.ExternalSecret) {}, want: true},
		{
			name: "single dataFrom extract",
			mutate: func(es *esv1.ExternalSecret) {
				es.Spec.Data = nil
				es.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{{Extract: &esv1.ExternalSecretDataRemoteRef{Key: "remote"}}}
			},
			want: true,
		},
		{name: "annotation missing", mutate: func(es *esv1.ExternalSecret) { es.Annotations = nil }, want: false},
		{name: "annotation not true", mutate: func(es *esv1.ExternalSecret) { es.Annotations[annotationWebhookETag] = "false" }, want: false},
		{name: "creationPolicy Merge", mutate: func(es *esv1.ExternalSecret) { es.Spec.Target.CreationPolicy = esv1.CreatePolicyMerge }, want: false},
		{name: "creationPolicy Orphan", mutate: func(es *esv1.ExternalSecret) { es.Spec.Target.CreationPolicy = esv1.CreatePolicyOrphan }, want: false},
		{name: "immutable target", mutate: func(es *esv1.ExternalSecret) { es.Spec.Target.Immutable = true }, want: false},
		{name: "template", mutate: func(es *esv1.ExternalSecret) { es.Spec.Target.Template = &esv1.ExternalSecretTemplate{} }, want: false},
		{name: "generic target", mutate: func(es *esv1.ExternalSecret) { es.Spec.Target.Manifest = &esv1.ManifestReference{} }, want: false},
		{
			name: "two data entries",
			mutate: func(es *esv1.ExternalSecret) {
				es.Spec.Data = append(es.Spec.Data, esv1.ExternalSecretData{SecretKey: "k2"})
			},
			want: false,
		},
		{
			name: "data and dataFrom",
			mutate: func(es *esv1.ExternalSecret) {
				es.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{{Extract: &esv1.ExternalSecretDataRemoteRef{Key: "remote"}}}
			},
			want: false,
		},
		{
			name: "two dataFrom entries",
			mutate: func(es *esv1.ExternalSecret) {
				es.Spec.Data = nil
				extract := esv1.ExternalSecretDataFromRemoteRef{Extract: &esv1.ExternalSecretDataRemoteRef{Key: "remote"}}
				es.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{extract, extract}
			},
			want: false,
		},
		{
			name: "dataFrom find",
			mutate: func(es *esv1.ExternalSecret) {
				es.Spec.Data = nil
				es.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{{Find: &esv1.ExternalSecretFind{}}}
			},
			want: false,
		},
		{
			name: "dataFrom generator",
			mutate: func(es *esv1.ExternalSecret) {
				es.Spec.Data = nil
				es.Spec.DataFrom = []esv1.ExternalSecretDataFromRemoteRef{{
					Extract:   &esv1.ExternalSecretDataRemoteRef{Key: "remote"},
					SourceRef: &esv1.StoreGeneratorSourceRef{GeneratorRef: &esv1.GeneratorRef{Kind: "Password", Name: "gen"}},
				}}
			},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			es, secret := conditionalFixture(t)
			tt.mutate(es)

			_, state := beginConditionalFetch(context.Background(), es, secret.Name, secret)

			if got := state != nil; got != tt.want {
				t.Fatalf("conditional state present = %v, want %v", got, tt.want)
			}
			if got := conditionalFetchEligible(es); got != tt.want {
				t.Fatalf("conditionalFetchEligible() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestConditionalFetchNoChange(t *testing.T) {
	es, secret := conditionalFixture(t)

	// first sync: nothing is stored yet, so the request stays unconditional.
	_, first := beginConditionalFetch(context.Background(), es, secret.Name, &v1.Secret{})
	if prepareRequest(t, first) || first.Matched() {
		t.Fatal("first sync must not be conditional")
	}
	first.Record(`"v1"`)
	first.Commit(appliedConditionalHash(es, secret))

	// next refresh: same version, valid target, so the provider is asked conditionally.
	_, second := beginConditionalFetch(context.Background(), es, secret.Name, secret)
	if !prepareRequest(t, second) {
		t.Fatal("unchanged ExternalSecret and Secret must produce a conditional request")
	}
	if second.Matched() {
		t.Fatal("sending a validator is not a match until the provider returns 304")
	}
	second.NotModified()
	if !second.Matched() {
		t.Fatal("304 must confirm the conditional request")
	}

	wrapped := fmt.Errorf("error processing spec.data[0] (key: remote), err: %w", esv1.NotModifiedErr)
	if !isConditionalHit(second, wrapped) {
		t.Fatal("matched state plus not-modified error must be a hit")
	}
	if isConditionalHit(second, errors.New("connection refused")) {
		t.Fatal("other errors must not count as a hit")
	}
	if isConditionalHit(second, nil) {
		t.Fatal("no error must not count as a hit")
	}
}

func TestConditionalFetchNotModifiedWithoutMatchIsAFailure(t *testing.T) {
	es, secret := conditionalFixture(t)

	// nothing committed: the request is unconditional, so a not-modified answer cannot be trusted.
	_, state := beginConditionalFetch(context.Background(), es, secret.Name, secret)
	prepareRequest(t, state)
	state.NotModified()

	if isConditionalHit(state, esv1.NotModifiedErr) {
		t.Fatal("not-modified without a matched conditional request must not be a hit")
	}
	if isConditionalHit(nil, esv1.NotModifiedErr) {
		t.Fatal("not-modified without any conditional state must not be a hit")
	}
}

func TestConditionalFetchSkipsUntrustedTarget(t *testing.T) {
	tests := []struct {
		name string
		// mutate changes the world after a successful sync and returns the Secret the next reconcile sees.
		mutate func(es *esv1.ExternalSecret, secret *v1.Secret) *v1.Secret
	}{
		{
			name:   "missing target",
			mutate: func(*esv1.ExternalSecret, *v1.Secret) *v1.Secret { return &v1.Secret{} },
		},
		{
			name: "drifted data",
			mutate: func(_ *esv1.ExternalSecret, secret *v1.Secret) *v1.Secret {
				secret.Data["k"] = []byte("tampered")
				return secret
			},
		},
		{
			name: "removed data-hash annotation",
			mutate: func(_ *esv1.ExternalSecret, secret *v1.Secret) *v1.Secret {
				delete(secret.Annotations, esv1.AnnotationDataHash)
				return secret
			},
		},
		{
			name: "controlled by another ExternalSecret",
			mutate: func(_ *esv1.ExternalSecret, secret *v1.Secret) *v1.Secret {
				secret.OwnerReferences[0].UID = "someone-else"
				return secret
			},
		},
		{
			name: "spec changed",
			mutate: func(es *esv1.ExternalSecret, secret *v1.Secret) *v1.Secret {
				es.Generation++
				markConditionalSynced(es)
				return secret
			},
		},
		{
			name: "spec changed and not yet synced",
			mutate: func(es *esv1.ExternalSecret, secret *v1.Secret) *v1.Secret {
				es.Generation++
				return secret
			},
		},
		{
			name: "force sync requested",
			mutate: func(es *esv1.ExternalSecret, secret *v1.Secret) *v1.Secret {
				es.Annotations[esv1.AnnotationForceSync] = "now"
				return secret
			},
		},
		{
			name: "last sync failed",
			mutate: func(es *esv1.ExternalSecret, secret *v1.Secret) *v1.Secret {
				es.Status.Conditions[0].Status = v1.ConditionFalse
				return secret
			},
		},
		{
			name: "never synced",
			mutate: func(es *esv1.ExternalSecret, secret *v1.Secret) *v1.Secret {
				es.Status = esv1.ExternalSecretStatus{}
				return secret
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			es, secret := conditionalFixture(t)
			syncOnce(t, es, secret, &v1.Secret{}, `"v1"`)

			// sanity: before the change the same inputs are trusted, so the test can fail.
			_, trusted := beginConditionalFetch(context.Background(), es, secret.Name, secret)
			if !prepareRequest(t, trusted) {
				t.Fatal("fixture must be conditional before the change")
			}

			existing := tt.mutate(es, secret)
			_, state := beginConditionalFetch(context.Background(), es, secret.Name, existing)

			if prepareRequest(t, state) || state.Matched() {
				t.Fatal("request must stay unconditional")
			}
		})
	}
}

func TestConditionalFetchRejectsStaleCommit(t *testing.T) {
	es, secret := conditionalFixture(t)
	syncOnce(t, es, secret, &v1.Secret{}, `"v1"`)

	// the spec changes and the new version syncs, but its etag is never committed
	// (for example the write failed). The stored etag still belongs to the old version.
	es.Generation++
	markConditionalSynced(es)

	_, state := beginConditionalFetch(context.Background(), es, secret.Name, secret)
	if prepareRequest(t, state) {
		t.Fatal("etag committed for an older ExternalSecret version must not be reused")
	}
}

func TestConditionalFetchCommitIsSkippedOnFailure(t *testing.T) {
	es, secret := conditionalFixture(t)

	// the provider returned an etag, but the secret was never written, so nothing is committed.
	_, state := beginConditionalFetch(context.Background(), es, secret.Name, &v1.Secret{})
	prepareRequest(t, state)
	state.Record(`"v1"`)

	_, next := beginConditionalFetch(context.Background(), es, secret.Name, secret)
	if prepareRequest(t, next) {
		t.Fatal("an etag that was never committed must not be reused")
	}
}
