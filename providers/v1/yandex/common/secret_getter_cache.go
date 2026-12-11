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
	"crypto/sha256"
	"fmt"
	"sync"
	"time"
)

const endpointDiscoveryTimeout = 3 * time.Second

type secretGetterKey string

func newSecretGetterKey(endpoint string, ca []byte) secretGetterKey {
	return secretGetterKey(fmt.Sprintf("%s/%x", endpoint, sha256.Sum256(ca)))
}

type secretGetterCache struct {
	mu      sync.Mutex
	getters map[secretGetterKey]SecretGetter
}

func newSecretGetterCache() *secretGetterCache {
	return &secretGetterCache{getters: make(map[secretGetterKey]SecretGetter)}
}

func (c *secretGetterCache) getOrCreate(ctx context.Context, key secretGetterKey, create func(context.Context) (SecretGetter, error)) (SecretGetter, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if g, ok := c.getters[key]; ok {
		return g, nil
	}

	ctx, cancel := context.WithTimeout(ctx, endpointDiscoveryTimeout)
	defer cancel()
	getter, err := create(ctx)
	if err != nil {
		return nil, err
	}
	c.getters[key] = getter
	return getter, nil
}
