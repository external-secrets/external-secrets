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

package vault

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"

	corev1 "k8s.io/api/core/v1"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/external-secrets/external-secrets/runtime/esutils"
	"github.com/external-secrets/external-secrets/runtime/metrics"
)

func (c *client) PushSecret(ctx context.Context, secret *corev1.Secret, data esv1.PushSecretData) error {
	value, err := secretValueToPush(secret, data.GetSecretKey())
	if err != nil {
		return err
	}
	path := c.buildPath(data.GetRemoteKey())
	metaPath, err := c.buildMetadataPath(data.GetRemoteKey())
	if err != nil {
		return err
	}

	// Retrieve the secret map from vault and convert the secret value in string form.
	vaultSecret, err := c.readSecret(ctx, path, "")
	// If error is not of type secret not found, we should error
	if err != nil && !errors.Is(err, esv1.NoSecretError{}) {
		return err
	}

	secretExists := err == nil
	// If the secret exists, we should check if it is managed by external-secrets
	if secretExists {
		upToDate, err := c.checkExistingSecret(ctx, data, vaultSecret, value)
		if err != nil || upToDate {
			return err
		}
	}
	secretVal, upToDate, err := mergeSecretValue(vaultSecret, data.GetProperty(), value)
	if err != nil || upToDate {
		return err
	}
	return c.writeSecret(ctx, path, metaPath, data.GetRemoteKey(), secretVal, secretExists)
}

func secretValueToPush(secret *corev1.Secret, key string) ([]byte, error) {
	if key != "" {
		return secret.Data[key], nil
	}
	// Must convert secret values to string, otherwise data will be sent as base64 to Vault
	secretStringVal := make(map[string]string)
	for k, v := range secret.Data {
		secretStringVal[k] = string(v)
	}
	value, err := esutils.JSONMarshal(secretStringVal)
	if err != nil {
		return nil, fmt.Errorf("failed to serialize secret content as JSON: %w", err)
	}
	return value, nil
}

// checkExistingSecret fails when the secret is not managed by external-secrets, and reports whether it already equals the whole secret to push.
func (c *client) checkExistingSecret(ctx context.Context, data esv1.PushSecretData, vaultSecret map[string]any, value []byte) (bool, error) {
	metadata, err := c.readSecretMetadata(ctx, data.GetRemoteKey(), true)
	if err != nil {
		return false, err
	}
	manager, ok := metadata["managed-by"]
	if !ok || manager != "external-secrets" {
		return false, errors.New("secret not managed by external-secrets")
	}
	// Remove the metadata map to check the reconcile difference
	if c.store.Version == esv1.VaultKVStoreV1 {
		delete(vaultSecret, "custom_metadata")
	}
	// Only compare the entire secret if we're pushing the whole secret (not a single property)
	if data.GetProperty() != "" {
		return false, nil
	}
	// Convert incoming value to map for proper JSON comparison
	incomingSecretMap, err := decodeSecretValue(value)
	if err != nil {
		return false, errors.New("error unmarshalling incoming secret value: invalid JSON format")
	}
	// Compare maps instead of raw bytes to handle JSON field ordering and formatting.
	// Values can be nested objects or arrays, which maps.Equal can't compare (it panics).
	return reflect.DeepEqual(vaultSecret, incomingSecretMap), nil
}

// mergeSecretValue returns the secret to write, and true when the property to push already has the value.
func mergeSecretValue(vaultSecret map[string]any, property string, value []byte) (map[string]any, bool, error) {
	// If a Push of a property only, we should merge and add/update the property
	if property != "" {
		if _, ok := vaultSecret[property]; ok {
			d, ok := vaultSecret[property].(string)
			if !ok {
				return nil, false, fmt.Errorf("error converting %s to string", property)
			}
			// If the property has the same value, don't update the secret
			if bytes.Equal([]byte(d), value) {
				return vaultSecret, true, nil
			}
		}
		secretVal := make(map[string]any)
		maps.Insert(secretVal, maps.All(vaultSecret))
		// Secret got from vault is already on map[string]string format
		secretVal[property] = string(value)
		return secretVal, false, nil
	}
	// Decode like the comparison above, so numbers keep their exact value in Vault.
	secretVal, err := decodeSecretValue(value)
	if err != nil {
		return nil, false, errors.New("error unmarshalling vault secret: invalid JSON format")
	}
	return secretVal, false, nil
}

func (c *client) writeSecret(ctx context.Context, path, metaPath, remoteKey string, secretVal map[string]any, secretExists bool) error {
	label := map[string]any{
		"custom_metadata": map[string]string{
			"managed-by": "external-secrets",
		},
	}
	secretToPush := secretVal
	// Adding custom_metadata to the secret for KV v1
	if c.store.Version == esv1.VaultKVStoreV1 {
		secretToPush["custom_metadata"] = label["custom_metadata"]
	}
	if c.store.Version == esv1.VaultKVStoreV2 {
		secretToPush = map[string]any{
			"data": secretVal,
		}

		// Add CAS options if required
		if c.store.CheckAndSet != nil && c.store.CheckAndSet.Required {
			casVersion, casErr := c.getCASVersion(ctx, remoteKey, secretExists)
			if casErr != nil {
				return fmt.Errorf("failed to get CAS version: %w", casErr)
			}

			secretToPush["options"] = map[string]any{
				"cas": casVersion,
			}
		}
	}
	// Secret metadata should be pushed separately only for KV2
	if c.store.Version == esv1.VaultKVStoreV2 {
		_, err := c.logical.WriteWithContext(ctx, metaPath, label)
		metrics.ObserveAPICall(ProviderHCVault, CallHCVaultWriteSecretData, err)
		if err != nil {
			return err
		}
	}
	// Otherwise, create or update the version.
	_, err := c.logical.WriteWithContext(ctx, path, secretToPush)
	metrics.ObserveAPICall(ProviderHCVault, CallHCVaultWriteSecretData, err)
	return err
}

func (c *client) DeleteSecret(ctx context.Context, remoteRef esv1.PushSecretRemoteRef) error {
	path := c.buildPath(remoteRef.GetRemoteKey())
	metaPath, err := c.buildMetadataPath(remoteRef.GetRemoteKey())
	if err != nil {
		return err
	}
	// Retrieve the secret map from vault and convert the secret value in string form.
	secretVal, err := c.readSecret(ctx, path, "")
	// If error is not of type secret not found, we should error
	if err != nil && errors.Is(err, esv1.NoSecretError{}) {
		return nil
	}
	if err != nil {
		return err
	}
	metadata, err := c.readSecretMetadata(ctx, remoteRef.GetRemoteKey(), true)
	if err != nil {
		return err
	}
	manager, ok := metadata["managed-by"]
	if !ok || manager != "external-secrets" {
		return nil
	}
	return c.deleteManagedSecret(ctx, remoteRef, path, metaPath, secretVal)
}

func (c *client) deleteManagedSecret(ctx context.Context, remoteRef esv1.PushSecretRemoteRef, path, metaPath string, secretVal map[string]any) error {
	// If Push for a Property, we need to delete the property and update the secret
	if remoteRef.GetProperty() != "" {
		delete(secretVal, remoteRef.GetProperty())
		// If the only key left in the remote secret is the reference of the metadata.
		if c.store.Version == esv1.VaultKVStoreV1 && len(secretVal) == 1 {
			delete(secretVal, "custom_metadata")
		}
		if len(secretVal) > 0 {
			secretToPush := secretVal
			if c.store.Version == esv1.VaultKVStoreV2 {
				secretToPush = map[string]any{
					"data": secretVal,
				}
			}
			_, err := c.logical.WriteWithContext(ctx, path, secretToPush)
			metrics.ObserveAPICall(ProviderHCVault, CallHCVaultDeleteSecret, err)
			return err
		}
	}
	_, err := c.logical.DeleteWithContext(ctx, path)
	metrics.ObserveAPICall(ProviderHCVault, CallHCVaultDeleteSecret, err)
	if err != nil {
		return fmt.Errorf("could not delete secret %v: %w", remoteRef.GetRemoteKey(), err)
	}
	if c.store.Version == esv1.VaultKVStoreV2 {
		_, err = c.logical.DeleteWithContext(ctx, metaPath)
		metrics.ObserveAPICall(ProviderHCVault, CallHCVaultDeleteSecret, err)
		if err != nil {
			return fmt.Errorf("could not delete secret metadata %v: %w", remoteRef.GetRemoteKey(), err)
		}
	}
	return nil
}

// getCASVersion retrieves the current version of the secret for check-and-set operations.
// Returns:
//   - 0 for new secrets (CAS version 0 means "create only if doesn't exist")
//   - N for existing secrets (CAS version N means "update only if current version is N")
func (c *client) getCASVersion(ctx context.Context, remoteKey string, secretExists bool) (int, error) {
	// For new secrets, use CAS version 0 (create only if doesn't exist)
	if !secretExists {
		return 0, nil
	}

	// For existing secrets, read the full metadata to get current version
	metaPath, err := c.buildMetadataPath(remoteKey)
	if err != nil {
		return 0, fmt.Errorf("failed to build metadata path: %w", err)
	}

	secret, err := c.logical.ReadWithDataWithContext(ctx, metaPath, nil)
	if err != nil {
		return 0, fmt.Errorf("failed to read metadata: %w", err)
	}

	if secret == nil || secret.Data == nil {
		// If no metadata found for an existing secret, assume this is version 1.
		// This can happen with older secrets that were created before version tracking.
		// Vault KV v2 secrets start at version 1 (not 0) when first created.
		return 1, nil
	}

	return getCurrentVersionFromMetadata(secret.Data)
}

func getCurrentVersionFromMetadata(data map[string]any) (int, error) {
	var err error
	if currentVersion, ok := data["current_version"]; ok {
		switch v := currentVersion.(type) {
		case int:
			return v, nil
		case float64:
			return int(v), nil
		case json.Number:
			if intVal, err := v.Int64(); err == nil {
				return int(intVal), nil
			}
			return 0, fmt.Errorf("failed to convert json.Number to int: %w", err)
		default:
			return 0, fmt.Errorf("unexpected type for current_version: %T", currentVersion)
		}
	}

	// If metadata exists but no current_version found, assume this is version 1.
	// This handles edge cases with legacy secrets or incomplete metadata.
	// Vault KV v2 secrets start at version 1, so this is the safest assumption.
	return 1, nil
}

// decodeSecretValue decodes a whole secret value the same way the Vault API client decodes
// secrets, with numbers as json.Number, so that it can be compared with the secret read from Vault
// and written without losing precision. Callers must not wrap the returned error, since json
// decoding errors may contain sensitive secret data.
func decodeSecretValue(value []byte) (map[string]any, error) {
	var secretMap map[string]any
	dec := json.NewDecoder(bytes.NewReader(value))
	dec.UseNumber()
	if err := dec.Decode(&secretMap); err != nil {
		return nil, err
	}
	// A whole secret must be a JSON object; null would decode to a nil map.
	if secretMap == nil {
		return nil, errors.New("secret value is not a JSON object")
	}
	// Like json.Unmarshal, reject anything after the JSON value.
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after the JSON object")
	}
	return secretMap, nil
}
