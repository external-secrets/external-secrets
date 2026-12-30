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

package secretserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/DelineaXPM/tss-sdk-go/v3/server"
	"github.com/tidwall/gjson"
	corev1 "k8s.io/api/core/v1"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/external-secrets/external-secrets/runtime/esutils"
	"github.com/external-secrets/external-secrets/runtime/esutils/metadata"
)

const (
	// errMsgNoMatchingSecrets is returned by getSecretByName when a search returns zero results.
	// This preserves backward compatibility with the original error message used
	// before the PushSecret feature was added.
	errMsgNoMatchingSecrets = "unable to retrieve secret at this time"
	// errMsgNotFound is returned when a secret is not found in a specific folder.
	errMsgNotFound = "not found"
	// errMsgAmbiguousName is returned by lookupSecretStrict when a plain name
	// matches multiple secrets across folders and no folder scope is provided.
	errMsgAmbiguousName = "multiple secrets found with the same name across different folders; use the 'folderId:<id>/<name>' key format, a path-based key, or a numeric ID to disambiguate"

	// folderPrefix is the prefix used to encode a folder ID in a remote key.
	// Format: "folderId:<id>/<name>" (e.g. "folderId:73/my-secret").
	folderPrefix = "folderId:"
	// validateSearchText is intentionally unlikely to match a real secret. The
	// Secret Server search call authenticates the client and returns an empty
	// result set when no records match.
	validateSearchText = "external-secrets-validation-check"
	errCreateMetadata  = "folderId and secretTemplateId must be set in metadata to create a secret"
)

// isNotFoundError checks if an error indicates a secret was not found.
// The TSS SDK (v3) returns all errors as plain fmt.Errorf strings with format
// "<StatusCode> <StatusText>: <body>" — no typed/sentinel errors.
//
// This function uses case-insensitive substring matching with explicit exclusions
// for false-positive patterns produced by our own code (e.g. "not found in secret"
// from updateSecret or "not found in secret template" from createSecret) and
// non-404 HTTP errors that happen to contain "not found" in their body.
func isNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())

	// Our own sentinel from getSecretByName / getSecretByNameStrict.
	if strings.Contains(msg, errMsgNoMatchingSecrets) {
		return true
	}

	// SDK HTTP 404 responses start with "404 ".
	if strings.HasPrefix(msg, "404 ") {
		return true
	}

	// Generic "not found" substring — but exclude false positives.
	if strings.Contains(msg, errMsgNotFound) {
		// Patterns like "field X not found in secret" or "field X not found in secret template"
		// are field-level errors, not secret-not-found errors.
		if strings.Contains(msg, "not found in secret") {
			return false
		}
		// Exclude non-404 HTTP errors that happen to contain "not found" in the body
		// (e.g. "401 Unauthorized: user not found"). The SDK formats all HTTP errors
		// as "<StatusCode> <StatusText>: <body>", so any message starting with a
		// 3-digit code followed by a space is an HTTP error.
		if len(msg) >= 4 && msg[3] == ' ' && msg[0] >= '0' && msg[0] <= '9' && msg[1] >= '0' && msg[1] <= '9' && msg[2] >= '0' && msg[2] <= '9' {
			return false // non-404 HTTP error (404 was already handled above)
		}
		return true
	}

	return false
}

// parseFolderPrefix extracts a folder ID and secret name from a key with the
// format "folderId:<id>/<name>".  If the key does not match the prefix format,
// it returns (0, key, false) so callers can fall through to other resolution
// strategies.
func parseFolderPrefix(key string) (folderID int, name string, hasFolderPrefix bool) {
	if !strings.HasPrefix(key, folderPrefix) {
		return 0, key, false
	}

	rest := strings.TrimPrefix(key, folderPrefix) // "<id>/<name>"

	slashIdx := strings.Index(rest, "/") //nolint:modernize // Need index of first slash to separate folder ID from name
	if slashIdx < 0 {
		// "folderId:73" with no slash/name — treat as not having the prefix.
		return 0, key, false
	}

	idStr := rest[:slashIdx]
	secretName := rest[slashIdx+1:]

	id, err := strconv.Atoi(idStr)
	if err != nil || id <= 0 {
		// Non-numeric or non-positive folder ID — treat as not having the prefix.
		return 0, key, false
	}

	if secretName == "" {
		// "folderId:73/" with empty name — treat as not having the prefix.
		return 0, key, false
	}

	return id, secretName, true
}

// PushSecretMetadataSpec contains metadata information for pushing secrets to Delinea Secret Server.
type PushSecretMetadataSpec struct {
	FolderID         int `json:"folderId"`
	SecretTemplateID int `json:"secretTemplateId"`
	// SiteID overrides the site ID from the SecretStore for one secret.
	// +optional
	// +kubebuilder:validation:Minimum=1
	SiteID *int `json:"siteId,omitempty"`
}

type client struct {
	api                     secretAPI
	siteID                  int
	disableSiteIDValidation bool
}

var _ esv1.PushSecretGroupClient = (*client)(nil)

var _ esv1.SecretsClient = &client{}

// GetSecret supports several lookup modes:
//  1. Get the secret using the secret ID in ref.Key (e.g. key: 53974).
//  2. Get the secret using the secret "name" (e.g. key: "secretNameHere").
//     - Secret names must not contain spaces.
//     - If using the secret "name" and multiple secrets are found,
//     the first secret in the array will be the secret returned.
//  3. Get the full secret as a JSON-encoded value by leaving ref.Property empty.
//  4. Get a specific value by using a key from the JSON-formatted secret in
//     Items.0.ItemValue via gjson (supports nested paths like "server.1").
//     If the first field's ItemValue is not valid JSON or the gjson path
//     does not match, fall back to matching ref.Property against each field's
//     Slug or FieldName (useful for multi-field secrets).
func (c *client) GetSecret(ctx context.Context, ref esv1.ExternalSecretDataRemoteRef) ([]byte, error) {
	secret, err := c.getSecret(ctx, ref)
	if err != nil {
		return nil, err
	}
	if len(secret.Fields) == 0 {
		return nil, errors.New("secret contains no fields")
	}
	jsonStr, err := json.Marshal(secret)
	if err != nil {
		return nil, err
	}
	// Intentionally fetch and return the full secret as raw JSON when no specific property is provided.
	// This requires calling the API to retrieve the entire secret object.
	if ref.Property == "" {
		return jsonStr, nil
	}

	// Primary path: extract ref.Property from the first field's ItemValue via gjson.
	// This preserves backward compatibility with the original single-field JSON blob pattern.
	val := gjson.Get(string(jsonStr), "Items.0.ItemValue")
	if val.Exists() && gjson.Valid(val.String()) {
		out := gjson.Get(val.String(), ref.Property)
		if out.Exists() {
			return []byte(out.String()), nil
		}
	}

	// Fallback: match ref.Property against field Slug or FieldName.
	// This supports multi-field secrets where fields are accessed by name.
	for index := range secret.Fields {
		if secret.Fields[index].Slug == ref.Property || secret.Fields[index].FieldName == ref.Property {
			return []byte(secret.Fields[index].ItemValue), nil
		}
	}

	return nil, esv1.NoSecretError{}
}

// PushSecret creates or updates a secret in Delinea Secret Server.
func (c *client) PushSecret(ctx context.Context, secret *corev1.Secret, data esv1.PushSecretData) error {
	if data.GetRemoteKey() == "" {
		return errors.New("remote key must be defined")
	}

	rawValue, err := esutils.ExtractSecretData(data, secret)
	if err != nil {
		return fmt.Errorf("failed to extract secret data: %w", err)
	}
	value, err := pushValue(rawValue)
	if err != nil {
		return err
	}

	meta, err := pushMetadata(data)
	if err != nil {
		return err
	}

	return c.pushFields(ctx, data.GetRemoteKey(), []pushField{{property: data.GetProperty(), value: value}}, meta)
}

type pushField struct {
	property string
	value    string
}

type folderPushGroup struct {
	meta    PushSecretMetadataSpec
	fields  []pushField
	entries []esv1.PushSecretData
}

// PushSecretGroup creates or updates secrets with all their mapped properties grouped by effective folder.
func (c *client) PushSecretGroup(ctx context.Context, writes []esv1.PushSecretWrite) ([]esv1.PushSecretData, error) {
	if len(writes) == 0 {
		return nil, nil
	}
	key := writes[0].Data.GetRemoteKey()
	if key == "" {
		return nil, errors.New("remote key must be defined")
	}

	groups, err := partitionFolderGroups(key, writes)
	if err != nil {
		return nil, err
	}

	completed := make([]esv1.PushSecretData, 0, len(writes))
	for _, group := range groups {
		if err := c.pushFields(ctx, key, group.fields, group.meta); err != nil {
			return completed, err
		}
		completed = append(completed, group.entries...)
	}
	return completed, nil
}

func partitionFolderGroups(key string, writes []esv1.PushSecretWrite) ([]*folderPushGroup, error) {
	var groups []*folderPushGroup
	byFolder := make(map[int]*folderPushGroup)
	for _, write := range writes {
		if write.Data.GetRemoteKey() != key {
			return nil, fmt.Errorf("mismatched remote key %q in group for %q", write.Data.GetRemoteKey(), key)
		}
		spec, err := pushMetadata(write.Data)
		if err != nil {
			return nil, err
		}
		value, err := pushValue(write.Value)
		if err != nil {
			return nil, err
		}

		group, ok := byFolder[spec.FolderID]
		if !ok {
			group = &folderPushGroup{meta: spec}
			byFolder[spec.FolderID] = group
			groups = append(groups, group)
		} else if err := mergePushMetadata(&group.meta, spec); err != nil {
			return nil, err
		}
		group.fields = append(group.fields, pushField{property: write.Data.GetProperty(), value: value})
		group.entries = append(group.entries, write.Data)
	}
	return groups, nil
}

func mergePushMetadata(dst *PushSecretMetadataSpec, src PushSecretMetadataSpec) error {
	if src.SecretTemplateID != 0 {
		if dst.SecretTemplateID == 0 {
			dst.SecretTemplateID = src.SecretTemplateID
		} else if dst.SecretTemplateID != src.SecretTemplateID {
			return errors.New("conflicting secretTemplateId values for grouped secret push")
		}
	}
	if src.SiteID != nil {
		if dst.SiteID == nil {
			dst.SiteID = src.SiteID
		} else if *dst.SiteID != *src.SiteID {
			return errors.New("conflicting siteId values for grouped secret push")
		}
	}
	return nil
}

func (c *client) pushFields(ctx context.Context, key string, fields []pushField, meta PushSecretMetadataSpec) error {
	existingSecret, err := c.findExistingSecret(ctx, key, meta.FolderID)
	if err != nil {
		if !isNotFoundError(err) {
			return fmt.Errorf("failed to get secret: %w", err)
		}
		existingSecret = nil
	}

	if existingSecret != nil {
		return c.updateSecret(existingSecret, fields)
	}

	if meta.SecretTemplateID <= 0 || meta.FolderID <= 0 {
		return errors.New(errCreateMetadata)
	}

	siteID, err := c.resolveSiteID(meta.SiteID)
	if err != nil {
		return err
	}

	return c.createSecret(key, fields, meta, siteID)
}

func pushValue(value []byte) (string, error) {
	if !utf8.Valid(value) {
		return "", errors.New("secret value is not valid UTF-8")
	}
	return string(value), nil
}

func pushMetadata(data esv1.PushSecretData) (PushSecretMetadataSpec, error) {
	meta, err := metadata.ParseMetadataParameters[PushSecretMetadataSpec](data.GetMetadata())
	if err != nil {
		return PushSecretMetadataSpec{}, fmt.Errorf("failed to parse metadata: %w", err)
	}
	var spec PushSecretMetadataSpec
	if meta != nil {
		spec = meta.Spec
	}
	// The prefix takes precedence so push, delete, and existence checks agree.
	if folderID, _, ok := parseFolderPrefix(data.GetRemoteKey()); ok {
		spec.FolderID = folderID
	}
	return spec, nil
}

func (c *client) resolveSiteID(metadataSiteID *int) (int, error) {
	if metadataSiteID != nil {
		if *metadataSiteID <= 0 {
			return 0, errors.New("siteId must be greater than zero")
		}
		return *metadataSiteID, nil
	}

	if c.siteID > 0 || c.disableSiteIDValidation {
		return c.siteID, nil
	}

	return 0, errors.New("siteId must be set in PushSecret metadata or SecretStore configuration")
}

// updateSecret updates an existing secret in Delinea Secret Server.
func (c *client) updateSecret(secret *server.Secret, fields []pushField) error {
	for _, f := range fields {
		if f.property == "" {
			// If property is empty, put the JSON value in the first field, matching GetSecretMap logic.
			if len(secret.Fields) == 0 {
				return errors.New("secret has no fields to update")
			}
			secret.Fields[0].ItemValue = f.value
			continue
		}
		found := false
		for i, sf := range secret.Fields {
			if sf.Slug == f.property || sf.FieldName == f.property {
				secret.Fields[i].ItemValue = f.value
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("field %s not found in secret", f.property)
		}
	}

	_, err := c.api.UpdateSecret(*secret)
	if err != nil {
		return fmt.Errorf("failed to update secret: %w", err)
	}
	return nil
}

// createSecret creates a new secret in Delinea Secret Server.
func (c *client) createSecret(name string, fields []pushField, meta PushSecretMetadataSpec, siteID int) error {
	template, err := c.api.SecretTemplate(meta.SecretTemplateID)
	if err != nil {
		return fmt.Errorf("failed to get secret template: %w", err)
	}

	normalizedName, err := normalizeCreateSecretName(name)
	if err != nil {
		return err
	}

	secretFields, err := buildCreateFields(template, fields, meta.SecretTemplateID)
	if err != nil {
		return err
	}

	newSecret := server.Secret{
		Name:             normalizedName,
		FolderID:         meta.FolderID,
		SiteID:           siteID,
		SecretTemplateID: meta.SecretTemplateID,
		Fields:           secretFields,
	}

	_, err = c.api.CreateSecret(newSecret)
	if err != nil {
		return fmt.Errorf("failed to create secret: %w", err)
	}
	return nil
}

func normalizeCreateSecretName(name string) (string, error) {
	if strings.HasSuffix(name, "/") {
		return "", fmt.Errorf("invalid secret name %q: name must not be empty or end with a trailing slash", name)
	}

	// Strip the "folderId:<id>/" prefix if present so the secret is created
	// with just the plain name. The folder is already specified in meta.FolderID.
	if _, stripped, ok := parseFolderPrefix(name); ok {
		name = stripped
		// After prefix stripping, the name should be a simple name (no slashes).
		// The folderId format is "folderId:<id>/<name>", not "folderId:<id>/<path>".
		if strings.Contains(name, "/") {
			return "", fmt.Errorf("invalid secret name %q in folderId prefix: name must not contain path separators", name)
		}
	}

	// For path-based keys (e.g. "/Folder/SubFolder/SecretName"), extract the
	// basename. The folder structure is controlled by meta.FolderID.
	normalizedName := strings.TrimPrefix(name, "/")
	if strings.Contains(normalizedName, "/") {
		parts := strings.Split(normalizedName, "/")
		normalizedName = parts[len(parts)-1]
	}
	return normalizedName, nil
}

func buildCreateFields(template *server.SecretTemplate, fields []pushField, templateID int) ([]server.SecretField, error) {
	secretFields := make([]server.SecretField, 0, len(fields))
	fieldPositions := make(map[int]int, len(fields))

	for _, field := range fields {
		fieldID, err := resolveTemplateFieldID(template, field.property)
		if err != nil {
			return nil, err
		}
		// A field name and slug can refer to the same field. Keep the last mapping.
		if position, exists := fieldPositions[fieldID]; exists {
			secretFields[position].ItemValue = field.value
			continue
		}
		fieldPositions[fieldID] = len(secretFields)
		secretFields = append(secretFields, server.SecretField{
			FieldID:   fieldID,
			ItemValue: field.value,
		})
	}

	if missing := missingRequiredTemplateFields(template, secretFields, fieldPositions); len(missing) > 0 {
		return nil, fmt.Errorf("missing required template fields for template %d: %s", templateID, strings.Join(missing, ", "))
	}
	return secretFields, nil
}

func resolveTemplateFieldID(template *server.SecretTemplate, property string) (int, error) {
	if property == "" {
		if len(template.Fields) == 0 {
			return 0, errors.New("secret template has no fields")
		}
		return template.Fields[0].SecretTemplateFieldID, nil
	}
	fieldID, found := findTemplateFieldID(template, property)
	if !found {
		return 0, fmt.Errorf("field %s not found in secret template", property)
	}
	return fieldID, nil
}

func missingRequiredTemplateFields(template *server.SecretTemplate, fields []server.SecretField, positions map[int]int) []string {
	var missing []string
	for _, tf := range template.Fields {
		if !tf.IsRequired {
			continue
		}
		pos, ok := positions[tf.SecretTemplateFieldID]
		if ok && fields[pos].ItemValue != "" {
			continue
		}
		fieldName := tf.Name
		if fieldName == "" {
			fieldName = tf.FieldSlugName
		}
		missing = append(missing, fieldName)
	}
	return missing
}

// DeleteSecret deletes a secret in Delinea Secret Server.
func (c *client) DeleteSecret(_ context.Context, ref esv1.PushSecretRemoteRef) error {
	secret, err := c.lookupSecretStrict(ref.GetRemoteKey())
	if err != nil {
		// If already deleted/not found, ignore
		if isNotFoundError(err) {
			return nil
		}
		return fmt.Errorf("failed to get secret for deletion: %w", err)
	}

	err = c.api.DeleteSecret(secret.ID)
	if err != nil {
		return fmt.Errorf("failed to delete secret: %w", err)
	}
	return nil
}

// SecretExists checks if a secret exists in Delinea Secret Server.
func (c *client) SecretExists(_ context.Context, ref esv1.PushSecretRemoteRef) (bool, error) {
	_, err := c.lookupSecretStrict(ref.GetRemoteKey())
	if err != nil {
		if isNotFoundError(err) {
			return false, nil
		}
		return false, fmt.Errorf("failed to check if secret exists: %w", err)
	}
	return true, nil
}

func (c *client) Validate() (esv1.ValidationResult, error) {
	if c.api == nil {
		return esv1.ValidationResultError, errors.New("secret server API client is not initialized")
	}
	if _, err := c.api.Secrets(validateSearchText, "Name"); err != nil {
		return esv1.ValidationResultError, fmt.Errorf("failed to validate Secret Server credentials: %w", err)
	}
	return esv1.ValidationResultReady, nil
}

// GetSecretMap retrieves the secret referenced by ref from the Secret Server API
// and returns it as a map of byte slices.
func (c *client) GetSecretMap(ctx context.Context, ref esv1.ExternalSecretDataRemoteRef) (map[string][]byte, error) {
	// When a property is requested, GetSecret already fetches the secret and
	// applies its own empty-fields guard, so resolve it here and avoid the
	// second round-trip a separate getSecret call would incur.
	if ref.Property != "" {
		value, err := c.GetSecret(ctx, ref)
		if err != nil {
			return nil, err
		}
		if data, ok, err := jsonObjectToByteMap(string(value)); ok || err != nil {
			return data, err
		}
		return map[string][]byte{ref.Property: value}, nil
	}

	secret, err := c.getSecret(ctx, ref)
	if err != nil {
		return nil, err
	}
	// Ensure secret has fields before indexing into them
	if len(secret.Fields) == 0 {
		return nil, errors.New("secret contains no fields")
	}

	if data, ok, err := jsonObjectToByteMap(secret.Fields[0].ItemValue); ok || err != nil {
		return data, err
	}

	return fieldsToByteMap(secret.Fields)
}

func jsonObjectToByteMap(value string) (map[string][]byte, bool, error) {
	trimmed := strings.TrimSpace(value)
	// Require a valid JSON object: gating on validity (not just a leading "{")
	// means a value that merely starts with "{" but is not valid JSON falls
	// through to the plain-text/field-map path instead of hard-failing, so the
	// json.Unmarshal error below is effectively defensive only.
	if !strings.HasPrefix(trimmed, "{") || !gjson.Valid(trimmed) {
		return nil, false, nil
	}

	secretData := make(map[string]any)
	err := json.Unmarshal([]byte(value), &secretData)
	if err != nil {
		// Do not return the raw error as json.Unmarshal errors may contain
		// sensitive secret data in the error message
		return nil, true, errors.New("failed to unmarshal secret: invalid JSON format")
	}

	data := make(map[string][]byte)
	for k := range secretData {
		data[k], err = esutils.GetByteValueFromMap(secretData, k)
		if err != nil {
			return nil, true, err
		}
	}
	return data, true, nil
}

func fieldsToByteMap(fields []server.SecretField) (map[string][]byte, error) {
	data := make(map[string][]byte, len(fields))
	for _, field := range fields {
		key := field.Slug
		if key == "" {
			key = field.FieldName
		}
		if key == "" && field.FieldID > 0 {
			key = strconv.Itoa(field.FieldID)
		}
		if key == "" {
			return nil, errors.New("secret field has no slug, field name, or field ID")
		}
		data[key] = []byte(field.ItemValue)
	}
	return data, nil
}

// GetAllSecrets is not supported. The tss-sdk-go v3 SDK search is hard-capped
// at 30 results with no pagination, no tag filtering, and no folder enumeration.
func (c *client) GetAllSecrets(_ context.Context, _ esv1.ExternalSecretFind) (map[string][]byte, error) {
	return nil, errors.New("getting all secrets is not supported by Delinea Secret Server")
}

func (c *client) Close(context.Context) error {
	return nil
}

// getSecret retrieves the secret referenced by ref from the Secret Server API.
func (c *client) getSecret(_ context.Context, ref esv1.ExternalSecretDataRemoteRef) (*server.Secret, error) {
	if ref.Version != "" {
		return nil, errors.New("specifying a version is not supported")
	}

	return c.lookupSecret(ref.Key, 0)
}

// findExistingSecret looks up a secret for PushSecret's find-or-create logic.
// Unlike getSecret (used for reads), this refuses ambiguous plain-name matches
// when no folder scope is available, matching the safety behavior of DeleteSecret
// and SecretExists.
func (c *client) findExistingSecret(_ context.Context, key string, folderID int) (*server.Secret, error) {
	// When a folder scope is available (either from prefix or metadata),
	// the lookup is unambiguous — use the regular (non-strict) resolver.
	if folderID > 0 {
		return c.lookupSecret(key, folderID)
	}
	// No folder scope: use strict lookup to reject ambiguous plain names.
	return c.lookupSecretStrict(key)
}

// lookupSecret resolves a secret by path ("/..."), numeric ID, folder-scoped
// name ("folderId:<id>/<name>"), or plain name.
// The folderID scopes name-based lookups (0 = any folder).  A folder prefix
// encoded in the key takes precedence over the folderID argument.
func (c *client) lookupSecret(key string, folderID int) (*server.Secret, error) {
	// 1. Folder-scoped prefix: "folderId:<id>/<name>" — override folderID and
	//    resolve by name within the specified folder.
	if prefixFolderID, name, ok := parseFolderPrefix(key); ok {
		return c.getSecretByName(name, prefixFolderID)
	}

	// 2. Path-based key: fully qualified, no disambiguation needed.
	if strings.HasPrefix(key, "/") {
		return c.api.SecretByPath(key)
	}

	// 3. Numeric key: treat as ID first; fall back to name-based lookup so that
	//    secrets whose name happens to be a numeric string can still be resolved.
	if id, err := strconv.Atoi(key); err == nil {
		secret, err := c.api.Secret(id)
		if err == nil && secret != nil {
			return secret, nil
		}
		if !isNotFoundError(err) {
			return nil, err
		}
	}

	return c.getSecretByName(key, folderID)
}

// lookupSecretStrict resolves a secret like lookupSecret but refuses to
// silently pick the first match when a plain name (no folderId prefix, no
// path, no numeric ID) matches more than one secret across folders.
// This is used by destructive operations (DeleteSecret) and existence checks
// (SecretExists) that must not accidentally act on the wrong secret.
func (c *client) lookupSecretStrict(key string) (*server.Secret, error) {
	// 1. Folder-scoped prefix: unambiguous — delegate directly.
	if prefixFolderID, name, ok := parseFolderPrefix(key); ok {
		return c.getSecretByName(name, prefixFolderID)
	}

	// 2. Path-based key: unambiguous.
	if strings.HasPrefix(key, "/") {
		return c.api.SecretByPath(key)
	}

	// 3. Numeric key: try as ID first; fall back to name-based lookup.
	if id, err := strconv.Atoi(key); err == nil {
		secret, err := c.api.Secret(id)
		if err == nil && secret != nil {
			return secret, nil
		}
		if !isNotFoundError(err) {
			return nil, err
		}
	}

	// 4. Plain name: reject if ambiguous (multiple matches without folder scope).
	return c.getSecretByNameStrict(key)
}

// getSecretByNameStrict searches for a secret by name and returns an error if
// multiple secrets share the same name across different folders.
func (c *client) getSecretByNameStrict(name string) (*server.Secret, error) {
	secrets, err := c.api.Secrets(name, "Name")
	if err != nil {
		return nil, err
	}
	if len(secrets) == 0 {
		return nil, errors.New(errMsgNoMatchingSecrets)
	}
	if len(secrets) > 1 {
		return nil, errors.New(errMsgAmbiguousName)
	}
	return &secrets[0], nil
}

func (c *client) getSecretByName(name string, folderID int) (*server.Secret, error) {
	secrets, err := c.api.Secrets(name, "Name")
	if err != nil {
		return nil, err
	}
	if len(secrets) == 0 {
		return nil, errors.New(errMsgNoMatchingSecrets)
	}

	// No folder constraint: return the first match.
	if folderID == 0 {
		return &secrets[0], nil
	}

	// Find the first secret matching the requested folder.
	for i, s := range secrets {
		if s.FolderID == folderID {
			return &secrets[i], nil
		}
	}
	return nil, errors.New(errMsgNotFound)
}

func findTemplateFieldID(template *server.SecretTemplate, property string) (int, bool) {
	fieldID, found := template.FieldSlugToId(property)
	if found {
		return fieldID, true
	}

	// fallback check if they used name instead of slug
	for _, f := range template.Fields {
		if f.Name == property || f.FieldSlugName == property {
			return f.SecretTemplateFieldID, true
		}
	}

	return 0, false
}
