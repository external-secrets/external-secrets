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

package webhook

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/external-secrets/external-secrets/runtime/conditional"
)

func TestConditionalReadsKeepNotModifiedError(t *testing.T) {
	const etag = `"v1"`
	tests := map[string]struct {
		jsonPath string
		read     func(context.Context, esv1.SecretsClient, esv1.ExternalSecretDataRemoteRef) error
	}{
		"GetSecret": {
			jsonPath: "$.result.a",
			read: func(ctx context.Context, c esv1.SecretsClient, ref esv1.ExternalSecretDataRemoteRef) error {
				_, err := c.GetSecret(ctx, ref)
				return err
			},
		},
		"GetSecretMap": {
			jsonPath: "$.result",
			read: func(ctx context.Context, c esv1.SecretsClient, ref esv1.ExternalSecretDataRemoteRef) error {
				_, err := c.GetSecretMap(ctx, ref)
				return err
			},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("If-None-Match") == etag {
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.Header().Set("ETag", etag)
				_, _ = w.Write([]byte(`{"result":{"a":"b"}}`))
			}))
			defer server.Close()

			store := makeClusterSecretStore(server.URL, args{JSONPath: tt.jsonPath})
			store.UID = "store-uid"
			store.Generation = 3
			client, err := (&Provider{}).NewClient(context.Background(), store, nil, "testnamespace")
			if err != nil {
				t.Fatalf("NewClient() error = %v", err)
			}
			ref := esv1.ExternalSecretDataRemoteRef{Key: "k"}

			ctx, state := conditional.Begin(context.Background(), "ns/es/0", "hash")
			if err := tt.read(ctx, client, ref); err != nil {
				t.Fatalf("first read error = %v", err)
			}
			state.Commit("hash")

			ctx, state = conditional.Begin(context.Background(), "ns/es/0", "hash")
			err = tt.read(ctx, client, ref)
			if !errors.Is(err, esv1.NotModifiedErr) {
				t.Fatalf("second read error = %v, want NotModifiedError", err)
			}
			if !state.Matched() {
				t.Fatal("304 to a conditional request must be recorded as a match")
			}
		})
	}
}
