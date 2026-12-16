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

package clusterexternalsecret

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/go-logr/logr"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

// legacyNamespaceFinalizerPrefix matches the finalizer that releases before 3.0 set on every namespace
// selected by a ClusterExternalSecret: "externalsecrets.external-secrets.io/ces-<name>".
const legacyNamespaceFinalizerPrefix = "externalsecrets.external-secrets.io/ces-"

// LegacyNamespaceFinalizerReconciler removes the finalizers that releases before 3.0 set on namespaces.
// It does not need a ClusterExternalSecret to exist, so it also removes what a deleted one left behind.
// To be removed in 4.0, with the patch right on namespaces.
type LegacyNamespaceFinalizerReconciler struct {
	client.Client
	Log logr.Logger
}

func isLegacyNamespaceFinalizer(finalizer string) bool {
	return strings.HasPrefix(finalizer, legacyNamespaceFinalizerPrefix)
}

// Reconcile removes the legacy finalizers from one namespace.
func (r *LegacyNamespaceFinalizerReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var namespace v1.Namespace
	if err := r.Get(ctx, req.NamespacedName, &namespace); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	var removed []string
	for _, finalizer := range namespace.Finalizers {
		if isLegacyNamespaceFinalizer(finalizer) {
			removed = append(removed, finalizer)
		}
	}
	if len(removed) == 0 {
		return ctrl.Result{}, nil
	}

	// The patch names the finalizers to delete, so it does not undo what others change on the namespace meanwhile.
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"$deleteFromPrimitiveList/finalizers": removed}})
	if err != nil {
		return ctrl.Result{}, err
	}
	if err := r.Patch(ctx, &namespace, client.RawPatch(types.StrategicMergePatchType, patch)); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	r.Log.Info("removed legacy finalizers", "namespace", namespace.Name, "finalizers", removed)

	return ctrl.Result{}, nil
}

// SetupWithManager sets up the controller with the Manager.
// The predicate keeps every namespace that carries no legacy finalizer out of the queue.
func (r *LegacyNamespaceFinalizerReconciler) SetupWithManager(mgr ctrl.Manager, opts controller.Options) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("legacynamespacefinalizer").
		WithOptions(opts).
		For(&v1.Namespace{}, builder.WithPredicates(predicate.NewPredicateFuncs(func(obj client.Object) bool {
			return slices.ContainsFunc(obj.GetFinalizers(), isLegacyNamespaceFinalizer)
		}))).
		Complete(r)
}
