/*
Copyright The External Secrets Authors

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

package ibm

import "testing"

func TestIBMStringBytes(t *testing.T) {
	got, err := ibmStringBytes("secret")
	if err != nil {
		t.Fatalf("ibmStringBytes(string) returned error: %v", err)
	}
	if string(got) != "secret" {
		t.Fatalf("ibmStringBytes(string) = %q, want %q", got, "secret")
	}

	for _, value := range []any{42, true, nil, map[string]any{"nested": "value"}} {
		if _, err := ibmStringBytes(value); err == nil {
			t.Errorf("ibmStringBytes(%T) returned nil error, want error", value)
		}
	}
}
