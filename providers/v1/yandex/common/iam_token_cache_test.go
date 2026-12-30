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
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/yandex-cloud/go-sdk/v2/pkg/iamkey"

	"github.com/external-secrets/external-secrets/providers/v1/yandex/common/clock"
	"github.com/external-secrets/external-secrets/providers/v1/yandex/common/iamtokencreator"
)

func TestIAMTokenCacheDoesNotBlockOtherKeys(t *testing.T) {
	ctx := t.Context()
	readyKey := fakeCacheKey("ready")
	token := &IamToken{Token: "test", ExpiresAt: time.Now().Add(time.Hour)}
	cache := newIAMTokenCache(logr.Discard(), clock.NewRealClock())
	cache.tokens[readyKey] = token
	started, resume := make(chan struct{}), make(chan struct{})
	slow := make(chan error, 1)
	go func() {
		_, err := cache.getOrCreate(ctx, fakeTokenCreator{fakeCacheKey("slow"), func(context.Context) (*IamToken, error) {
			close(started)
			<-resume
			return token, nil
		}})
		slow <- err
	}()
	<-started

	hit, err := cache.getOrCreate(ctx, fakeTokenCreator{readyKey, nil})
	require.NoError(t, err)
	require.Same(t, token, hit)
	other := &IamToken{Token: "other", ExpiresAt: time.Now().Add(time.Hour)}
	created, err := cache.getOrCreate(ctx, fakeTokenCreator{fakeCacheKey("other"), func(context.Context) (*IamToken, error) { return other, nil }})
	require.NoError(t, err, "other keys are not blocked by a slow store")
	require.Same(t, other, created)

	close(resume)
	require.NoError(t, <-slow)
}

func TestIAMTokenCacheRetriesAfterFailure(t *testing.T) {
	cache := newIAMTokenCache(logr.Discard(), clock.NewRealClock())
	key := fakeCacheKey("test")
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := cache.getOrCreate(canceled, fakeTokenCreator{key, func(ctx context.Context) (*IamToken, error) { return nil, ctx.Err() }})
	require.ErrorIs(t, err, context.Canceled)
	failure := errors.New("IAM unavailable")
	_, err = cache.getOrCreate(t.Context(), fakeTokenCreator{key, func(context.Context) (*IamToken, error) { return nil, failure }})
	require.ErrorIs(t, err, failure)

	want := &IamToken{Token: "token", ExpiresAt: time.Now().Add(time.Hour)}
	token, err := cache.getOrCreate(t.Context(), fakeTokenCreator{key, func(context.Context) (*IamToken, error) { return want, nil }})
	require.NoError(t, err)
	require.Same(t, want, token)
	require.Same(t, want, cache.tokens[key])
}

func TestIAMTokenCacheTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newIAMTokenCache(logr.Discard(), clock.NewRealClock())
		start := time.Now()
		_, err := cache.getOrCreate(t.Context(), fakeTokenCreator{fakeCacheKey("test"), func(ctx context.Context) (*IamToken, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, iamTokenTimeout, time.Since(start))
	})
}

func TestIAMTokenCacheConcurrentMisses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newIAMTokenCache(logr.Discard(), clock.NewRealClock())
		keyWith := func(privateKey string) iamtokencreator.CacheKey {
			return (&iamtokencreator.AuthorizedKey{Key: &iamkey.Key{Id: "key", PrivateKey: privateKey}}).CacheKey()
		}
		token := &IamToken{Token: "test", ExpiresAt: time.Now().Add(time.Hour)}
		resume := make(chan struct{})
		var exchanges atomic.Int32
		for range 2 {
			go func() {
				got, err := cache.getOrCreate(t.Context(), fakeTokenCreator{keyWith("valid"), func(context.Context) (*IamToken, error) {
					exchanges.Add(1)
					<-resume
					return token, nil
				}})
				assert.NoError(t, err)
				assert.Same(t, token, got)
			}()
		}
		synctest.Wait()

		// The key ID is public: knowing it must not be enough to join another caller's exchange.
		rejected := errors.New("invalid signature")
		_, err := cache.getOrCreate(t.Context(), fakeTokenCreator{keyWith("forged"), func(context.Context) (*IamToken, error) { return nil, rejected }})
		require.ErrorIs(t, err, rejected)

		close(resume)
		synctest.Wait()
		require.EqualValues(t, 1, exchanges.Load(), "concurrent callers share one exchange")
	})
}
