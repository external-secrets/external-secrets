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
	kclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esmeta "github.com/external-secrets/external-secrets/apis/meta/v1"
	"github.com/external-secrets/external-secrets/providers/v1/yandex/common/clock"
	"github.com/external-secrets/external-secrets/providers/v1/yandex/common/iamtokencreator"
)

type fakeGetter struct{ SecretGetter }

type fakeCacheKey string

func (k fakeCacheKey) String() string { return string(k) }

type fakeTokenCreator struct {
	key iamtokencreator.CacheKey
	fn  func(context.Context) (*IamToken, error)
}

func (c fakeTokenCreator) CacheKey() iamtokencreator.CacheKey { return c.key }

func (c fakeTokenCreator) Create(ctx context.Context) (*IamToken, error) { return c.fn(ctx) }

func fakeTokenCreators(newToken func(authorizedKey *iamkey.Key) *IamToken) NewIAMTokenCreatorFunc {
	return func(ctx context.Context, kube kclient.Client, store esv1.GenericStore, namespace string, input *SecretsClientInput, caCertificate []byte, clk clock.Clock) (iamtokencreator.Creator, error) {
		creator, err := NewIAMTokenCreator(ctx, kube, store, namespace, input, caCertificate, clk)
		if err != nil {
			return nil, err
		}
		var authorizedKey *iamkey.Key
		if c, ok := creator.(*iamtokencreator.AuthorizedKey); ok {
			authorizedKey = c.Key
		}
		return fakeTokenCreator{creator.CacheKey(), func(context.Context) (*IamToken, error) { return newToken(authorizedKey), nil }}, nil
	}
}

func TestConnectionCacheRetainsConnectionsAcrossClients(t *testing.T) {
	ctx := t.Context()
	store := &esv1.SecretStore{}
	input := SecretsClientInput{}
	var created []*fakeGetter
	p := InitYandexCloudProvider(logr.Discard(), clock.NewRealClock(),
		func(esv1.GenericStore) (*SecretsClientInput, error) { return &input, nil },
		func(context.Context, string, string, []byte) (SecretGetter, error) {
			g := &fakeGetter{}
			created = append(created, g)
			return g, nil
		},
		fakeTokenCreators(func(*iamkey.Key) *IamToken {
			return &IamToken{Token: "test", ExpiresAt: time.Now().Add(time.Hour)}
		}), 0)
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
					return &fakeGetter{}, nil
				},
				fakeTokenCreators(func(key *iamkey.Key) *IamToken {
					if tc.ref.Name != "" {
						require.Equal(t, "key", key.GetId())
					} else {
						require.Nil(t, key)
					}
					tokens++
					return &IamToken{Token: "test", ExpiresAt: time.Now().Add(time.Hour)}
				}), 0)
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
	ctx := t.Context()
	cache := newConnectionCache()
	getter := &fakeGetter{}
	started, resume := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	type result struct {
		getter SecretGetter
		err    error
	}
	results := make(chan result, 2)
	fetch := func() {
		g, err := cache.getOrCreate(ctx, "api", func(context.Context) (SecretGetter, error) {
			if calls.Add(1) == 1 {
				close(started)
			}
			<-resume
			return getter, nil
		})
		results <- result{g, err}
	}
	go fetch()
	<-started
	go fetch()
	close(resume)
	for range 2 {
		r := <-results
		require.NoError(t, r.err)
		require.Same(t, getter, r.getter)
	}
	require.EqualValues(t, 1, calls.Load(), "concurrent callers share one discovery")

	failure := errors.New("discovery failed")
	_, err := cache.getOrCreate(ctx, "rotated", func(context.Context) (SecretGetter, error) { return nil, failure })
	require.ErrorIs(t, err, failure)
	rotated := &fakeGetter{}
	next, err := cache.getOrCreate(ctx, "rotated", func(context.Context) (SecretGetter, error) { return rotated, nil })
	require.NoError(t, err)
	require.Same(t, rotated, next, "failed discovery is not cached")
}

func TestConnectionCacheDiscoveryTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		_, err := newConnectionCache().getOrCreate(t.Context(), "api", func(ctx context.Context) (SecretGetter, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, endpointDiscoveryTimeout, time.Since(start))
	})
}

func TestIAMTokenCacheDoesNotBlockOtherKeys(t *testing.T) {
	ctx := t.Context()
	readyKey := fakeCacheKey("ready")
	token := &IamToken{Token: "test", ExpiresAt: time.Now().Add(time.Hour)}
	p := &YandexCloudProvider{clock: clock.NewRealClock(), iamTokenMap: map[iamtokencreator.CacheKey]*IamToken{readyKey: token}}
	started, resume := make(chan struct{}), make(chan struct{})
	slow := make(chan error, 1)
	go func() {
		_, err := p.cachedIAMToken(ctx, fakeTokenCreator{fakeCacheKey("slow"), func(context.Context) (*IamToken, error) {
			close(started)
			<-resume
			return token, nil
		}})
		slow <- err
	}()
	<-started

	hit, err := p.cachedIAMToken(ctx, fakeTokenCreator{readyKey, nil})
	require.NoError(t, err)
	require.Same(t, token, hit)
	other := &IamToken{Token: "other", ExpiresAt: time.Now().Add(time.Hour)}
	created, err := p.cachedIAMToken(ctx, fakeTokenCreator{fakeCacheKey("other"), func(context.Context) (*IamToken, error) { return other, nil }})
	require.NoError(t, err, "other keys are not blocked by a slow store")
	require.Same(t, other, created)

	close(resume)
	require.NoError(t, <-slow)
}

func TestIAMTokenCacheRetriesAfterFailure(t *testing.T) {
	p := &YandexCloudProvider{clock: clock.NewRealClock(), iamTokenMap: make(map[iamtokencreator.CacheKey]*IamToken)}
	key := fakeCacheKey("test")
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := p.cachedIAMToken(canceled, fakeTokenCreator{key, func(ctx context.Context) (*IamToken, error) { return nil, ctx.Err() }})
	require.ErrorIs(t, err, context.Canceled)
	failure := errors.New("IAM unavailable")
	_, err = p.cachedIAMToken(t.Context(), fakeTokenCreator{key, func(context.Context) (*IamToken, error) { return nil, failure }})
	require.ErrorIs(t, err, failure)

	want := &IamToken{Token: "token", ExpiresAt: time.Now().Add(time.Hour)}
	token, err := p.cachedIAMToken(t.Context(), fakeTokenCreator{key, func(context.Context) (*IamToken, error) { return want, nil }})
	require.NoError(t, err)
	require.Same(t, want, token)
	require.Same(t, want, p.iamTokenMap[key])
}

func TestIAMTokenCacheTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &YandexCloudProvider{clock: clock.NewRealClock(), iamTokenMap: make(map[iamtokencreator.CacheKey]*IamToken)}
		start := time.Now()
		_, err := p.cachedIAMToken(t.Context(), fakeTokenCreator{fakeCacheKey("test"), func(ctx context.Context) (*IamToken, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, iamTokenTimeout, time.Since(start))
	})
}
