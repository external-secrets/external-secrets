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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"

	v1 "k8s.io/api/core/v1"
	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	genv1alpha1 "github.com/external-secrets/external-secrets/apis/generators/v1alpha1"
	"github.com/external-secrets/external-secrets/pkg/controllers/secretstore"
	"github.com/external-secrets/external-secrets/pkg/controllers/templating"
	ctrlutil "github.com/external-secrets/external-secrets/pkg/controllers/util"
	"github.com/external-secrets/external-secrets/runtime/decoding"
	"github.com/external-secrets/external-secrets/runtime/esutils"
	"github.com/external-secrets/external-secrets/runtime/esutils/resolvers"
	"github.com/external-secrets/external-secrets/runtime/statemanager"
	"github.com/external-secrets/external-secrets/runtime/template/v2/render"

	// Loading registered generators.
	_ "github.com/external-secrets/external-secrets/pkg/register"
)

// evaluated is what one reconcile fetched and evaluated for its target.
type evaluated struct {
	providerData map[string][]byte // what the providers returned, after the rewrites
	// What the templates wrote. All three are nil when no template rendered.
	data        map[string][]byte
	labels      map[string]string
	annotations map[string]string
	// What the templates of a Manifest target wrote, in template order.
	manifest render.TemplatedManifest
	loaded   *templating.Loaded // names the template of a value that Build cannot place
}

// evaluate fetches the provider data of an ExternalSecret, then evaluates its rewrites and
// the templates of spec in one session. A nil spec renders no template. A failure to load or
// to render a template wraps errTemplate.
func (r *Reconciler) evaluate(ctx context.Context, externalSecret *esv1.ExternalSecret, spec *templating.Spec) (out *evaluated, err error) {
	// We MUST NOT create multiple instances of a provider client (mostly due to limitations with GCP)
	// Clientmanager keeps track of the client instances
	// that are created during the fetching process and closes clients
	// if needed.
	mgr := secretstore.NewManager(r.Client, r.ControllerClass, r.EnableFloodGate)
	defer func() {
		_ = mgr.Close(ctx)
	}()

	// statemanager takes care of managing the state of the generators.
	// Since ExternalSecrets can have multiple generators, we need to keep track of the state of each generator
	// and if one fails we need to rollback all generated values from this iteration.
	var genState *statemanager.Manager
	if r.EnableGeneratorState {
		genState = statemanager.New(ctx, r.Client, r.Scheme, externalSecret.Namespace, externalSecret)
		defer func() {
			// NoSecretErr does not make sense for the generator state.
			// A generator is expected to always generate a secret.
			// If it doesn't, it should return an error.
			// If the error is NoSecretErr, we should commit the generator state.
			if err != nil && !errors.Is(err, esv1.NoSecretErr) {
				if rollBackErr := genState.Rollback(); rollBackErr != nil {
					r.Log.Error(rollBackErr, "error rolling back generator state")
				}
				return
			}
			if commitErr := genState.Commit(); commitErr != nil {
				r.Log.Error(commitErr, "error committing generator state")
				// At this point the original error can only be a NoSecretErr
				// but we should return the commit error here as it's more important.
				err = commitErr
			}
		}()
	}
	// Every provider and generator call comes first, so that the session never waits for one.
	entries, data, err := r.fetch(ctx, externalSecret, mgr, genState)
	if err != nil {
		return nil, err
	}

	// The template texts are read before the session opens: a session waits for no API call.
	// A failure counts only once templates must render, further down.
	var loaded *templating.Loaded
	var loadErr error
	if spec != nil {
		loaded, loadErr = templating.Load(ctx, templating.KubeReader{Client: r.Client}, *spec)
	}

	// One session evaluates the rewrites of every entry, then the templates. It closes before
	// the deferred function above runs: the generator state is committed after the session,
	// and a failing rewrite or template rolls the generated values back.
	session := r.Renderer.Open(ctx)
	defer session.Close()
	providerData := make(map[string][]byte)
	for _, entry := range entries {
		remoteRef := externalSecret.Spec.DataFrom[entry.index]
		secretMap, err := r.rewrite(session, remoteRef, entry.secretMap)
		if failed, ok := errors.AsType[*render.TemplateError](err); ok {
			// The session failed on a rewrite: its code and its place in the spec are public.
			path := fmt.Sprintf("spec.dataFrom[%d].rewrite", entry.index)
			if failed.Index >= 0 {
				path += fmt.Sprintf("[%d]", failed.Index)
			}
			return nil, fmt.Errorf("%w: %w", errTemplate, ctrlutil.Safe(&templating.Error{Code: failed.Code, Path: path}))
		}
		if err != nil {
			return nil, dataFromError(entry.index, remoteRef, err)
		}
		providerData = esutils.MergeByteMap(providerData, secretMap)
	}
	out = &evaluated{providerData: esutils.MergeByteMap(providerData, data)}

	// Without provider data, deletionPolicy Delete and Retain end the reconcile before any
	// template renders, so a template that fails then must not keep the target alive.
	policy := externalSecret.Spec.Target.DeletionPolicy
	if spec == nil || (len(out.providerData) == 0 && (policy == esv1.DeletionPolicyDelete || policy == esv1.DeletionPolicyRetain)) {
		return out, nil
	}
	if loadErr != nil {
		return nil, fmt.Errorf("%w: %w", errTemplate, loadErr)
	}
	out.loaded = loaded
	if err := r.renderTemplates(session, externalSecret, spec.Manifest, out); err != nil {
		return nil, err
	}
	return out, nil
}

// renderTemplates evaluates the templates that out holds over its provider data, and stores
// in out what they wrote. A failure wraps errTemplate.
func (r *Reconciler) renderTemplates(session render.Session, externalSecret *esv1.ExternalSecret, manifest bool, out *evaluated) (err error) {
	templates := out.loaded.Templates()
	// No template means no call, and a session without a call takes no slot.
	if len(templates) == 0 {
		return nil
	}

	log := r.Log.WithValues("ExternalSecret", client.ObjectKeyFromObject(externalSecret))
	log.V(1).Info("template render started")
	defer log.V(1).Info("template render finished")
	if manifest {
		out.manifest, err = session.RenderManifest(out.providerData, templates)
	} else {
		out.data, out.labels, out.annotations, err = session.RenderSecret(out.providerData, templates)
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errTemplate, out.loaded.Explain(err))
	}
	return nil
}

// secretTemplates returns the template part of the spec of a Secret target, or nil when this
// reconcile writes nothing that a template could change.
func (r *Reconciler) secretTemplates(es *esv1.ExternalSecret, existingSecret *v1.Secret) *templating.Spec {
	exists := existingSecret.UID != ""
	switch {
	case es.Spec.Target.CreationPolicy == esv1.CreatePolicyNone, // no Secret is written
		es.Spec.Target.CreationPolicy == esv1.CreatePolicyMerge && !exists, // nothing to merge into
		es.Spec.Target.Immutable && exists:                                 // an immutable Secret keeps its content
		return nil
	}
	return &templating.Spec{
		Template: es.Spec.Target.Template, Namespace: es.Namespace, Path: "spec.target.template",
		LeftDelim: r.TemplateLeftDelimiter, RightDelim: r.TemplateRightDelimiter,
	}
}

// fetchedEntry is what one dataFrom entry returned, as the provider or the generator gave it.
type fetchedEntry struct {
	index     int // position in spec.dataFrom
	secretMap map[string][]byte
}

// fetch calls the providers and the generators for every dataFrom and data entry. It returns
// one secret map per dataFrom entry that returned one, and the values of the data entries.
func (r *Reconciler) fetch(ctx context.Context, externalSecret *esv1.ExternalSecret, mgr *secretstore.Manager, genState *statemanager.Manager) ([]fetchedEntry, map[string][]byte, error) {
	var entries []fetchedEntry
	for i, remoteRef := range externalSecret.Spec.DataFrom {
		var secretMap map[string][]byte
		var err error
		switch {
		case remoteRef.Find != nil:
			secretMap, err = r.handleFindAllSecrets(ctx, externalSecret, remoteRef, mgr, genState, i)
		case remoteRef.Extract != nil:
			secretMap, err = r.handleExtractSecrets(ctx, externalSecret, remoteRef, mgr, genState, i)
		case remoteRef.SourceRef != nil && remoteRef.SourceRef.GeneratorRef != nil:
			secretMap, err = r.handleGenerateSecrets(ctx, externalSecret.Namespace, remoteRef, i, genState)
		}
		if errors.Is(err, esv1.NoSecretErr) && externalSecret.Spec.Target.DeletionPolicy != esv1.DeletionPolicyRetain {
			r.recorder.Eventf(externalSecret, v1.EventTypeNormal, esv1.ReasonMissingProviderSecret, eventMissingProviderSecret, i)
			continue
		}
		if err != nil {
			return nil, nil, dataFromError(i, remoteRef, err)
		}
		entries = append(entries, fetchedEntry{index: i, secretMap: secretMap})
	}

	data := make(map[string][]byte)
	for i, secretRef := range externalSecret.Spec.Data {
		err := r.handleSecretData(ctx, externalSecret, secretRef, data, mgr)
		if errors.Is(err, esv1.NoSecretErr) && externalSecret.Spec.Target.DeletionPolicy != esv1.DeletionPolicyRetain {
			r.recorder.Eventf(externalSecret, v1.EventTypeNormal, esv1.ReasonMissingProviderSecret, eventMissingProviderSecretKey, i, secretRef.RemoteRef.Key)
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("error processing spec.data[%d] (key: %s), err: %w", i, secretRef.RemoteRef.Key, err)
		}
	}
	return entries, data, nil
}

// dataFromError names the dataFrom entry that an error comes from.
func dataFromError(i int, remoteRef esv1.ExternalSecretDataFromRemoteRef, err error) error {
	switch {
	case remoteRef.Find != nil:
		return fmt.Errorf("error processing spec.dataFrom[%d].find, err: %w", i, err)
	case remoteRef.Extract != nil:
		return fmt.Errorf("error processing spec.dataFrom[%d].extract, err: %w", i, err)
	default:
		return fmt.Errorf("error processing spec.dataFrom[%d].sourceRef.generatorRef, err: %w", i, err)
	}
}

// rewrite sends the rewrites of one fetched entry through the session. It then converts,
// validates and decodes the entry the way its source asks.
func (r *Reconciler) rewrite(session render.Session, remoteRef esv1.ExternalSecretDataFromRemoteRef, secretMap map[string][]byte) (map[string][]byte, error) {
	// A generator has no strategy: what it returns is neither converted nor decoded.
	var fromStore bool
	var conversion esv1.ExternalSecretConversionStrategy
	var decodingStrategy esv1.ExternalSecretDecodingStrategy
	var nullBytes esv1.ExternalSecretNullBytePolicy
	switch {
	case remoteRef.Find != nil:
		fromStore, conversion, decodingStrategy, nullBytes = true, remoteRef.Find.ConversionStrategy, remoteRef.Find.DecodingStrategy, remoteRef.Find.NullBytePolicy
	case remoteRef.Extract != nil:
		fromStore, conversion, decodingStrategy, nullBytes = true, remoteRef.Extract.ConversionStrategy, remoteRef.Extract.DecodingStrategy, remoteRef.Extract.NullBytePolicy
	case remoteRef.SourceRef == nil || remoteRef.SourceRef.GeneratorRef == nil:
		return secretMap, nil
	}

	secretMap, err := esutils.RewriteMap(session, remoteRef.Rewrite, secretMap)
	if err != nil {
		return nil, fmt.Errorf(errRewrite, err)
	}
	if fromStore && len(remoteRef.Rewrite) == 0 {
		secretMap, err = esutils.ConvertKeys(conversion, secretMap)
		if err != nil {
			return nil, fmt.Errorf(errConvert, conversion, err)
		}
	}
	if err := esutils.ValidateKeys(r.Log, secretMap); err != nil {
		return nil, fmt.Errorf(errInvalidKeys, err)
	}
	if !fromStore {
		return secretMap, nil
	}

	secretMap, err = decoding.DecodeMap(decodingStrategy, secretMap)
	if err != nil {
		return nil, fmt.Errorf(errDecode, decodingStrategy, err)
	}
	if err := validateFetchedSecretMap(nullBytes, secretMap); err != nil {
		return nil, err
	}
	return secretMap, nil
}

func (r *Reconciler) handleSecretData(ctx context.Context, externalSecret *esv1.ExternalSecret, secretRef esv1.ExternalSecretData, providerData map[string][]byte, cmgr *secretstore.Manager) error {
	client, err := cmgr.Get(ctx, externalSecret.Spec.SecretStoreRef, externalSecret.Namespace, toStoreGenSourceRef(secretRef.SourceRef))
	if err != nil {
		return err
	}

	// get a single secret from the store
	secretData, err := client.GetSecret(ctx, secretRef.RemoteRef)
	if err != nil {
		return err
	}

	// decode the secret if needed
	secretData, err = decoding.Decode(secretRef.RemoteRef.DecodingStrategy, secretData)
	if err != nil {
		return fmt.Errorf(errDecode, secretRef.RemoteRef.DecodingStrategy, err)
	}
	if err := validateFetchedSecretValue(secretRef.RemoteRef.NullBytePolicy, secretRef.SecretKey, secretData); err != nil {
		return err
	}

	// store the secret data
	providerData[secretRef.SecretKey] = secretData

	return nil
}

func toStoreGenSourceRef(ref *esv1.StoreSourceRef) *esv1.StoreGeneratorSourceRef {
	if ref == nil {
		return nil
	}
	return &esv1.StoreGeneratorSourceRef{
		SecretStoreRef: &ref.SecretStoreRef,
	}
}

func (r *Reconciler) handleGenerateSecrets(
	ctx context.Context,
	namespace string,
	remoteRef esv1.ExternalSecretDataFromRemoteRef,
	i int,
	generatorState *statemanager.Manager,
) (map[string][]byte, error) {
	impl, generatorResource, err := resolvers.GeneratorRef(ctx, r.Client, r.Scheme, namespace, remoteRef.SourceRef.GeneratorRef)
	if err != nil {
		return nil, err
	}
	unmanaged, err := shouldSkipGenerator(r, generatorResource)
	if err != nil {
		return nil, err
	}
	if unmanaged {
		return nil, fmt.Errorf("can not reference unmanaged generator %q", remoteRef.SourceRef.GeneratorRef.Name)
	}
	var latestState *genv1alpha1.GeneratorState
	if generatorState != nil {
		latestState, err = generatorState.GetLatestState(generatorStateKey(i))
		if err != nil {
			return nil, fmt.Errorf("unable to get latest state: %w", err)
		}
	}
	secretMap, newState, err := impl.Generate(ctx, generatorResource, r.Client, namespace)
	if err != nil {
		return nil, fmt.Errorf(errGenerate, err)
	}
	if latestState != nil {
		if generatorState != nil {
			generatorState.EnqueueMoveStateToGC(generatorStateKey(i))
		}
	}
	if generatorState != nil {
		generatorState.EnqueueSetLatest(ctx, generatorStateKey(i), namespace, generatorResource, impl, newState)
	}
	return secretMap, nil
}

// We're using the index of the generator as the key for the generator state
// this is because we can have multiple generators in the same ExternalSecret
// and we need to keep track of the state of each generator.
func generatorStateKey(i int) string {
	return strconv.Itoa(i)
}

func (r *Reconciler) handleExtractSecrets(
	ctx context.Context,
	externalSecret *esv1.ExternalSecret,
	remoteRef esv1.ExternalSecretDataFromRemoteRef,
	cmgr *secretstore.Manager,
	genState *statemanager.Manager,
	i int,
) (map[string][]byte, error) {
	client, err := cmgr.Get(ctx, externalSecret.Spec.SecretStoreRef, externalSecret.Namespace, remoteRef.SourceRef)
	if err != nil {
		return nil, err
	}

	// get multiple secrets from the store
	secretMap, err := client.GetSecretMap(ctx, *remoteRef.Extract)
	if err != nil {
		return nil, err
	}
	if genState != nil {
		genState.EnqueueFlagLatestStateForGC(generatorStateKey(i))
	}
	return secretMap, nil
}

func (r *Reconciler) handleFindAllSecrets(
	ctx context.Context,
	externalSecret *esv1.ExternalSecret,
	remoteRef esv1.ExternalSecretDataFromRemoteRef,
	cmgr *secretstore.Manager,
	genState *statemanager.Manager,
	i int,
) (map[string][]byte, error) {
	client, err := cmgr.Get(ctx, externalSecret.Spec.SecretStoreRef, externalSecret.Namespace, remoteRef.SourceRef)
	if err != nil {
		return nil, err
	}

	// get all secrets from the store that match the selector
	secretMap, err := client.GetAllSecrets(ctx, *remoteRef.Find)
	if err != nil {
		return nil, fmt.Errorf("error getting all secrets: %w", err)
	}

	if genState != nil {
		genState.EnqueueFlagLatestStateForGC(generatorStateKey(i))
	}
	return secretMap, nil
}

func validateFetchedSecretValue(policy esv1.ExternalSecretNullBytePolicy, key string, value []byte) error {
	if policy != esv1.ExternalSecretNullBytePolicyFail || !bytes.Contains(value, []byte{0}) {
		return nil
	}

	return fmt.Errorf(`fetched secret value for key %q contains null bytes; use a text-safe format such as PEM/base64 or leave nullBytePolicy unset for intentional binary data`, key)
}

func validateFetchedSecretMap(policy esv1.ExternalSecretNullBytePolicy, secretMap map[string][]byte) error {
	if policy != esv1.ExternalSecretNullBytePolicyFail {
		return nil
	}

	keys := make([]string, 0, len(secretMap))
	for key := range secretMap {
		keys = append(keys, key)
	}
	slices.Sort(keys)

	for _, key := range keys {
		if err := validateFetchedSecretValue(policy, key, secretMap[key]); err != nil {
			return err
		}
	}

	return nil
}

func shouldSkipGenerator(r *Reconciler, generatorDef *apiextensions.JSON) (bool, error) {
	var genControllerClass genv1alpha1.ControllerClassResource
	err := json.Unmarshal(generatorDef.Raw, &genControllerClass)
	if err != nil {
		return false, err
	}
	var controllerClass = genControllerClass.Spec.ControllerClass
	return controllerClass != "" && controllerClass != r.ControllerClass, nil
}
