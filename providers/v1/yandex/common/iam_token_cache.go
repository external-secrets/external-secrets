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
	"fmt"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"golang.org/x/sync/singleflight"

	"github.com/external-secrets/external-secrets/providers/v1/yandex/common/clock"
	"github.com/external-secrets/external-secrets/providers/v1/yandex/common/iamtokencreator"
)

const (
	maxSecretsClientLifetime = 5 * time.Minute
	iamTokenTimeout          = 5 * time.Second
)

type iamTokenCache struct {
	logger logr.Logger
	clock  clock.Clock
	flight singleflight.Group
	mu     sync.Mutex
	tokens map[iamtokencreator.CacheKey]*IamToken
}

func newIAMTokenCache(logger logr.Logger, clk clock.Clock) *iamTokenCache {
	return &iamTokenCache{logger: logger, clock: clk, tokens: make(map[iamtokencreator.CacheKey]*IamToken)}
}

// getOrCreate lets concurrent callers with the same credentials share one token request.
func (c *iamTokenCache) getOrCreate(ctx context.Context, creator iamtokencreator.Creator) (*IamToken, error) {
	// %#v spells out the whole key. String() is for logs: it omits the private key hash,
	// so a caller with a forged key would get the token issued for the real one.
	token, err, _ := c.flight.Do(fmt.Sprintf("%#v", creator.CacheKey()), func() (any, error) {
		return c.lookupOrCreate(ctx, creator)
	})
	if err != nil {
		return nil, err
	}
	return token.(*IamToken), nil
}

func (c *iamTokenCache) lookupOrCreate(ctx context.Context, creator iamtokencreator.Creator) (*IamToken, error) {
	key := creator.CacheKey()
	c.mu.Lock()
	token := c.tokens[key]
	c.mu.Unlock()
	if token != nil && c.isUsable(token) {
		return token, nil
	}

	logger := c.logger.WithValues("credentials", key.String())
	logger.V(1).Info("creating IAM token")
	ctx, cancel := context.WithTimeout(ctx, iamTokenTimeout)
	defer cancel()
	token, err := creator.Create(ctx)
	if err != nil {
		return nil, err
	}
	logger.V(1).Info("created IAM token", "expiresAt", token.ExpiresAt)
	c.mu.Lock()
	c.tokens[key] = token
	c.mu.Unlock()
	return token, nil
}

func (c *iamTokenCache) isUsable(token *IamToken) bool {
	return c.clock.CurrentTime().Add(maxSecretsClientLifetime).Before(token.ExpiresAt)
}

func (c *iamTokenCache) contains(key iamtokencreator.CacheKey) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.tokens[key]
	return ok
}

func (c *iamTokenCache) cleanUp() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, token := range c.tokens {
		if c.clock.CurrentTime().After(token.ExpiresAt) {
			c.logger.Info("deleting IAM token", "credentials", key.String())
			delete(c.tokens, key)
		}
	}
}
