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

	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	ctrlutil "github.com/external-secrets/external-secrets/pkg/controllers/util"
	"github.com/external-secrets/external-secrets/runtime/conditional"
)

// annotationWebhookETag opts an ExternalSecret into conditional (ETag) fetching.
const annotationWebhookETag = "external-secrets.io/webhook-etag"

// conditionalFetchEligible reports whether the ExternalSecret may use conditional fetching.
// Only the simplest shape qualifies: one remote read (a single data entry or a single
// dataFrom.extract) into a mutable, owned Secret without a template or generator.
func conditionalFetchEligible(es *esv1.ExternalSecret) bool {
	target := es.Spec.Target
	if es.Annotations[annotationWebhookETag] != "true" ||
		target.CreationPolicy != esv1.CreatePolicyOwner ||
		target.Immutable ||
		target.Template != nil ||
		target.Manifest != nil {
		return false
	}

	switch {
	case len(es.Spec.Data) == 1 && len(es.Spec.DataFrom) == 0:
		return true
	case len(es.Spec.Data) == 0 && len(es.Spec.DataFrom) == 1:
		from := es.Spec.DataFrom[0]
		return from.Extract != nil && from.Find == nil &&
			(from.SourceRef == nil || from.SourceRef.GeneratorRef == nil)
	default:
		return false
	}
}

// beginConditionalFetch returns the context to fetch provider data with and the conditional state
// bound to it. The state is nil (and ctx unchanged) when the ExternalSecret is not eligible.
//
// The key identifies the ExternalSecret and its target only, so it survives status updates.
// What the provider's validator is checked against is currentDataHash, see currentConditionalHash.
func beginConditionalFetch(ctx context.Context, es *esv1.ExternalSecret, secretName string, existing *v1.Secret) (context.Context, *conditional.State) {
	if !conditionalFetchEligible(es) {
		return ctx, nil
	}
	return conditional.Begin(ctx, string(es.UID)+"/"+secretName, currentConditionalHash(es, existing))
}

// currentConditionalHash returns the hash of what is currently applied for the ExternalSecret,
// or "" when "not modified" must not be trusted: the spec or metadata (including force-sync) changed
// since the last sync, the last sync did not succeed, or the target is missing, drifted or not ours.
func currentConditionalHash(es *esv1.ExternalSecret, existing *v1.Secret) string {
	ready := esv1.GetExternalSecretCondition(es.Status, esv1.ExternalSecretReady)
	if ready == nil || ready.Status != v1.ConditionTrue ||
		es.Status.SyncedResourceVersion != ctrlutil.GetResourceVersion(es.ObjectMeta) ||
		!metav1.IsControlledBy(existing, es) ||
		!isSecretValid(existing, es) {
		return ""
	}
	return appliedConditionalHash(es, existing)
}

// appliedConditionalHash binds the version of the ExternalSecret that was applied to the data hash of the Secret.
func appliedConditionalHash(es *esv1.ExternalSecret, secret *v1.Secret) string {
	return ctrlutil.GetResourceVersion(es.ObjectMeta) + "/" + secret.Annotations[esv1.AnnotationDataHash]
}

// isConditionalHit reports whether the provider answered "not modified" to a request that was conditional.
// Any other error, or the same error without a conditional request, is a real failure.
func isConditionalHit(state *conditional.State, err error) bool {
	return state.Matched() && errors.Is(err, esv1.NotModifiedErr)
}
