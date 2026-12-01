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
	"testing"

	"k8s.io/apimachinery/pkg/types"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
)

func TestIsCachedBeforeStatusUpdate(t *testing.T) {
	key := types.NamespacedName{Name: "es", Namespace: "ns"}
	cached := func(version string) *esv1.ExternalSecret {
		return &esv1.ExternalSecret{Name: key.Name, Namespace: key.Namespace, ResourceVersion: version}
	}

	r := &Reconciler{}
	if r.isCachedBeforeStatusUpdate(cached("1")) {
		t.Fatal("no status update recorded, want cache treated as current")
	}

	// an update that changed nothing returns the version the cache already holds.
	r.rememberStatusUpdate(key, "2", "2", "2")
	if r.isCachedBeforeStatusUpdate(cached("2")) {
		t.Fatal("status update changed nothing, want cache treated as current")
	}

	r.rememberStatusUpdate(key, "3", "1", "2")
	for _, version := range []string{"1", "2"} {
		if !r.isCachedBeforeStatusUpdate(cached(version)) {
			t.Errorf("cached version %s predates the status update, want stale", version)
		}
	}

	if r.isCachedBeforeStatusUpdate(cached("3")) {
		t.Error("cached version 3 is the status update, want current")
	}
	if _, ok := r.supersededVersions.Load(key); ok {
		t.Error("status update still remembered after the cache caught up")
	}
	if r.isCachedBeforeStatusUpdate(cached("1")) {
		t.Error("status update forgotten, want cache treated as current")
	}
}
