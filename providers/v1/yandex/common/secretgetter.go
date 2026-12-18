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

package ydxcommon

import (
	"context"
	"sync/atomic"
)

// SecretGetter adapts the secrets received from a remote Yandex.Cloud service for the format expected by v1.SecretsClient.
type SecretGetter interface {
	GetSecret(ctx context.Context, resourceKey string, resourceKeyType ResourceKeyType, folderID, versionID, property string) ([]byte, error)
	GetSecretMap(ctx context.Context, resourceKey string, resourceKeyType ResourceKeyType, folderID, versionID string) (map[string][]byte, error)
	Close(ctx context.Context) error
}

// sharedGetter closes its SDK once the cache has dropped it and every client using it has closed.
// The cache holds one reference, and each client holds one.
type sharedGetter struct {
	SecretGetter
	refs atomic.Int32
}

func (g *sharedGetter) acquire() *sharedGetter {
	g.refs.Add(1)
	return g
}

func (g *sharedGetter) release() {
	if g.refs.Add(-1) == 0 {
		_ = g.Close(context.Background())
	}
}
