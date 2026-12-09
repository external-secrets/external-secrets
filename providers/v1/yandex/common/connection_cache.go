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

type connectionKey string

func newConnectionKey(endpoint string, ca []byte) connectionKey {
	return connectionKey(fmt.Sprintf("%s/%x", endpoint, sha256.Sum256(ca)))
}

type connectionCache struct {
	mu      sync.Mutex
	getters map[connectionKey]SecretGetter
}

func newConnectionCache() *connectionCache {
	return &connectionCache{getters: make(map[connectionKey]SecretGetter)}
}

func (c *connectionCache) getOrCreate(ctx context.Context, connection connectionKey, create func(context.Context) (SecretGetter, error)) (SecretGetter, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if g, ok := c.getters[connection]; ok {
		return g, nil
	}

	ctx, cancel := context.WithTimeout(ctx, endpointDiscoveryTimeout)
	defer cancel()
	getter, err := create(ctx)
	if err != nil {
		return nil, err
	}
	c.getters[connection] = getter
	return getter, nil
}
