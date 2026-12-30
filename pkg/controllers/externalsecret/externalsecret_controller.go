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

// Package externalsecret implements the controller for managing ExternalSecret resources
package externalsecret

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus"
	robfigcron "github.com/robfig/cron/v3"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	// Metrics.
	"github.com/external-secrets/external-secrets/pkg/controllers/externalsecret/esmetrics"
	ctrlmetrics "github.com/external-secrets/external-secrets/pkg/controllers/metrics"
	ctrlutil "github.com/external-secrets/external-secrets/pkg/controllers/util"
	"github.com/external-secrets/external-secrets/runtime/esutils"
	"github.com/external-secrets/external-secrets/runtime/esutils/resolvers"

	// Loading registered generators.
	_ "github.com/external-secrets/external-secrets/pkg/register"
)

const (

	// ExternalSecretFinalizer is the finalizer for ExternalSecret resources.
	ExternalSecretFinalizer = "externalsecrets.external-secrets.io/externalsecret-cleanup"

	// condition messages for "SecretSynced" reason.
	msgSynced       = "secret synced"
	msgSyncedRetain = "secret retained due to DeletionPolicy=Retain"

	// condition messages for "SecretDeleted" reason.
	msgDeleted = "secret deleted due to DeletionPolicy=Delete"

	// condition messages for "SecretMissing" reason.
	msgMissing = "secret will not be created due to CreationPolicy=Merge"

	// condition messages for "SecretSyncedError" reason.
	msgErrorGetSecretData   = "could not get secret data from provider"
	msgErrorDeleteSecret    = "could not delete secret"
	msgErrorDeleteOrphaned  = "could not delete orphaned secrets"
	msgErrorUpdateSecret    = "could not update secret"
	msgErrorUpdateImmutable = "could not update secret, target is immutable"
	msgErrorBecomeOwner     = "failed to take ownership of target secret"
	msgErrorIsOwned         = "target is owned by another ExternalSecret"

	// log messages.
	logErrorGetES                = "unable to get ExternalSecret"
	logErrorUpdateESStatus       = "unable to update ExternalSecret status"
	logErrorGetSecret            = "unable to get Secret"
	logErrorPatchSecret          = "unable to patch Secret"
	logErrorSecretCacheNotSynced = "controller caches for Secret are not in sync"
	logErrorUnmanagedStore       = "unable to determine if store is managed"

	// log messages for mutating / destructive secret operations, emitted at
	// V(1) so they are opt-in. They only ever carry key names, never values.
	logSecretDeleted         = "deleted secret"
	logManagedSecretDeleted  = "deleted managed secret"
	logSecretDeletedOrphaned = "deleted orphaned secret"
	logSecretDataChanged     = "secret data keys changed"

	// error formats.
	errConvert               = "error applying conversion strategy %s to keys: %w"
	errRewrite               = "error applying rewrite to keys: %w"
	errDecode                = "error applying decoding strategy %s to data: %w"
	errGenerate              = "error using generator: %w"
	errInvalidKeys           = "invalid secret keys (TIP: use rewrite or conversionStrategy to change keys): %w"
	errFetchTplFrom          = "error fetching templateFrom data: %w"
	errApplyTemplate         = "could not apply template: %w"
	errExecTpl               = "could not execute template: %w"
	errMutate                = "unable to mutate secret %s: %w"
	errUpdate                = "unable to update secret %s: %w"
	errUpdateNotFound        = "unable to update secret %s: not found"
	errDeleteCreatePolicy    = "unable to delete secret %s: creationPolicy=%s is not Owner"
	errSecretCachesNotSynced = "controller caches for secret %s are not in sync"

	// event messages.
	eventCreated                  = "secret created"
	eventUpdated                  = "secret updated"
	eventDeleted                  = "secret deleted due to DeletionPolicy=Delete"
	eventDeletedOrphaned          = "secret deleted because it was orphaned"
	eventMissingProviderSecret    = "secret does not exist at provider using spec.dataFrom[%d]"
	eventMissingProviderSecretKey = "secret does not exist at provider using spec.dataFrom[%d] (key=%s)"

	// cacheSyncRetryDelay is used when partial and full secret caches are temporarily out of sync.
	cacheSyncRetryDelay = 200 * time.Millisecond

	// fallbackUnmanagedRetryInterval is used if the reconciler has no requeue interval configured.
	fallbackUnmanagedRetryInterval = time.Hour
)

// these errors are explicitly defined so we can detect them with `errors.Is()`.
var (
	ErrSecretImmutable     = fmt.Errorf("secret is immutable")
	ErrSecretIsOwned       = fmt.Errorf("secret is owned by another ExternalSecret")
	ErrSecretSetCtrlRef    = fmt.Errorf("could not set controller reference on secret")
	ErrSecretRemoveCtrlRef = fmt.Errorf("could not remove controller reference on secret")
	ErrTargetNotControlled = fmt.Errorf("target is not controlled by this ExternalSecret")
)

const (
	indexESTargetSecretNameField = ".metadata.targetSecretName"
	indexESTargetResourceField   = ".spec.target.resource"
)

// Reconciler reconciles a ExternalSecret object.
type Reconciler struct {
	client.Client
	SecretClient                       client.Client
	APIReader                          client.Reader
	EnableSecretAPIReadOnCacheMismatch bool
	Log                                logr.Logger
	Scheme                             *runtime.Scheme
	RestConfig                         *rest.Config
	ControllerClass                    string
	RequeueInterval                    time.Duration
	ClusterSecretStoreEnabled          bool
	EnableFloodGate                    bool
	EnableGeneratorState               bool
	AllowGenericTargets                bool
	recorder                           record.EventRecorder

	// informerManager manages dynamic informers for generic targets
	informerManager InformerManager

	// supersededVersions holds the resourceVersions replaced by each ExternalSecret's last status update.
	supersededVersions sync.Map
}

// Reconcile implements the main reconciliation loop
// for watched objects (ExternalSecret, ClusterSecretStore and SecretStore),
// and updates/creates a Kubernetes secret based on them.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (result ctrl.Result, err error) {
	log := r.Log.WithValues("ExternalSecret", req.NamespacedName)

	resourceLabels := ctrlmetrics.RefineNonConditionMetricLabels(map[string]string{"name": req.Name, "namespace": req.Namespace})
	start := time.Now()

	syncCallsError := esmetrics.GetCounterVec(esmetrics.SyncCallsErrorKey)

	// use closures to dynamically update resourceLabels
	defer func() {
		esmetrics.GetGaugeVec(esmetrics.ExternalSecretReconcileDurationKey).With(resourceLabels).Set(float64(time.Since(start)))
		esmetrics.GetCounterVec(esmetrics.SyncCallsKey).With(resourceLabels).Inc()
	}()

	externalSecret := &esv1.ExternalSecret{}
	err = r.Get(ctx, req.NamespacedName, externalSecret)
	if err != nil {
		if apierrors.IsNotFound(err) {
			r.supersededVersions.Delete(req.NamespacedName)

			// NOTE: this does not actually set the condition on the ExternalSecret, because it does not exist
			//       this is a hack to disable metrics for deleted ExternalSecrets, see:
			//       https://github.com/external-secrets/external-secrets/pull/612
			conditionSynced := NewExternalSecretCondition(esv1.ExternalSecretDeleted, v1.ConditionFalse, esv1.ConditionReasonSecretDeleted, "Secret was deleted")
			SetExternalSecretCondition(&esv1.ExternalSecret{
				Name:      req.Name,
				Namespace: req.Namespace,
			}, *conditionSynced)

			return ctrl.Result{}, nil
		}

		log.Error(err, logErrorGetES)
		syncCallsError.With(resourceLabels).Inc()
		return ctrl.Result{}, err
	}

	// Handle deletion with finalizer
	if !externalSecret.GetDeletionTimestamp().IsZero() {
		r.supersededVersions.Delete(req.NamespacedName)

		return ctrl.Result{}, r.finalize(ctx, log, externalSecret)
	}

	// wait for the cache to see our last status update, so a stale refreshTime does not refresh twice.
	if r.isCachedBeforeStatusUpdate(externalSecret) {
		log.V(1).Info("cached ExternalSecret predates the last status update, will requeue")
		return ctrl.Result{RequeueAfter: cacheSyncRetryDelay}, nil
	}
	readVersion := externalSecret.ResourceVersion

	// if extended metrics is enabled, refine the time series vector
	resourceLabels = ctrlmetrics.RefineLabels(resourceLabels, externalSecret.Labels)

	// skip this ExternalSecret if it uses any (Cluster) SecretStore not managed by this controller
	skip, err := shouldSkipUnmanagedStore(ctx, req.Namespace, r, externalSecret)
	if err != nil {
		log.Error(err, logErrorUnmanagedStore)
		syncCallsError.With(resourceLabels).Inc()
		return ctrl.Result{}, err
	}
	if skip {
		log.V(1).Info("skipping ExternalSecret, uses unmanaged (Cluster)SecretStore")
		// Generator and store changes are not watched in this reconcile loop.
		// Retry even when the ExternalSecret has a zero refresh interval,
		// so class changes are noticed.
		interval := r.RequeueInterval
		if interval <= 0 {
			interval = fallbackUnmanagedRetryInterval
		}
		return ctrl.Result{RequeueAfter: interval}, nil
	}

	// Add finalizer if it doesn't exist
	// Use Patch instead of Update to avoid claiming ownership of spec fields like refreshInterval
	patch := client.MergeFrom(externalSecret.DeepCopy())
	if controllerutil.AddFinalizer(externalSecret, ExternalSecretFinalizer) {
		if err := r.Patch(ctx, externalSecret, patch); err != nil {
			return ctrl.Result{}, err
		}
	}

	// if this is a generic target, use a different reconciliation path
	if isGenericTarget(externalSecret) {
		return r.reconcileValidGenericTarget(ctx, req, externalSecret, log, start, resourceLabels, syncCallsError, readVersion)
	}

	return r.reconcileSecretTarget(ctx, req, externalSecret, log, start, resourceLabels, syncCallsError, readVersion)
}

// finalize deletes the managed target if needed, then removes the finalizer.
func (r *Reconciler) finalize(ctx context.Context, log logr.Logger, externalSecret *esv1.ExternalSecret) error {
	// Always attempt cleanup to handle edge case where finalizer might be removed externally
	if err := r.cleanupManagedSecrets(ctx, log, externalSecret); err != nil {
		log.Error(err, "failed to cleanup managed secrets")
		return err
	}

	// Release informer for generic targets
	if isGenericTarget(externalSecret) && r.informerManager != nil {
		gvk := getTargetGVK(externalSecret)
		esName := types.NamespacedName{Name: externalSecret.Name, Namespace: externalSecret.Namespace}
		if err := r.informerManager.ReleaseInformer(ctx, gvk, esName); err != nil {
			log.Error(err, "failed to release informer for generic target",
				"group", gvk.Group,
				"version", gvk.Version,
				"kind", gvk.Kind)
		}
	}

	// Remove finalizer if it exists
	// Use Patch instead of Update to avoid claiming ownership of spec fields like refreshInterval
	patch := client.MergeFrom(externalSecret.DeepCopy())
	if controllerutil.RemoveFinalizer(externalSecret, ExternalSecretFinalizer) {
		if err := r.Patch(ctx, externalSecret, patch); err != nil {
			return err
		}
	}
	return nil
}

// reconcileValidGenericTarget validates the generic target before reconciling it, and updates the status when it returns.
func (r *Reconciler) reconcileValidGenericTarget(
	ctx context.Context,
	req ctrl.Request,
	externalSecret *esv1.ExternalSecret,
	log logr.Logger,
	start time.Time,
	resourceLabels map[string]string,
	syncCallsError *prometheus.CounterVec,
	readVersion string,
) (ctrl.Result, error) {
	// update the status of the ExternalSecret when this function returns, if needed
	currentStatus := *externalSecret.Status.DeepCopy()
	defer func() {
		if equality.Semantic.DeepEqual(currentStatus, externalSecret.Status) {
			return
		}

		latestVersion := externalSecret.ResourceVersion
		updateErr := r.Status().Update(ctx, externalSecret)
		if updateErr == nil {
			r.rememberStatusUpdate(req.NamespacedName, externalSecret.ResourceVersion, readVersion, latestVersion)
		}
		if updateErr != nil && !apierrors.IsConflict(updateErr) {
			log.Error(updateErr, logErrorUpdateESStatus)
		}
	}()

	// validate generic target configuration early
	if err := r.validateGenericTarget(log, externalSecret); err != nil {
		r.markAsFailed("invalid generic target", ctrlutil.Safe(err), externalSecret, syncCallsError.With(resourceLabels), esv1.ConditionReasonSecretSyncedError)
		return ctrl.Result{}, nil // don't requeue as this is a configuration error that is not recoverable
	}

	return r.reconcileGenericTarget(ctx, externalSecret, log, start, resourceLabels, syncCallsError)
}

// reconcileSecretTarget fetches the target secret, and refreshes it if needed.
func (r *Reconciler) reconcileSecretTarget(
	ctx context.Context,
	req ctrl.Request,
	externalSecret *esv1.ExternalSecret,
	log logr.Logger,
	start time.Time,
	resourceLabels map[string]string,
	syncCallsError *prometheus.CounterVec,
	readVersion string,
) (ctrl.Result, error) {
	// the target secret name defaults to the ExternalSecret name, if not explicitly set
	secretName := getTargetName(externalSecret)

	// fetch the existing secret (from the partial cache)
	//  - please note that the ~partial cache~ is different from the ~full cache~
	//    so there can be race conditions between the two caches
	//  - the WatchesMetadata(v1.Secret{}) in SetupWithManager() is using the partial cache
	//    so we might receive a reconcile request before the full cache is updated
	//  - furthermore, when `--enable-managed-secrets-caching` is true, the full cache
	//    will ONLY include secrets with the "managed" label, so we cant use the full cache
	//    to reliably determine if a secret exists or not
	secretPartial := &metav1.PartialObjectMetadata{}
	secretPartial.SetGroupVersionKind(v1.SchemeGroupVersion.WithKind("Secret"))
	err := r.Get(ctx, client.ObjectKey{Name: secretName, Namespace: externalSecret.Namespace}, secretPartial)
	if err != nil && !apierrors.IsNotFound(err) {
		log.Error(err, logErrorGetSecret, "secretName", secretName, "secretNamespace", externalSecret.Namespace)
		syncCallsError.With(resourceLabels).Inc()
		return ctrl.Result{}, err
	}

	// if the secret exists but does not have the "managed" label, add the label
	// using a PATCH so it is visible in the cache, then requeue immediately
	if secretPartial.UID != "" && secretPartial.Labels[esv1.LabelManaged] != esv1.LabelManagedValue {
		fqdn := fqdnFor(externalSecret.Name)
		patch := client.MergeFrom(secretPartial.DeepCopy())
		if secretPartial.Labels == nil {
			secretPartial.Labels = make(map[string]string)
		}
		secretPartial.Labels[esv1.LabelManaged] = esv1.LabelManagedValue
		err = r.Patch(ctx, secretPartial, patch, client.FieldOwner(fqdn))
		if err != nil {
			log.Error(err, logErrorPatchSecret, "secretName", secretName, "secretNamespace", externalSecret.Namespace)
			syncCallsError.With(resourceLabels).Inc()
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}

	// fetch existing secret (from the full cache)
	// NOTE: we are using the `r.SecretClient` which we only use for managed secrets.
	//       when `enableManagedSecretsCache` is true, this is a cached client that only sees our managed secrets,
	//       otherwise it will be the normal controller-runtime client which may be cached or make direct API calls,
	//       depending on if `enabledSecretCache` is true or false.
	existingSecret := &v1.Secret{}
	err = r.SecretClient.Get(ctx, client.ObjectKey{Name: secretName, Namespace: externalSecret.Namespace}, existingSecret)
	if err != nil && !apierrors.IsNotFound(err) {
		log.Error(err, logErrorGetSecret, "secretName", secretName, "secretNamespace", externalSecret.Namespace)
		syncCallsError.With(resourceLabels).Inc()
		return ctrl.Result{}, err
	}

	// ensure the full cache is up-to-date
	// NOTE: this prevents race conditions between the partial and full cache.
	//       if enabled, we verify against the API server before retrying to avoid unnecessary error backoff
	//       when the cache is temporarily stale.
	existingSecret, cacheNotSynced, getErr := r.resolveSecretCacheMismatch(ctx, client.ObjectKey{Name: secretName, Namespace: externalSecret.Namespace}, secretPartial, existingSecret)
	if getErr != nil && !apierrors.IsNotFound(getErr) {
		log.Error(getErr, logErrorGetSecret, "secretName", secretName, "secretNamespace", externalSecret.Namespace)
		syncCallsError.With(resourceLabels).Inc()
		return ctrl.Result{}, getErr
	}
	if cacheNotSynced {
		log.V(1).Info(logErrorSecretCacheNotSynced, "secretName", secretName, "secretNamespace", externalSecret.Namespace)
		return ctrl.Result{RequeueAfter: cacheSyncRetryDelay}, nil
	}

	// refresh will be skipped if ALL the following conditions are met:
	// 1. refresh interval is not 0
	// 2. resource generation of the ExternalSecret has not changed
	// 3. the last refresh time of the ExternalSecret is within the refresh interval
	// 4. the target secret is valid:
	//     - it exists
	//     - it has the correct "managed" label
	//     - it has the correct "data-hash" annotation
	if !shouldRefresh(externalSecret) && isSecretValid(existingSecret, externalSecret) {
		log.V(1).Info("skipping refresh")
		return r.getRequeueResult(externalSecret), nil
	}

	return r.syncSecretAndUpdateStatus(ctx, req, externalSecret, existingSecret, secretName, log, start, resourceLabels, syncCallsError, readVersion)
}

func (r *Reconciler) syncSecretAndUpdateStatus(
	ctx context.Context,
	req ctrl.Request,
	externalSecret *esv1.ExternalSecret,
	existingSecret *v1.Secret,
	secretName string,
	log logr.Logger,
	start time.Time,
	resourceLabels map[string]string,
	syncCallsError *prometheus.CounterVec,
	readVersion string,
) (result ctrl.Result, err error) {
	// update status of the ExternalSecret when this function returns, if needed.
	// NOTE: we use the ability of deferred functions to update named return values `result` and `err`
	// NOTE: we dereference the DeepCopy of the status field because status fields are NOT pointers,
	//       so otherwise the `equality.Semantic.DeepEqual` will always return false.
	currentStatus := *externalSecret.Status.DeepCopy()
	defer func() {
		// if the status has not changed, we don't need to update it
		if equality.Semantic.DeepEqual(currentStatus, externalSecret.Status) {
			return
		}

		latestVersion := externalSecret.ResourceVersion

		// update the status of the ExternalSecret, storing any error in a new variable
		// if there was no new error, we don't need to change the `result` or `err` values
		updateErr := r.Status().Update(ctx, externalSecret)
		if updateErr == nil {
			r.rememberStatusUpdate(req.NamespacedName, externalSecret.ResourceVersion, readVersion, latestVersion)
			return
		}

		// if we got an update conflict, we should requeue immediately
		if apierrors.IsConflict(updateErr) {
			log.V(1).Info("conflict while updating status, will requeue")

			// we only explicitly request a requeue if the main function did not return an `err`.
			// otherwise, we get an annoying log saying that results are ignored when there is an error,
			// as errors are always retried.
			if err == nil {
				result = ctrl.Result{Requeue: true}
			}
			return
		}

		// for other errors, log and update the `err` variable if there is no error already
		// so the reconciler will requeue the request
		log.Error(updateErr, logErrorUpdateESStatus)
		if err == nil {
			err = updateErr
		}
	}()

	return r.syncSecret(ctx, externalSecret, existingSecret, secretName, log, start, resourceLabels, syncCallsError)
}

// syncSecret makes the target secret match the provider secret data.
func (r *Reconciler) syncSecret(
	ctx context.Context,
	externalSecret *esv1.ExternalSecret,
	existingSecret *v1.Secret,
	secretName string,
	log logr.Logger,
	start time.Time,
	resourceLabels map[string]string,
	syncCallsError *prometheus.CounterVec,
) (ctrl.Result, error) {
	// retrieve the provider secret data.
	dataMap, err := r.GetProviderSecretData(ctx, externalSecret)
	if err != nil {
		r.markAsFailed(msgErrorGetSecretData, err, externalSecret, syncCallsError.With(resourceLabels), esv1.ConditionReasonSecretSyncedError)
		return ctrl.Result{}, err
	}

	// if no data was found we can delete the secret if needed.
	if len(dataMap) == 0 {
		switch externalSecret.Spec.Target.DeletionPolicy {
		// delete secret and return early.
		case esv1.DeletionPolicyDelete:
			return r.deleteSecretWithoutData(ctx, externalSecret, existingSecret, secretName, log, start, resourceLabels, syncCallsError)
		// In case provider secrets don't exist the kubernetes secret will be kept as-is.
		case esv1.DeletionPolicyRetain:
			r.markAsDone(externalSecret, start, log, esv1.ConditionReasonSecretSynced, msgSyncedRetain)
			return r.getRequeueResult(externalSecret), nil
		// noop, handled below
		case esv1.DeletionPolicyMerge:
		}
	}

	// mutationFunc is a function which can be applied to a secret to make it match the desired state.
	mutationFunc := func(secret *v1.Secret) error {
		return r.mutateSecret(ctx, externalSecret, dataMap, secret)
	}

	switch externalSecret.Spec.Target.CreationPolicy {
	case esv1.CreatePolicyNone:
		log.V(1).Info("secret creation skipped due to CreationPolicy=None")
		err = nil
	case esv1.CreatePolicyMerge:
		// update the secret, if it exists
		if existingSecret.UID != "" {
			err = r.updateSecret(ctx, log, existingSecret, mutationFunc, externalSecret, secretName)
		} else {
			// if the secret does not exist, we wait until the next refresh interval
			// rather than returning an error which would requeue immediately
			r.markAsDone(externalSecret, start, log, esv1.ConditionReasonSecretMissing, msgMissing)
			return r.getRequeueResult(externalSecret), nil
		}
	case esv1.CreatePolicyOrphan, esv1.CreatePolicyCreateOrMerge:
		// create the secret if it does not exist, otherwise update it.
		// CreateOrMerge behaves like Orphan here (create-or-update, no
		// ownerReference); it differs only in that ApplyTemplate keeps existing
		// keys for it (see externalsecret_controller_template.go).
		err = r.createOrUpdateSecret(ctx, log, existingSecret, mutationFunc, externalSecret, secretName)
	case esv1.CreatePolicyOwner:
		// we may have orphaned secrets to clean up,
		// for example, if the target secret name was changed
		err = r.deleteOrphanedSecrets(ctx, log, externalSecret, secretName)
		if err != nil {
			r.markAsFailed(msgErrorDeleteOrphaned, ctrlutil.Safe(err), externalSecret, syncCallsError.With(resourceLabels), esv1.ConditionReasonSecretSyncedError)
			return ctrl.Result{}, err
		}

		err = r.createOrUpdateSecret(ctx, log, existingSecret, mutationFunc, externalSecret, secretName)
	}
	if err != nil {
		return r.handleSecretWriteError(log, err, externalSecret, resourceLabels, syncCallsError)
	}

	r.markAsDone(externalSecret, start, log, esv1.ConditionReasonSecretSynced, msgSynced)
	return r.getRequeueResult(externalSecret), nil
}

// deleteSecretWithoutData deletes the target secret because the provider returned no data and DeletionPolicy=Delete.
func (r *Reconciler) deleteSecretWithoutData(
	ctx context.Context,
	externalSecret *esv1.ExternalSecret,
	existingSecret *v1.Secret,
	secretName string,
	log logr.Logger,
	start time.Time,
	resourceLabels map[string]string,
	syncCallsError *prometheus.CounterVec,
) (ctrl.Result, error) {
	// safeguard that we only can delete secrets we own.
	// this is also implemented in the es validation webhook.
	// NOTE: this error cant be fixed by retrying so we don't return an error (which would requeue immediately)
	creationPolicy := externalSecret.Spec.Target.CreationPolicy
	if creationPolicy != esv1.CreatePolicyOwner {
		err := fmt.Errorf(errDeleteCreatePolicy, secretName, creationPolicy)
		r.markAsFailed(msgErrorDeleteSecret, ctrlutil.Safe(err), externalSecret, syncCallsError.With(resourceLabels), esv1.ConditionReasonSecretSyncedError)
		return ctrl.Result{}, nil
	}

	// delete the secret, if it exists
	if existingSecret.UID != "" {
		// creationPolicy=Owner states the intent to own the Secret; the controller
		// owner reference on the Secret itself is what proves it. Without this the
		// policy alone would authorize deleting a Secret we never created.
		// Keep polling normally: provider data may appear and allow a later sync.
		if !isControlledByExternalSecret(externalSecret, existingSecret) {
			err := fmt.Errorf("%w: Secret %s", ErrTargetNotControlled, secretName)
			r.markAsFailed(msgErrorDeleteSecret, ctrlutil.Safe(err), externalSecret, syncCallsError.With(resourceLabels), esv1.ConditionReasonSecretSyncedError)
			return r.getRequeueResult(externalSecret), nil
		}

		err := r.deleteCheckedTarget(ctx, existingSecret)
		if err != nil && !apierrors.IsNotFound(err) {
			r.markAsFailed(msgErrorDeleteSecret, ctrlutil.Safe(err), externalSecret, syncCallsError.With(resourceLabels), esv1.ConditionReasonSecretSyncedError)
			return ctrl.Result{}, err
		}
		log.V(1).Info(logSecretDeleted, "secret", secretName, "namespace", externalSecret.Namespace, "reason", "DeletionPolicy=Delete and provider returned no data")
		r.recorder.Event(externalSecret, v1.EventTypeNormal, esv1.ReasonDeleted, eventDeleted)
	}

	r.markAsDone(externalSecret, start, log, esv1.ConditionReasonSecretDeleted, msgDeleted)
	return r.getRequeueResult(externalSecret), nil
}

// mutateSecret makes a secret match the desired state.
func (r *Reconciler) mutateSecret(ctx context.Context, externalSecret *esv1.ExternalSecret, dataMap map[string][]byte, secret *v1.Secret) error {
	// initialize maps within the secret so it's safe to set values
	if secret.Annotations == nil {
		secret.Annotations = make(map[string]string)
	}
	if secret.Labels == nil {
		secret.Labels = make(map[string]string)
	}
	if secret.Data == nil {
		secret.Data = make(map[string][]byte)
	}

	// set the immutable flag on the secret if requested by the ExternalSecret
	if externalSecret.Spec.Target.Immutable {
		secret.Immutable = new(true)
	}

	// only apply the template if the secret is mutable or if the secret is new (has no UID)
	// otherwise we would mutate an object that is immutable and already exists
	objectDoesNotExistOrCanBeMutated := secret.GetUID() == "" || !externalSecret.Spec.Target.Immutable

	if objectDoesNotExistOrCanBeMutated {
		// get the list of keys that are managed by this ExternalSecret
		keys, err := getManagedDataKeys(secret, externalSecret.Name)
		if err != nil {
			return err
		}
		// remove any data keys that are managed by this ExternalSecret, so we can re-add them
		// this ensures keys added by templates are not left behind when they are removed from the template
		for _, key := range keys {
			delete(secret.Data, key)
		}

		// WARNING: this will remove any labels or annotations managed by this ExternalSecret
		//          so any updates to labels and annotations should be done AFTER this point
		err = r.ApplyTemplate(ctx, externalSecret, secret, dataMap)
		if err != nil {
			return fmt.Errorf(errApplyTemplate, err)
		}
	}

	if err := r.applyOwnership(externalSecret, secret); err != nil {
		return err
	}

	secret.Labels[esv1.LabelManaged] = esv1.LabelManagedValue
	secret.Annotations[esv1.AnnotationDataHash] = esutils.ObjectHash(secret.Data)

	return validateSecretCandidate(secret)
}

func (r *Reconciler) createOrUpdateSecret(
	ctx context.Context,
	log logr.Logger,
	existingSecret *v1.Secret,
	mutationFunc func(secret *v1.Secret) error,
	es *esv1.ExternalSecret,
	secretName string,
) error {
	// create the secret, if it does not exist
	if existingSecret.UID == "" {
		return r.createSecret(ctx, mutationFunc, es, secretName)
	}
	// if the secret exists, we should update it
	return r.updateSecret(ctx, log, existingSecret, mutationFunc, es, secretName)
}

// handleSecretWriteError maps an error from creating or updating the target secret to the result of the reconcile.
func (r *Reconciler) handleSecretWriteError(
	log logr.Logger,
	err error,
	externalSecret *esv1.ExternalSecret,
	resourceLabels map[string]string,
	syncCallsError *prometheus.CounterVec,
) (ctrl.Result, error) {
	// the namespace is being deleted and takes the ExternalSecret with it: this is not a failure.
	if apierrors.HasStatusCause(err, v1.NamespaceTerminatingCause) {
		log.V(1).Info("namespace is being deleted, secret not created")
		return ctrl.Result{}, nil
	}

	// if we got an update conflict, we should requeue immediately
	if apierrors.IsConflict(err) {
		log.V(1).Info("conflict while updating secret, will requeue")
		return ctrl.Result{Requeue: true}, nil
	}

	// detect errors indicating that we failed to set ourselves as the owner of the secret
	// NOTE: this error cant be fixed by retrying so we don't return an error (which would requeue immediately)
	if errors.Is(err, ErrSecretSetCtrlRef) {
		r.markAsFailed(msgErrorBecomeOwner, ctrlutil.Safe(err), externalSecret, syncCallsError.With(resourceLabels), esv1.ConditionReasonSecretSyncedError)
		return ctrl.Result{}, nil
	}

	// detect errors indicating that the secret has another ExternalSecret as owner
	// NOTE: this error cant be fixed by retrying so we don't return an error (which would requeue immediately)
	if errors.Is(err, ErrSecretIsOwned) {
		r.markAsFailed(msgErrorIsOwned, ctrlutil.Safe(err), externalSecret, syncCallsError.With(resourceLabels), esv1.ConditionReasonSecretOwnedByOther)
		return ctrl.Result{}, nil
	}

	// detect errors indicating that the secret is immutable
	// NOTE: this error cant be fixed by retrying so we don't return an error (which would requeue immediately)
	if errors.Is(err, ErrSecretImmutable) {
		r.markAsFailed(msgErrorUpdateImmutable, ctrlutil.Safe(err), externalSecret, syncCallsError.With(resourceLabels), esv1.ConditionReasonSecretImmutable)
		return ctrl.Result{}, nil
	}

	// not marked safe here: this path also carries template errors, which can
	// echo rendered values. createSecret / updateSecret mark their own API errors.
	r.markAsFailed(msgErrorUpdateSecret, err, externalSecret, syncCallsError.With(resourceLabels), esv1.ConditionReasonSecretSyncedError)
	return ctrl.Result{}, err
}

// reconcileGenericTarget handles reconciliation for generic targets (ConfigMaps, Custom Resources).
func (r *Reconciler) reconcileGenericTarget(
	ctx context.Context,
	externalSecret *esv1.ExternalSecret,
	log logr.Logger,
	start time.Time,
	resourceLabels map[string]string,
	syncCallsError *prometheus.CounterVec,
) (ctrl.Result, error) {
	var existing *unstructured.Unstructured
	if externalSecret.Spec.Target.CreationPolicy == esv1.CreatePolicyMerge ||
		externalSecret.Spec.Target.CreationPolicy == esv1.CreatePolicyOrphan ||
		externalSecret.Spec.Target.CreationPolicy == esv1.CreatePolicyOwner ||
		externalSecret.Spec.Target.CreationPolicy == esv1.CreatePolicyCreateOrMerge {
		var getErr error
		existing, getErr = r.getGenericResource(ctx, log, externalSecret)
		if getErr != nil && !apierrors.IsNotFound(getErr) {
			r.markAsFailed("could not get target resource", ctrlutil.Safe(getErr), externalSecret, syncCallsError.With(resourceLabels), esv1.ConditionReasonResourceSyncedError)
			return ctrl.Result{}, getErr
		}
	}

	valid, err := isGenericTargetValid(existing, externalSecret)
	if err != nil {
		log.V(1).Info("unable to validate target", "error", err)
		return ctrl.Result{}, err
	}

	if !shouldRefresh(externalSecret) && valid {
		log.V(1).Info("skipping refresh of generic target")
		return r.getRequeueResult(externalSecret), nil
	}

	dataMap, err := r.GetProviderSecretData(ctx, externalSecret)
	if err != nil {
		r.markAsFailed(msgErrorGetSecretData, err, externalSecret, syncCallsError.With(resourceLabels), esv1.ConditionReasonResourceSyncedError)
		return ctrl.Result{}, err
	}

	if len(dataMap) == 0 {
		switch externalSecret.Spec.Target.DeletionPolicy {
		case esv1.DeletionPolicyDelete:
			return r.deleteGenericTargetWithoutData(ctx, externalSecret, log, start, resourceLabels, syncCallsError)

		case esv1.DeletionPolicyRetain:
			r.markAsDone(externalSecret, start, log, esv1.ConditionReasonResourceSynced, msgSyncedRetain)
			return r.getRequeueResult(externalSecret), nil

		case esv1.DeletionPolicyMerge:
		}
	}

	return r.applyGenericTarget(ctx, externalSecret, existing, dataMap, log, start, resourceLabels, syncCallsError)
}

// deleteGenericTargetWithoutData deletes the generic target because the provider returned no data and DeletionPolicy=Delete.
func (r *Reconciler) deleteGenericTargetWithoutData(
	ctx context.Context,
	externalSecret *esv1.ExternalSecret,
	log logr.Logger,
	start time.Time,
	resourceLabels map[string]string,
	syncCallsError *prometheus.CounterVec,
) (ctrl.Result, error) {
	creationPolicy := externalSecret.Spec.Target.CreationPolicy
	if creationPolicy != esv1.CreatePolicyOwner {
		err := fmt.Errorf("unable to delete resource: creationPolicy=%s is not Owner", creationPolicy)
		r.markAsFailed("could not delete resource", ctrlutil.Safe(err), externalSecret, syncCallsError.With(resourceLabels), esv1.ConditionReasonResourceSyncedError)
		return ctrl.Result{}, nil
	}

	err := r.deleteGenericResource(ctx, log, externalSecret)
	if err != nil {
		r.markAsFailed("could not delete resource", ctrlutil.Safe(err), externalSecret, syncCallsError.With(resourceLabels), esv1.ConditionReasonResourceSyncedError)
		// Keep polling normally: provider data may appear and allow a later sync.
		if errors.Is(err, ErrTargetNotControlled) {
			return r.getRequeueResult(externalSecret), nil
		}
		return ctrl.Result{}, err
	}

	r.markAsDone(externalSecret, start, log, esv1.ConditionReasonResourceDeleted, msgDeleted)
	return r.getRequeueResult(externalSecret), nil
}

// applyGenericTarget renders the generic target and writes it according to the CreationPolicy.
func (r *Reconciler) applyGenericTarget(
	ctx context.Context,
	externalSecret *esv1.ExternalSecret,
	existing *unstructured.Unstructured,
	dataMap map[string][]byte,
	log logr.Logger,
	start time.Time,
	resourceLabels map[string]string,
	syncCallsError *prometheus.CounterVec,
) (ctrl.Result, error) {
	// Render from the live metadata for every policy; only Merge policies retain live content.
	obj, err := r.applyTemplateToManifest(ctx, externalSecret, dataMap, existing)
	if err != nil {
		// applyTemplateToManifest also applies ownership, so the same dead-end
		// conflicts the Secret lane reports can surface here. Retrying does not
		// fix either, hence no returned error.
		switch {
		case errors.Is(err, ErrSecretIsOwned):
			r.markAsFailed(msgErrorIsOwned, ctrlutil.Safe(err), externalSecret, syncCallsError.With(resourceLabels), esv1.ConditionReasonSecretOwnedByOther)
			return r.getRequeueResult(externalSecret), nil
		case errors.Is(err, ErrSecretSetCtrlRef):
			r.markAsFailed(msgErrorBecomeOwner, ctrlutil.Safe(err), externalSecret, syncCallsError.With(resourceLabels), esv1.ConditionReasonResourceSyncedError)
			return r.getRequeueResult(externalSecret), nil
		}

		// template errors stay generic: rendering can echo secret values.
		r.markAsFailed("could not apply template to manifest", err, externalSecret, syncCallsError.With(resourceLabels), esv1.ConditionReasonResourceSyncedError)
		return ctrl.Result{}, err
	}

	// handle creation policies
	switch externalSecret.Spec.Target.CreationPolicy {
	case esv1.CreatePolicyNone:
		log.V(1).Info("resource creation skipped due to CreationPolicy=None")
		err = nil

	case esv1.CreatePolicyMerge:
		// for Merge policy, only update if resource exists
		if existing == nil || existing.GetUID() == "" {
			r.markAsDone(externalSecret, start, log, esv1.ConditionReasonResourceMissing, "resource will not be created due to CreationPolicy=Merge")
			return r.getRequeueResult(externalSecret), nil
		}

		obj.SetResourceVersion(existing.GetResourceVersion())
		obj.SetUID(existing.GetUID())

		// update the existing resource
		err = r.updateGenericResource(ctx, log, externalSecret, obj)
	case esv1.CreatePolicyOrphan, esv1.CreatePolicyOwner, esv1.CreatePolicyCreateOrMerge:
		if existing != nil {
			obj.SetResourceVersion(existing.GetResourceVersion())
			obj.SetUID(existing.GetUID())
			err = r.updateGenericResource(ctx, log, externalSecret, obj)
		} else {
			err = r.createGenericResource(ctx, log, externalSecret, obj)
		}
	}

	if err != nil {
		return r.handleGenericTargetWriteError(log, err, externalSecret, resourceLabels, syncCallsError)
	}

	if externalSecret.Spec.Target.CreationPolicy != esv1.CreatePolicyNone {
		gvk := getTargetGVK(externalSecret)
		esName := types.NamespacedName{Name: externalSecret.Name, Namespace: externalSecret.Namespace}
		if _, err := r.informerManager.EnsureInformer(ctx, gvk, esName); err != nil {
			log.Error(err, "failed to register informer for generic target, drift detection may not work",
				"group", gvk.Group,
				"version", gvk.Version,
				"kind", gvk.Kind)
		}
	}

	r.markAsDone(externalSecret, start, log, esv1.ConditionReasonResourceSynced, msgSynced)
	return r.getRequeueResult(externalSecret), nil
}

// handleGenericTargetWriteError maps an error from creating or updating the generic target to the result of the reconcile.
func (r *Reconciler) handleGenericTargetWriteError(
	log logr.Logger,
	err error,
	externalSecret *esv1.ExternalSecret,
	resourceLabels map[string]string,
	syncCallsError *prometheus.CounterVec,
) (ctrl.Result, error) {
	// the namespace is being deleted and takes the ExternalSecret with it: this is not a failure.
	if apierrors.HasStatusCause(err, v1.NamespaceTerminatingCause) {
		log.V(1).Info("namespace is being deleted, resource not created")
		return ctrl.Result{}, nil
	}

	// if we got an update conflict, requeue immediately
	if apierrors.IsConflict(err) {
		log.V(1).Info("conflict while updating resource, will requeue")
		return ctrl.Result{RequeueAfter: 1 * time.Second}, nil
	}

	// the template was already applied above, so err here is only from the
	// Kubernetes API call that created or updated the target resource.
	r.markAsFailed(msgErrorUpdateSecret, ctrlutil.Safe(err), externalSecret, syncCallsError.With(resourceLabels), esv1.ConditionReasonResourceSyncedError)
	return ctrl.Result{}, err
}

// getRequeueResult create a result with requeueAfter based on the ExternalSecret refresh interval.
func (r *Reconciler) getRequeueResult(externalSecret *esv1.ExternalSecret) ctrl.Result {
	// default to the global requeue interval
	// note, this will never be used because the CRD has a default value of 1 hour
	refreshInterval := r.RequeueInterval
	if externalSecret.Spec.RefreshInterval != nil {
		refreshInterval = externalSecret.Spec.RefreshInterval.Duration
	}

	// if the refresh interval is <= 0, we should not requeue
	if refreshInterval <= 0 {
		return ctrl.Result{}
	}

	// if the last refresh time is not set, requeue after the refresh interval
	// note, this should not happen, as we only call this function on ExternalSecrets
	// that have been reconciled at least once
	if externalSecret.Status.RefreshTime.IsZero() {
		return ctrl.Result{RequeueAfter: refreshInterval}
	}

	timeSinceLastRefresh := time.Since(externalSecret.Status.RefreshTime.Time)

	// if the last refresh time is in the future, we should requeue immediately
	// note, this should not happen, as we always refresh an ExternalSecret
	// that has a last refresh time in the future
	if timeSinceLastRefresh < 0 {
		return ctrl.Result{Requeue: true}
	}

	// if there is time remaining, requeue after the remaining time
	if timeSinceLastRefresh < refreshInterval {
		return ctrl.Result{RequeueAfter: refreshInterval - timeSinceLastRefresh}
	}

	// otherwise, requeue immediately
	return ctrl.Result{Requeue: true}
}

func (r *Reconciler) markAsDone(externalSecret *esv1.ExternalSecret, start time.Time, log logr.Logger, reason, msg string) {
	oldReadyCondition := esv1.GetExternalSecretCondition(externalSecret.Status, esv1.ExternalSecretReady)
	newReadyCondition := NewExternalSecretCondition(esv1.ExternalSecretReady, v1.ConditionTrue, reason, msg)
	SetExternalSecretCondition(externalSecret, *newReadyCondition)

	externalSecret.Status.RefreshTime = metav1.NewTime(start)
	externalSecret.Status.SyncedResourceVersion = ctrlutil.GetResourceVersion(externalSecret.ObjectMeta)

	// if the status or reason has changed, log at the appropriate verbosity level
	if oldReadyCondition == nil || oldReadyCondition.Status != newReadyCondition.Status || oldReadyCondition.Reason != newReadyCondition.Reason {
		if newReadyCondition.Reason == esv1.ConditionReasonSecretDeleted {
			log.Info("deleted secret")
		} else {
			log.Info("reconciled secret")
		}
	} else {
		log.V(1).Info("reconciled secret")
	}
}

func (r *Reconciler) markAsFailed(msg string, err error, externalSecret *esv1.ExternalSecret, counter prometheus.Counter, reason string) {
	// only errors explicitly marked safe are detailed here; provider errors keep
	// the generic message because they may carry secret payloads.
	if detail := ctrlutil.SafeMessage(err); detail != "" {
		msg = fmt.Sprintf("%s: %s", msg, detail)
	}
	r.recorder.Event(externalSecret, v1.EventTypeWarning, esv1.ReasonUpdateFailed, msg)
	conditionSynced := NewExternalSecretCondition(esv1.ExternalSecretReady, v1.ConditionFalse, reason, msg)
	SetExternalSecretCondition(externalSecret, *conditionSynced)
	counter.Inc()
}

// applyOwnership handles ownership-related logic for target resources (Secrets and generic targets).
// It detects ownership conflicts with other ExternalSecrets, sets or removes the controller reference
// based on CreationPolicy, and manages the LabelOwner label.
func (r *Reconciler) applyOwnership(es *esv1.ExternalSecret, target client.Object) error {
	// get information about the current owner of the target
	//  - we ignore the API version as it can change over time
	//  - we ignore the UID for consistency with the SetControllerReference function
	currentOwner := metav1.GetControllerOf(target)
	ownerIsESKind := false
	ownerIsCurrentES := false
	if currentOwner != nil {
		currentOwnerGK := schema.FromAPIVersionAndKind(currentOwner.APIVersion, currentOwner.Kind).GroupKind()
		ownerIsESKind = currentOwnerGK.String() == esv1.ExtSecretGroupKind
		ownerIsCurrentES = ownerIsESKind && currentOwner.Name == es.Name
	}

	// if another ExternalSecret is the owner, we should return an error
	// otherwise the controller will fight with itself to update the target.
	// note, this does not prevent other controllers from owning the target.
	if ownerIsESKind && !ownerIsCurrentES {
		return fmt.Errorf("%w: %s", ErrSecretIsOwned, currentOwner.Name)
	}

	// if the CreationPolicy is Owner, we should set ourselves as the owner of the target
	if es.Spec.Target.CreationPolicy == esv1.CreatePolicyOwner {
		if err := controllerutil.SetControllerReference(es, target, r.Scheme); err != nil {
			return fmt.Errorf("%w: %w", ErrSecretSetCtrlRef, err)
		}
	}

	// if the creation policy is not Owner, we should remove ourselves as the owner
	// this could happen if the creation policy was changed after the target was created
	if es.Spec.Target.CreationPolicy != esv1.CreatePolicyOwner && ownerIsCurrentES {
		if err := controllerutil.RemoveControllerReference(es, target, r.Scheme); err != nil {
			return fmt.Errorf("%w: %w", ErrSecretRemoveCtrlRef, err)
		}
	}

	// we also use a label to keep track of the owner of the target
	// this lets us remove targets that are no longer needed if the target name changes
	labels := target.GetLabels()
	if labels == nil {
		labels = make(map[string]string)
	}
	if es.Spec.Target.CreationPolicy == esv1.CreatePolicyOwner {
		labels[esv1.LabelOwner] = esutils.ObjectHash(fmt.Sprintf("%v/%v", es.Namespace, es.Name))
	} else {
		delete(labels, esv1.LabelOwner)
	}
	target.SetLabels(labels)

	return nil
}

// isControlledByExternalSecret reports whether the target's controller owner reference names
// this ExternalSecret as oppposed to labels.
// It is read-only and a central function by design
// Identity is the API group, the kind and the name. The UID is deliberately ignored, so an
// ExternalSecret that was deleted and recreated under the same name can still delete the
// target it owns without having to re-adopt it first. The API version is ignored too, because
// the version a stored reference was written with can change. metav1.IsControlledBy is not
// usable here for exactly that reason: it requires UID equality.
func isControlledByExternalSecret(es *esv1.ExternalSecret, target client.Object) bool {
	owner := metav1.GetControllerOf(target)
	if owner == nil {
		return false
	}

	ownerGK := schema.FromAPIVersionAndKind(owner.APIVersion, owner.Kind).GroupKind()
	return ownerGK.String() == esv1.ExtSecretGroupKind && owner.Name == es.Name
}

// deleteCheckedTarget pins deletion to the object and resource version whose ownership was
// checked, so replacement or an in-place ownership change cannot invalidate authorization.
func (r *Reconciler) deleteCheckedTarget(ctx context.Context, target client.Object) error {
	//nolint:forbidigo // this is the one pinned delete every other path is required to use
	return r.Delete(ctx, target, client.Preconditions{
		UID: new(target.GetUID()), ResourceVersion: new(target.GetResourceVersion()),
	})
}

func (r *Reconciler) cleanupManagedSecrets(ctx context.Context, log logr.Logger, externalSecret *esv1.ExternalSecret) error {
	// Only delete resources if DeletionPolicy is Delete
	if externalSecret.Spec.Target.DeletionPolicy != esv1.DeletionPolicyDelete {
		log.V(1).Info("skipping resource deletion due to DeletionPolicy", "policy", externalSecret.Spec.Target.DeletionPolicy)
		return nil
	}

	// if this is a generic target, use deleteGenericResource
	if isGenericTarget(externalSecret) {
		err := r.deleteGenericResource(ctx, log, externalSecret)
		// A target this ExternalSecret does not control is not ours to clean up. Reporting
		// it as an error would block finalization forever on an object we must not touch.
		if errors.Is(err, ErrTargetNotControlled) {
			log.Info("skipping cleanup of a target controlled by someone else", "reason", err.Error())
			return nil
		}
		return err
	}

	// handle Secret deletion
	secretName := externalSecret.Spec.Target.Name
	if secretName == "" {
		secretName = externalSecret.Name
	}

	var secret v1.Secret
	err := r.Get(ctx, types.NamespacedName{Name: secretName, Namespace: externalSecret.Namespace}, &secret)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return err
	}

	// Only delete if we control it. Matching on group/kind/name rather than UID means a
	// recreated ExternalSecret still cleans up the Secret its predecessor created.
	if !isControlledByExternalSecret(externalSecret, &secret) {
		log.Info("skipping cleanup of a Secret controlled by someone else",
			"secret", secretName, "namespace", externalSecret.Namespace)
		return nil
	}

	// A conflict here retries finalization; the next pass re-reads the target and refuses
	// the replacement, so an unrelated object can never block ExternalSecret deletion.
	if err := r.deleteCheckedTarget(ctx, &secret); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	log.V(1).Info(logManagedSecretDeleted, "secret", secretName, "namespace", externalSecret.Namespace, "reason", "ExternalSecret deleted")

	return nil
}

func (r *Reconciler) deleteOrphanedSecrets(ctx context.Context, log logr.Logger, externalSecret *esv1.ExternalSecret, secretName string) error {
	ownerLabel := esutils.ObjectHash(fmt.Sprintf("%v/%v", externalSecret.Namespace, externalSecret.Name))

	// we use a PartialObjectMetadataList to avoid loading the full secret objects
	// and because the Secrets partials are always cached due to WatchesMetadata() in SetupWithManager()
	secretListPartial := &metav1.PartialObjectMetadataList{}
	secretListPartial.SetGroupVersionKind(v1.SchemeGroupVersion.WithKind("SecretList"))
	listOpts := &client.ListOptions{
		LabelSelector: labels.SelectorFromSet(map[string]string{
			esv1.LabelOwner: ownerLabel,
		}),
		Namespace: externalSecret.Namespace,
	}
	if err := r.List(ctx, secretListPartial, listOpts); err != nil {
		return err
	}

	// delete all secrets that are not the target secret
	for _, secretPartial := range secretListPartial.Items {
		if secretPartial.GetName() == secretName {
			continue
		}

		if !isControlledByExternalSecret(externalSecret, &secretPartial) {
			log.Info("skipping an orphan candidate this ExternalSecret does not control",
				"secret", secretPartial.GetName(), "namespace", externalSecret.Namespace)
			continue
		}

		if err := r.deleteCheckedTarget(ctx, &secretPartial); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		log.V(1).Info(logSecretDeletedOrphaned, "secret", secretPartial.GetName(), "namespace", externalSecret.Namespace)
		r.recorder.Event(externalSecret, v1.EventTypeNormal, esv1.ReasonDeleted, eventDeletedOrphaned)
	}

	return nil
}

// createSecret creates a new secret with the given mutation function.
func (r *Reconciler) createSecret(ctx context.Context, mutationFunc func(secret *v1.Secret) error, es *esv1.ExternalSecret, secretName string) error {
	fqdn := fqdnFor(es.Name)

	// define and mutate the new secret
	newSecret := &v1.Secret{
		Name:        secretName,
		Namespace:   es.Namespace,
		Labels:      map[string]string{},
		Annotations: map[string]string{},
		Data:        make(map[string][]byte),
	}
	if err := mutationFunc(newSecret); err != nil {
		return err
	}

	// note, we set field owner even for Create
	if err := r.Create(ctx, newSecret, client.FieldOwner(fqdn)); err != nil {
		return ctrlutil.Safe(err)
	}

	// set the binding reference to the secret
	// https://github.com/external-secrets/external-secrets/pull/2263
	es.Status.Binding = v1.LocalObjectReference{Name: newSecret.Name}

	r.recorder.Event(es, v1.EventTypeNormal, esv1.ReasonCreated, eventCreated)
	return nil
}

func (r *Reconciler) updateSecret(ctx context.Context, log logr.Logger, existingSecret *v1.Secret, mutationFunc func(secret *v1.Secret) error, es *esv1.ExternalSecret, secretName string) error {
	fqdn := fqdnFor(es.Name)

	// fail if the secret does not exist
	// this should never happen because we check this before calling this function
	if existingSecret.UID == "" {
		return ctrlutil.Safe(fmt.Errorf(errUpdateNotFound, secretName))
	}

	// set the binding reference to the secret
	// https://github.com/external-secrets/external-secrets/pull/2263
	es.Status.Binding = v1.LocalObjectReference{Name: secretName}

	// mutate a copy of the existing secret with the mutation function
	updatedSecret := existingSecret.DeepCopy()
	if err := mutationFunc(updatedSecret); err != nil {
		return fmt.Errorf(errMutate, updatedSecret.Name, err)
	}

	// if the secret does not need to be updated, return early
	if equality.Semantic.DeepEqual(existingSecret, updatedSecret) {
		return nil
	}

	// if the existing secret is immutable, we can only update the object metadata
	if ptr.Deref(existingSecret.Immutable, false) {
		if err := r.updateImmutableSecretMetadata(ctx, existingSecret, updatedSecret, fqdn); err != nil {
			return err
		}
	}

	// update the secret
	if err := r.Update(ctx, updatedSecret, client.FieldOwner(fqdn)); err != nil {
		// if we get a conflict, we should return early to requeue immediately
		// note, we don't wrap this error so we can handle it in the caller
		if apierrors.IsConflict(err) {
			return err
		}
		return ctrlutil.Safe(fmt.Errorf(errUpdate, updatedSecret.Name, err))
	}

	// only compute the key diff when debug verbosity is active (--loglevel=debug /
	// log.level=debug in Helm). skipping it by default avoids per-reconcile
	// allocation on every managed secret. we only ever log key names, never values.
	if log.V(1).Enabled() {
		added, updated, removed, emptied := diffSecretDataKeys(existingSecret.Data, updatedSecret.Data)
		if len(added) > 0 || len(updated) > 0 || len(removed) > 0 {
			log.V(1).Info(logSecretDataChanged,
				"secret", secretName,
				"namespace", es.Namespace,
				"added", added,
				"updated", updated,
				"removed", removed,
				"emptied", emptied,
			)
		}
	}

	r.recorder.Event(es, v1.EventTypeNormal, esv1.ReasonUpdated, eventUpdated)
	return nil
}

// updateImmutableSecretMetadata updates the metadata of an immutable secret, and fails if its immutable data/type was changed.
func (r *Reconciler) updateImmutableSecretMetadata(ctx context.Context, existingSecret, updatedSecret *v1.Secret, fqdn string) error {
	// check if the metadata was changed
	metadataChanged := !equality.Semantic.DeepEqual(existingSecret.ObjectMeta, updatedSecret.ObjectMeta)

	// check if the immutable data/type was changed
	var dataChanged bool
	if metadataChanged {
		// update the `existingSecret` object with the metadata from `updatedSecret`
		// this lets us compare the objects to see if the immutable data/type was changed
		existingSecret.ObjectMeta = *updatedSecret.ObjectMeta.DeepCopy()
		dataChanged = !equality.Semantic.DeepEqual(existingSecret, updatedSecret)

		// because we use labels and annotations to keep track of the secret,
		// we need to update the metadata, regardless of if the immutable data was changed
		// NOTE: we are using the `existingSecret` object here, as we ONLY want to update the metadata,
		//       and we previously copied the metadata from the `updatedSecret` object
		if err := r.Update(ctx, existingSecret, client.FieldOwner(fqdn)); err != nil {
			// if we get a conflict, we should return early to requeue immediately
			// note, we don't wrap this error so we can handle it in the caller
			if apierrors.IsConflict(err) {
				return err
			}
			return ctrlutil.Safe(fmt.Errorf(errUpdate, existingSecret.Name, err))
		}
	} else {
		// we know there was some change in the secret (or we would have returned early)
		// we know the metadata was NOT changed (metadataChanged == false)
		// so, the only thing that could have changed is the immutable data/type fields
		dataChanged = true
	}

	// if the immutable data was changed, we should return an error
	if dataChanged {
		return ctrlutil.Safe(fmt.Errorf(errUpdate, existingSecret.Name, ErrSecretImmutable))
	}
	return nil
}

// getManagedDataKeys returns the list of data keys in a secret which are managed by a specified owner.
func getManagedDataKeys(secret *v1.Secret, fieldOwner string) ([]string, error) {
	return getManagedFieldKeys(secret, fieldOwner, func(fields map[string]any) []string {
		dataFields := fields["f:data"]
		if dataFields == nil {
			return nil
		}
		df, ok := dataFields.(map[string]any)
		if !ok {
			return nil
		}

		return slices.Collect(maps.Keys(df))
	})
}

func getManagedFieldKeys(
	secret *v1.Secret,
	fieldOwner string,
	process func(fields map[string]any) []string,
) ([]string, error) {
	fqdn := fqdnFor(fieldOwner)
	var keys []string
	for _, v := range secret.ObjectMeta.ManagedFields {
		if v.Manager != fqdn {
			continue
		}
		fields := make(map[string]any)
		err := json.Unmarshal(v.FieldsV1.Raw, &fields)
		if err != nil {
			return nil, fmt.Errorf("error unmarshaling managed fields: %w", err)
		}
		for _, key := range process(fields) {
			if key == "." {
				continue
			}
			keys = append(keys, strings.TrimPrefix(key, "f:"))
		}
	}
	return keys, nil
}

// findAllReferencedSources iterates over all (cluster) secretStore references in the externalSecret spec,
// fetches the relevant store references for further processing in shouldSkipUnmanagedStore.
func findAllReferencedSources(es *esv1.ExternalSecret) ([]esv1.SecretStoreRef, []esv1.GeneratorRef) {
	var storeList []esv1.SecretStoreRef
	var generatorList []esv1.GeneratorRef

	if es.Spec.SecretStoreRef.Name != "" {
		storeList = append(storeList, es.Spec.SecretStoreRef)
	}

	for _, ref := range es.Spec.Data {
		if ref.SourceRef == nil {
			continue
		}
		if ref.SourceRef.SecretStoreRef.Name != "" {
			storeList = append(storeList, ref.SourceRef.SecretStoreRef)
		}
		// Technically there is generatorRef here in StoreSourceRef in v1, though it is deprecated
		if ref.SourceRef.GeneratorRef != nil {
			generatorList = append(generatorList, *ref.SourceRef.GeneratorRef)
		}
	}

	for _, ref := range es.Spec.DataFrom {
		if ref.SourceRef != nil && ref.SourceRef.SecretStoreRef != nil {
			storeList = append(storeList, *ref.SourceRef.SecretStoreRef)
		}

		// verify that generator's controllerClass matches
		if ref.SourceRef != nil && ref.SourceRef.GeneratorRef != nil {
			generatorList = append(generatorList, *ref.SourceRef.GeneratorRef)
		}
	}
	return storeList, generatorList
}

// shouldSkipUnmanagedStore fetches the store references and evaluates whether they should be processed
// based on controller configuration
// Returns true if any storeRef points to store with a non-managed store (not matching controllerClass or disabled clustercontroller).
func shouldSkipUnmanagedStore(ctx context.Context, namespace string, r *Reconciler, es *esv1.ExternalSecret) (bool, error) {
	storeList, generatorList := findAllReferencedSources(es)

	for _, ref := range storeList {
		skip, err := shouldSkipStoreRef(ctx, namespace, r, ref)
		if err != nil || skip {
			return skip, err
		}
	}

	for _, ref := range generatorList {
		skip, err := shouldSkipGeneratorRef(ctx, namespace, r, &ref)
		if err != nil || skip {
			return skip, err
		}
	}
	return false, nil
}

func shouldSkipStoreRef(ctx context.Context, namespace string, r *Reconciler, ref esv1.SecretStoreRef) (bool, error) {
	var store esv1.GenericStore
	lookupNamespace := namespace

	switch ref.Kind {
	case esv1.SecretStoreKind, "":
		store = &esv1.SecretStore{}
	case esv1.ClusterSecretStoreKind:
		if !r.ClusterSecretStoreEnabled {
			return true, nil
		}
		store = &esv1.ClusterSecretStore{}
		lookupNamespace = ""
	default:
		return false, fmt.Errorf("unsupported secret store kind: %s", ref.Kind)
	}

	err := r.Get(ctx, types.NamespacedName{
		Name:      ref.Name,
		Namespace: lookupNamespace,
	}, store)
	if err != nil {
		// skip non-existent stores
		return false, client.IgnoreNotFound(err)
	}
	class := store.GetSpec().Controller
	return class != "" && class != r.ControllerClass, nil
}

func shouldSkipGeneratorRef(ctx context.Context, namespace string, r *Reconciler, ref *esv1.GeneratorRef) (bool, error) {
	_, obj, err := resolvers.GeneratorRef(ctx, r.Client, r.Scheme, namespace, ref)
	if err != nil {
		if apierrors.IsNotFound(err) {
			// skip non-existent generators
			return false, nil
		}
		if errors.Is(err, resolvers.ErrUnableToGetGenerator) {
			// skip generators that we can't get (e.g. due to being invalid)
			return false, nil
		}
		return false, err
	}
	return shouldSkipGenerator(r, obj)
}

// isWithinSyncWindow reports whether 'at' falls inside the window that opened
// at the most-recent firing of 'sched' before 'at'. robfig's Next() is strictly
// exclusive, so we back up by (duration + 1s) to find that firing.
func isWithinSyncWindow(sched robfigcron.Schedule, duration time.Duration, at time.Time) bool {
	prev := sched.Next(at.Add(-duration - time.Second))
	return !prev.IsZero() && !prev.After(at) && !at.After(prev.Add(duration))
}

// cronParser is the standard 5-field (no-seconds) parser shared across all
// sync-window checks within this controller.
var cronParser = robfigcron.NewParser(
	robfigcron.Minute | robfigcron.Hour | robfigcron.Dom |
		robfigcron.Month | robfigcron.Dow | robfigcron.Descriptor,
)

// isPeriodicRefreshAllowedByWindows returns true when the SyncWindows on 'es'
// collectively permit a periodic refresh at time 'at'.
//
//   - No windows: always allow.
//   - kind=deny: deny when any window is active; allow otherwise.
//   - kind=allow: allow when at least one window is active; deny otherwise.
//
// Windows with an unparseable Schedule are silently ignored (treated as
// inactive) so a typo does not permanently block syncs.
func isPeriodicRefreshAllowedByWindows(es *esv1.ExternalSecret, at time.Time) bool {
	sw := es.Spec.SyncWindows
	if sw == nil || len(sw.Windows) == 0 {
		return true
	}
	anyActive := false
	for _, w := range sw.Windows {
		sched, err := cronParser.Parse(w.Schedule)
		if err != nil {
			// A schedule that fails to parse is skipped rather than aborting the
			// whole evaluation. The kubebuilder pattern marker rejects malformed
			// schedules at admission, so this is a defensive log for any value
			// that slips past validation (e.g. a parser/regex mismatch).
			ctrl.Log.V(1).Info("ignoring unparseable sync window schedule",
				"ExternalSecret", es.Namespace+"/"+es.Name,
				"schedule", w.Schedule,
				"error", err.Error())
			continue
		}
		if isWithinSyncWindow(sched, w.Duration.Duration, at) {
			anyActive = true
			break
		}
	}
	allowed := true
	switch sw.Kind {
	case esv1.SyncWindowDeny:
		allowed = !anyActive
	case esv1.SyncWindowAllow:
		allowed = anyActive
	}
	if !allowed {
		ctrl.Log.V(1).Info("periodic refresh blocked by SyncWindow",
			"ExternalSecret", es.Namespace+"/"+es.Name,
			"kind", sw.Kind)
	}
	return allowed
}

func shouldRefresh(es *esv1.ExternalSecret) bool {
	switch es.Spec.RefreshPolicy {
	case esv1.RefreshPolicyCreatedOnce:
		if es.Status.SyncedResourceVersion == "" || es.Status.RefreshTime.IsZero() {
			return true
		}
		return false

	case esv1.RefreshPolicyOnChange:
		if es.Status.SyncedResourceVersion == "" || es.Status.RefreshTime.IsZero() {
			return true
		}

		return es.Status.SyncedResourceVersion != ctrlutil.GetResourceVersion(es.ObjectMeta)

	case esv1.RefreshPolicyPeriodic:
		return shouldRefreshPeriodic(es)

	default:
		return shouldRefreshPeriodic(es)
	}
}

func shouldRefreshPeriodic(es *esv1.ExternalSecret) bool {
	// if the refresh interval is 0, and we have synced previously, we should not refresh
	if es.Spec.RefreshInterval.Duration <= 0 && es.Status.SyncedResourceVersion != "" {
		return false
	}

	// if the ExternalSecret has been updated, we should refresh
	if es.Status.SyncedResourceVersion != ctrlutil.GetResourceVersion(es.ObjectMeta) {
		return true
	}

	// if the last refresh time is zero, we should refresh
	if es.Status.RefreshTime.IsZero() {
		return true
	}

	now := time.Now()

	// if the last refresh time is in the future, we should refresh
	if es.Status.RefreshTime.Time.After(now) {
		return true
	}

	// if the last refresh time + refresh interval is before now, we should refresh
	if !es.Status.RefreshTime.Add(es.Spec.RefreshInterval.Duration).Before(now) {
		return false
	}

	// check sync windows before triggering a refresh
	return isPeriodicRefreshAllowedByWindows(es, now)
}

// isSecretValid checks if the secret exists, and it's data is consistent with the calculated hash.
func isSecretValid(existingSecret *v1.Secret, es *esv1.ExternalSecret) bool {
	// Secret is always valid with `CreationPolicy=Orphan`
	if es.Spec.Target.CreationPolicy == esv1.CreatePolicyOrphan {
		return true
	}

	if existingSecret.UID == "" {
		return false
	}

	// if the managed label is missing or incorrect, then it's invalid
	if existingSecret.Labels[esv1.LabelManaged] != esv1.LabelManagedValue {
		return false
	}

	// if the data-hash annotation is missing or incorrect, then it's invalid
	// this is how we know if the data has chanced since we last updated the secret
	if existingSecret.Annotations[esv1.AnnotationDataHash] != esutils.ObjectHash(existingSecret.Data) {
		return false
	}

	return true
}

func isGenericTargetValid(existingTarget *unstructured.Unstructured, es *esv1.ExternalSecret) (bool, error) {
	if es.Spec.Target.CreationPolicy == esv1.CreatePolicyOrphan {
		return true, nil
	}

	if existingTarget == nil || existingTarget.GetUID() == "" {
		return false, nil
	}

	if existingTarget.GetLabels()[esv1.LabelManaged] != esv1.LabelManagedValue {
		return false, nil
	}

	hash, err := genericTargetContentHash(existingTarget)
	if err != nil {
		return false, fmt.Errorf("failed to hash target: %w", err)
	}

	if existingTarget.GetAnnotations()[esv1.AnnotationDataHash] != hash {
		return false, nil
	}

	return true, nil
}

// genericTargetContentHash computes a hash over the hashable content of an unstructured object.
// It uses the "spec" field if present, otherwise falls back to "data".
func genericTargetContentHash(obj *unstructured.Unstructured) (string, error) {
	content := obj.Object
	switch {
	case content["spec"] != nil:
		return esutils.ObjectHash(content["spec"]), nil
	case content["data"] != nil:
		return esutils.ObjectHash(content["data"]), nil
	default:
		return "", errors.New("generic target content does not have a spec or data field for content hashing")
	}
}

// SetupWithManager returns a new controller builder that will be started by the provided Manager.
func (r *Reconciler) SetupWithManager(ctx context.Context, mgr ctrl.Manager, opts controller.Options) error {
	r.recorder = mgr.GetEventRecorderFor("external-secrets")
	if r.APIReader == nil {
		r.APIReader = mgr.GetAPIReader()
	}
	// Initialize informer manager only if generic targets are allowed
	if r.AllowGenericTargets && r.informerManager == nil {
		r.informerManager = NewInformerManager(ctx, mgr.GetCache(), r.Client, r.Log.WithName("informer-manager"))
	}

	// index ExternalSecrets based on the target secret name,
	// this lets us quickly find all ExternalSecrets which target a specific Secret
	if err := mgr.GetFieldIndexer().IndexField(ctx, &esv1.ExternalSecret{}, indexESTargetSecretNameField, func(obj client.Object) []string {
		es := obj.(*esv1.ExternalSecret)
		// Don't index generic targets here (they use indexESTargetResourceField)
		if isGenericTarget(es) {
			return nil
		}
		// if the target name is set, use that as the index
		if es.Spec.Target.Name != "" {
			return []string{es.Spec.Target.Name}
		}
		// otherwise, use the ExternalSecret name
		return []string{es.Name}
	}); err != nil {
		return err
	}

	// index ExternalSecrets based on the target resource (GVK + name)
	// this lets us quickly find all ExternalSecrets which target a specific generic resource
	if err := mgr.GetFieldIndexer().IndexField(ctx, &esv1.ExternalSecret{}, indexESTargetResourceField, func(obj client.Object) []string {
		es := obj.(*esv1.ExternalSecret)
		if !r.AllowGenericTargets || !isGenericTarget(es) {
			return nil
		}

		gvk := getTargetGVK(es)
		targetName := getTargetName(es)
		// Index format: "group/version/kind/name"
		return []string{fmt.Sprintf("%s/%s/%s/%s", gvk.Group, gvk.Version, gvk.Kind, targetName)}
	}); err != nil {
		return err
	}

	// predicate function to ignore secret events unless they have the "managed" label
	secretHasESLabel := predicate.NewPredicateFuncs(func(object client.Object) bool {
		value, hasLabel := object.GetLabels()[esv1.LabelManaged]
		return hasLabel && value == esv1.LabelManagedValue
	})

	// filter ExternalSecret updates to avoid requeueing on status-only changes.
	externalSecretPredicate := predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			return shouldEnqueueExternalSecretUpdate(e.ObjectOld, e.ObjectNew)
		},
	}

	// Build the controller
	builder := ctrl.NewControllerManagedBy(mgr).
		WithOptions(opts).
		For(&esv1.ExternalSecret{}, builder.WithPredicates(externalSecretPredicate)).
		// we cant use Owns(), as we don't set ownerReferences when the creationPolicy is not Owner.
		// we use WatchesMetadata() to reduce memory usage, as otherwise we have to process full secret objects.
		WatchesMetadata(
			&v1.Secret{},
			handler.EnqueueRequestsFromMapFunc(r.findObjectsForSecret),
			builder.WithPredicates(predicate.ResourceVersionChangedPredicate{}, secretHasESLabel),
		)

	// Watch generic targets dynamically via the informer manager
	// Only add this watch source if the feature is enabled
	if r.AllowGenericTargets {
		builder = builder.WatchesRawSource(r.informerManager.Source())
	}

	return builder.Complete(r)
}

// shouldEnqueueExternalSecretUpdate returns true for spec/metadata updates that can affect reconciliation behavior,
// while ignoring status-only updates.
func shouldEnqueueExternalSecretUpdate(oldObj, newObj client.Object) bool {
	oldES, oldOK := oldObj.(*esv1.ExternalSecret)
	newES, newOK := newObj.(*esv1.ExternalSecret)
	if !oldOK || !newOK {
		return true
	}

	if oldES.GetGeneration() != newES.GetGeneration() {
		return true
	}

	if !equality.Semantic.DeepEqual(oldES.GetLabels(), newES.GetLabels()) {
		return true
	}

	if !equality.Semantic.DeepEqual(oldES.GetAnnotations(), newES.GetAnnotations()) {
		return true
	}

	if !equality.Semantic.DeepEqual(oldES.GetFinalizers(), newES.GetFinalizers()) {
		return true
	}

	oldDeletion := oldES.GetDeletionTimestamp()
	newDeletion := newES.GetDeletionTimestamp()
	if oldDeletion == nil && newDeletion == nil {
		return false
	}
	if oldDeletion == nil || newDeletion == nil {
		return true
	}

	return !oldDeletion.Equal(newDeletion)
}

// rememberStatusUpdate records the resourceVersions replaced by a status update.
// current is the version the update returned. An update that changed nothing
// returns one of the others, which the cache already holds, so it is never recorded.
func (r *Reconciler) rememberStatusUpdate(key types.NamespacedName, current string, versions ...string) {
	versions = slices.DeleteFunc(slices.Compact(versions), func(v string) bool { return v == current })
	if len(versions) == 0 {
		r.supersededVersions.Delete(key)
		return
	}
	r.supersededVersions.Store(key, versions)
}

// isCachedBeforeStatusUpdate reports whether es predates our last status update.
func (r *Reconciler) isCachedBeforeStatusUpdate(es *esv1.ExternalSecret) bool {
	key := types.NamespacedName{Name: es.Name, Namespace: es.Namespace}
	versions, ok := r.supersededVersions.Load(key)
	if !ok {
		return false
	}
	if slices.Contains(versions.([]string), es.ResourceVersion) {
		return true
	}
	r.supersededVersions.Delete(key)
	return false
}

// resolveSecretCacheMismatch optionally uses a direct API read when the partial
// and full secret caches disagree. It returns the secret to continue with,
// whether the caches should still be treated as out of sync, and any read error.
func (r *Reconciler) resolveSecretCacheMismatch(ctx context.Context, key client.ObjectKey, secretPartial *metav1.PartialObjectMetadata, existingSecret *v1.Secret) (*v1.Secret, bool, error) {
	if secretPartial.UID == existingSecret.UID && secretPartial.ResourceVersion == existingSecret.ResourceVersion {
		return existingSecret, false, nil
	}

	if !r.EnableSecretAPIReadOnCacheMismatch {
		return nil, true, nil
	}

	authoritativeSecret := &v1.Secret{}
	secretReader := r.APIReader
	if secretReader == nil {
		secretReader = r.SecretClient
	}

	err := secretReader.Get(ctx, key, authoritativeSecret)
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, false, err
	}

	if secretPartial.UID != authoritativeSecret.UID || secretPartial.ResourceVersion != authoritativeSecret.ResourceVersion {
		return nil, true, nil
	}

	return authoritativeSecret, false, nil
}

func (r *Reconciler) findObjectsForSecret(ctx context.Context, secret client.Object) []reconcile.Request {
	externalSecretsList := &esv1.ExternalSecretList{}
	listOps := &client.ListOptions{
		FieldSelector: fields.OneTermEqualSelector(indexESTargetSecretNameField, secret.GetName()),
		Namespace:     secret.GetNamespace(),
	}
	err := r.List(ctx, externalSecretsList, listOps)
	if err != nil {
		return []reconcile.Request{}
	}

	requests := make([]reconcile.Request, len(externalSecretsList.Items))
	for i := range externalSecretsList.Items {
		requests[i] = reconcile.Request{
			Name:      externalSecretsList.Items[i].GetName(),
			Namespace: externalSecretsList.Items[i].GetNamespace(),
		}
	}
	return requests
}
