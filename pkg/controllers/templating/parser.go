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

// Package templating provides functionality for templating secret data.
package templating

import (
	"crypto/sha3"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const fieldOwnerTemplate = "externalsecrets.external-secrets.io/%v"
const fieldOwnerTemplateSha = "externalsecrets.external-secrets.io/sha3/%x"

// GetManagedDataKeys returns the data keys of a Secret that the given field owner manages.
func GetManagedDataKeys(obj metav1.Object, fieldOwner string) ([]string, error) {
	return getManagedFieldKeys(obj, fieldOwner, func(fields map[string]any) []string {
		dataFields, _ := fields["f:data"].(map[string]any)
		return slices.Collect(maps.Keys(dataFields))
	})
}

// GetManagedAnnotationKeys returns the keys of the annotations managed by the given field owner.
func GetManagedAnnotationKeys(obj metav1.Object, fieldOwner string) ([]string, error) {
	return getManagedFieldKeys(obj, fieldOwner, func(fields map[string]any) []string {
		metadataFields, exists := fields["f:metadata"]
		if !exists {
			return nil
		}
		mf, ok := metadataFields.(map[string]any)
		if !ok {
			return nil
		}
		annotationFields, exists := mf["f:annotations"]
		if !exists {
			return nil
		}
		af, ok := annotationFields.(map[string]any)
		if !ok {
			return nil
		}
		var keys []string
		for k := range af {
			keys = append(keys, k)
		}
		return keys
	})
}

// GetManagedLabelKeys returns the keys of labels that are managed by the given field owner.
// It checks the ManagedFields of the object for entries with the specified field owner
// and extracts the keys of the labels from the fields managed by that owner.
func GetManagedLabelKeys(obj metav1.Object, fieldOwner string) ([]string, error) {
	return getManagedFieldKeys(obj, fieldOwner, func(fields map[string]any) []string {
		metadataFields, exists := fields["f:metadata"]
		if !exists {
			return nil
		}
		mf, ok := metadataFields.(map[string]any)
		if !ok {
			return nil
		}
		labelFields, exists := mf["f:labels"]
		if !exists {
			return nil
		}
		lf, ok := labelFields.(map[string]any)
		if !ok {
			return nil
		}
		var keys []string
		for k := range lf {
			keys = append(keys, k)
		}
		return keys
	})
}

// FieldOwner returns the field manager name ESO writes under for the named resource. Readers
// of managedFields and writers must agree on this string exactly, so it is derived in one
// place here; deriving it separately is what let the two drift apart.
func FieldOwner(name string) string {
	// If the name is just too big, use the SHA3 hash of the name
	// Done this way for backwards compatibility thus avoiding breaking changes
	fqdn := fmt.Sprintf(fieldOwnerTemplate, name)
	if len(fqdn) > 63 {
		fqdn = fmt.Sprintf(fieldOwnerTemplateSha, sha3.Sum224([]byte(name)))
	}
	return fqdn
}

// ClearOwnedMetadata removes from labels and annotations the keys the named owner set on a
// previous write, read from the object's managedFields. Keys owned by anything else are left
// alone. Callers merge what they render now over the result, so a key the owner has stopped
// rendering disappears instead of surviving in the live object forever.
func ClearOwnedMetadata(obj metav1.Object, owner string, labels, annotations map[string]string) error {
	labelKeys, err := GetManagedLabelKeys(obj, owner)
	if err != nil {
		return err
	}
	for _, key := range labelKeys {
		delete(labels, key)
	}

	annotationKeys, err := GetManagedAnnotationKeys(obj, owner)
	if err != nil {
		return err
	}
	for _, key := range annotationKeys {
		delete(annotations, key)
	}

	return nil
}

func getManagedFieldKeys(
	obj metav1.Object,
	fieldOwner string,
	process func(fields map[string]any) []string,
) ([]string, error) {
	fqdn := FieldOwner(fieldOwner)
	var keys []string
	for _, v := range obj.GetManagedFields() {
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
