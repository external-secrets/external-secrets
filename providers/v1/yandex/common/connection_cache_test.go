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
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"
	"github.com/yandex-cloud/go-sdk/iamkey"
	corev1 "k8s.io/api/core/v1"
	certutil "k8s.io/client-go/util/cert"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esmeta "github.com/external-secrets/external-secrets/apis/meta/v1"
	"github.com/external-secrets/external-secrets/providers/v1/yandex/common/clock"
)

type trackedGetter struct {
	SecretGetter
	closes atomic.Int32
}

func (g *trackedGetter) Close() error {
	g.closes.Add(1)
	return nil
}

func TestConnectionCacheRetainsConnectionsAcrossClients(t *testing.T) {
	ctx := t.Context()
	store := &esv1.SecretStore{}
	input := SecretsClientInput{}
	var created []*trackedGetter
	p := InitYandexCloudProvider(logr.Discard(), clock.NewRealClock(),
		func(esv1.GenericStore) (*SecretsClientInput, error) { return &input, nil },
		func(context.Context, string, string, []byte) (SecretGetter, error) {
			g := &trackedGetter{}
			created = append(created, g)
			return g, nil
		},
		func(context.Context, string, *iamkey.Key, []byte) (*IamToken, error) {
			return &IamToken{Token: "test", ExpiresAt: time.Now().Add(time.Hour)}, nil
		}, 0)
	kube := fake.NewClientBuilder().WithObjects(&corev1.Secret{
		Name:      "ca",
		Namespace: "ns",
		Data:      map[string][]byte{"ca.crt": {}},
	}).Build()
	openAndClose := func(endpoint string) {
		t.Helper()
		input.APIEndpoint = endpoint
		client, err := p.NewClient(ctx, store, kube, "ns")
		require.NoError(t, err)
		require.NoError(t, client.Close(ctx))
		require.NoError(t, client.Close(ctx))
	}
	openAndClose("")

	// An explicitly empty CA must fail even with a cached system-roots connection and IAM token.
	input.CACertificate = &esmeta.SecretKeySelector{Name: "ca", Key: "ca.crt"}
	_, err := p.NewClient(ctx, store, kube, "ns")
	require.ErrorContains(t, err, "unable to read trusted CA certificates")
	input.CACertificate = nil

	const endpoints = 40
	for range 2 {
		for i := range endpoints {
			openAndClose(fmt.Sprintf("api-%d.example:443", i))
		}
	}
	openAndClose("")
	require.Len(t, created, endpoints+1)
	for _, getter := range created {
		require.Zero(t, getter.closes.Load())
	}
}

func TestLegacyTokenTrustScope(t *testing.T) {
	ca, _, err := certutil.GenerateSelfSignedCertKey("before-rotation", nil, nil)
	require.NoError(t, err)
	rotatedCA, _, err := certutil.GenerateSelfSignedCertKey("after-rotation", nil, nil)
	require.NoError(t, err)
	for _, tc := range []struct {
		name string
		ref  esmeta.SecretKeySelector
	}{
		{name: "instance service account"},
		{name: "authorized key", ref: esmeta.SecretKeySelector{Name: "config", Key: "key.json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			config := &corev1.Secret{
				Name:      "config",
				Namespace: "ns",
				Data:      map[string][]byte{"key.json": []byte(`{"id":"key","private_key":"test"}`), "ca.crt": ca},
			}
			kube := fake.NewClientBuilder().WithObjects(config).Build()
			input := SecretsClientInput{Auth: esv1.YandexAuth{AuthorizedKey: tc.ref}}
			var tokens, getters int
			p := InitYandexCloudProvider(logr.Discard(), clock.NewRealClock(),
				func(esv1.GenericStore) (*SecretsClientInput, error) { return &input, nil },
				func(context.Context, string, string, []byte) (SecretGetter, error) {
					getters++
					return &trackedGetter{}, nil
				},
				func(_ context.Context, _ string, key *iamkey.Key, _ []byte) (*IamToken, error) {
					if tc.ref.Name != "" {
						require.Equal(t, "key", key.GetId())
					} else {
						require.Nil(t, key)
					}
					tokens++
					return &IamToken{Token: "test", ExpiresAt: time.Now().Add(time.Hour)}, nil
				}, 0)
			check := func(want int) {
				t.Helper()
				client, err := p.NewClient(ctx, &esv1.SecretStore{}, kube, "ns")
				require.NoError(t, err)
				require.NoError(t, client.Close(ctx))
				require.Equal(t, want, tokens, "IAM tokens created")
				require.Equal(t, want, getters, "gRPC connections created")
			}
			check(1)
			check(1)
			input.APIEndpoint = "custom.example:443"
			check(2)
			input.CACertificate = &esmeta.SecretKeySelector{Name: "config", Key: "ca.crt"}
			check(3)
			config.Data["ca.crt"] = rotatedCA
			require.NoError(t, kube.Update(ctx, config))
			check(4)
			check(4)
		})
	}
}

func TestConnectionCacheConcurrentDiscovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newConnectionCache()
		other := &trackedGetter{}
		_, err := cache.getOrCreate("other", func() (SecretGetter, error) { return other, nil })
		require.NoError(t, err)
		expectHit := func() (SecretGetter, error) { return nil, errors.New("unexpected discovery") }
		first, second := &trackedGetter{}, &trackedGetter{}
		resume := make(chan struct{})
		var slow SecretGetter
		var slowErr error
		go func() {
			slow, slowErr = cache.getOrCreate("api", func() (SecretGetter, error) {
				<-resume
				return first, nil
			})
		}()
		synctest.Wait()
		hit, err := cache.getOrCreate("other", expectHit)
		require.NoError(t, err)
		require.Same(t, other, hit)
		winner, err := cache.getOrCreate("api", func() (SecretGetter, error) { return second, nil })
		require.NoError(t, err)
		require.Same(t, second, winner)
		close(resume)
		synctest.Wait()
		require.NoError(t, slowErr)
		require.Same(t, winner, slow)
		require.EqualValues(t, 1, first.closes.Load(), "discarded duplicate")

		failure := errors.New("discovery failed")
		_, err = cache.getOrCreate("rotated", func() (SecretGetter, error) { return nil, failure })
		require.ErrorIs(t, err, failure)
		hit, err = cache.getOrCreate("api", expectHit)
		require.NoError(t, err)
		require.Same(t, winner, hit)
		rotated := &trackedGetter{}
		next, err := cache.getOrCreate("rotated", func() (SecretGetter, error) { return rotated, nil })
		require.NoError(t, err)
		require.Same(t, rotated, next)
		require.Zero(t, second.closes.Load())
		require.Zero(t, other.closes.Load())
		require.Zero(t, rotated.closes.Load())
	})
}

func TestIAMTokenCacheConcurrentRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		slowKey := iamTokenKey{serviceAccountID: "slow"}
		readyKey := iamTokenKey{serviceAccountID: "ready"}
		token := &IamToken{Token: "test", ExpiresAt: time.Now().Add(time.Hour)}
		p := &YandexCloudProvider{clock: clock.NewRealClock(), iamTokenMap: map[iamTokenKey]*IamToken{readyKey: token}}
		resume := make(chan struct{})
		calls := atomic.Int32{}
		create := func() (*IamToken, error) {
			calls.Add(1)
			<-resume
			return token, nil
		}
		fetch := func(ctx context.Context, key iamTokenKey) <-chan error {
			result := make(chan error, 1)
			go func() {
				_, err := p.cachedIAMToken(ctx, key, create)
				result <- err
			}()
			return result
		}
		first := fetch(ctx, slowKey)
		synctest.Wait()
		waiter := fetch(ctx, slowKey)
		waitCtx, cancel := context.WithCancel(ctx)
		cancelledWaiter := fetch(waitCtx, slowKey)
		hit := fetch(ctx, readyKey)
		synctest.Wait()
		cancel()
		require.ErrorIs(t, <-cancelledWaiter, context.Canceled)
		require.NoError(t, <-hit)
		require.EqualValues(t, 1, calls.Load())

		close(resume)
		require.NoError(t, <-first)
		require.NoError(t, <-waiter)
		require.EqualValues(t, 1, calls.Load())
	})
}

func TestIAMTokenCacheRetriesAfterOwnerCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &YandexCloudProvider{clock: clock.NewRealClock(), iamTokenMap: make(map[iamTokenKey]*IamToken)}
		key := iamTokenKey{serviceAccountID: "test"}
		ownerCtx, cancel := context.WithCancel(t.Context())
		defer cancel()
		first := make(chan error, 1)
		go func() {
			_, err := p.cachedIAMToken(ownerCtx, key, func() (*IamToken, error) {
				<-ownerCtx.Done()
				return nil, ownerCtx.Err()
			})
			first <- err
		}()
		synctest.Wait()

		// This waiter remains live when the caller doing the exchange cancels.
		// Its own IAM failure must also leave the cache ready for a new attempt.
		failure := errors.New("IAM unavailable")
		waiter := make(chan error, 1)
		go func() {
			_, err := p.cachedIAMToken(t.Context(), key, func() (*IamToken, error) { return nil, failure })
			waiter <- err
		}()
		synctest.Wait()
		cancel()
		require.ErrorIs(t, <-first, context.Canceled)
		require.ErrorIs(t, <-waiter, failure)
		want := &IamToken{Token: "token", ExpiresAt: time.Now().Add(time.Hour)}
		token, err := p.cachedIAMToken(t.Context(), key, func() (*IamToken, error) { return want, nil })
		require.NoError(t, err)
		require.Same(t, want, token)
		require.Same(t, want, p.iamTokenMap[key])
	})
}

func TestNewClientTokenExpiresDuringDiscovery(t *testing.T) {
	ctx := t.Context()
	now := clock.NewFakeClock()
	getter := &trackedGetter{}
	p := InitYandexCloudProvider(logr.Discard(), now,
		func(esv1.GenericStore) (*SecretsClientInput, error) { return &SecretsClientInput{}, nil },
		func(context.Context, string, string, []byte) (SecretGetter, error) {
			now.AddDuration(time.Hour)
			return getter, nil
		},
		func(context.Context, string, *iamkey.Key, []byte) (*IamToken, error) {
			return &IamToken{Token: "test", ExpiresAt: now.CurrentTime().Add(time.Hour)}, nil
		}, 0)
	store := &esv1.SecretStore{}
	kube := fake.NewClientBuilder().Build()

	client, err := p.NewClient(ctx, store, kube, "ns")
	require.ErrorContains(t, err, "during endpoint discovery")
	require.Nil(t, client)
	require.Zero(t, getter.closes.Load())

	client, err = p.NewClient(ctx, store, kube, "ns")
	require.NoError(t, err)
	require.NoError(t, client.Close(ctx))
	require.Zero(t, getter.closes.Load())
}
