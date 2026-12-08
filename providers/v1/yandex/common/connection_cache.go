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
	"crypto/sha256"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/external-secrets/external-secrets/runtime/cache"
)

const defaultAPIEndpoint = "api.cloud.yandex.net:443"

type connectionKey string

func newConnectionKey(endpoint string, ca []byte) connectionKey {
	if endpoint == "" {
		endpoint = defaultAPIEndpoint
	}
	return connectionKey(fmt.Sprintf("%s/%x", endpoint, sha256.Sum256(ca)))
}

type sharedGetter struct {
	SecretGetter
	refs atomic.Int64 // one reference from the cache and one from each active SecretsClient
}

func (g *sharedGetter) release() error {
	if g.refs.Add(-1) == 0 {
		return g.SecretGetter.Close()
	}
	return nil
}

type connectionCache struct {
	mu      sync.Mutex // acquire a reference before another goroutine can evict the entry
	getters *cache.Cache[*sharedGetter]
}

func newConnectionCache(size int) *connectionCache {
	return &connectionCache{getters: cache.Must(size, func(g *sharedGetter) { _ = g.release() })}
}

func (c *connectionCache) acquire(connection connectionKey, create func() (SecretGetter, error)) (*sharedGetter, error) {
	key := cache.Key{Name: string(connection)}
	c.mu.Lock()
	if g, ok := c.getters.Get("", key); ok {
		g.refs.Add(1)
		c.mu.Unlock()
		return g, nil
	}
	c.mu.Unlock()

	// Endpoint discovery is a network call. Do not hold up other stores while it runs.
	getter, err := create()
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if g, ok := c.getters.Get("", key); ok {
		g.refs.Add(1)
		c.mu.Unlock()
		_ = getter.Close()
		return g, nil
	}
	g := &sharedGetter{SecretGetter: getter}
	g.refs.Store(2)
	c.getters.Add("", key, g)
	c.mu.Unlock()
	return g, nil
}
