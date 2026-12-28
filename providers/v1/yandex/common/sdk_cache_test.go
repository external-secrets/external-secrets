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
	"crypto/tls"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/yandex-cloud/go-sdk/v2/pkg/iamkey"
	"github.com/yandex-cloud/go-sdk/v2/pkg/transport"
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

func newFakeGetter(transport.Connector) (SecretGetter, error) { return fakeGetter{}, nil }

type fakeSDK struct{ transport.Connector }

type fakeCacheKey string

func (k fakeCacheKey) String() string { return string(k) }

type fakeTokenCreator struct {
	key iamtokencreator.CacheKey
	fn  func(context.Context) (*IamToken, error)
}

func (c fakeTokenCreator) CacheKey() iamtokencreator.CacheKey { return c.key }

func (c fakeTokenCreator) Create(ctx context.Context) (*IamToken, error) { return c.fn(ctx) }

func fakeTokenCreators(newToken func(authorizedKey *iamkey.Key) *IamToken) NewIAMTokenCreatorFunc {
	return func(ctx context.Context, kube kclient.Client, store esv1.GenericStore, namespace string, input *SecretsClientInput, sdk transport.Connector, caCertificate []byte, clk clock.Clock) (iamtokencreator.Creator, error) {
		creator, err := NewIAMTokenCreator(ctx, kube, store, namespace, input, sdk, caCertificate, clk)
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

func TestSDKCacheRetainsSDKsAcrossClients(t *testing.T) {
	ctx := t.Context()
	store := &esv1.SecretStore{}
	input := SecretsClientInput{}
	created := 0
	p := InitYandexCloudProvider(logr.Discard(), clock.NewRealClock(),
		func(esv1.GenericStore) (*SecretsClientInput, error) { return &input, nil },
		func(context.Context, string, *tls.Config) (transport.Connector, error) {
			created++
			return &fakeSDK{}, nil
		},
		newFakeGetter,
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
	require.Equal(t, endpoints+1, created)
}

func TestLegacyAuthCacheScope(t *testing.T) {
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
			var tokens, sdks int
			p := InitYandexCloudProvider(logr.Discard(), clock.NewRealClock(),
				func(esv1.GenericStore) (*SecretsClientInput, error) { return &input, nil },
				func(context.Context, string, *tls.Config) (transport.Connector, error) {
					sdks++
					return &fakeSDK{}, nil
				},
				newFakeGetter,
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
				require.Equal(t, 1, tokens, "IAM tokens created")
				require.Equal(t, want, sdks, "SDKs created")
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

func TestSDKCacheConcurrentDiscovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var cache sdkCache
		want := &fakeSDK{}
		resume := make(chan struct{})
		var calls atomic.Int32
		for range 2 {
			go func() {
				sdk, err := cache.getOrCreate(t.Context(), "api", nil, func(context.Context) (transport.Connector, error) {
					calls.Add(1)
					<-resume
					return want, nil
				})
				assert.NoError(t, err)
				assert.Same(t, want, sdk)
			}()
		}
		synctest.Wait()

		other := &fakeSDK{}
		sdk, err := cache.getOrCreate(t.Context(), "other", nil, func(context.Context) (transport.Connector, error) { return other, nil })
		require.NoError(t, err)
		require.Same(t, other, sdk, "a slow endpoint does not block others")

		close(resume)
		synctest.Wait()
		require.EqualValues(t, 1, calls.Load(), "concurrent callers share one discovery")
	})
}

func TestSDKCacheRetriesAfterFailure(t *testing.T) {
	var cache sdkCache
	failure := errors.New("discovery failed")
	_, err := cache.getOrCreate(t.Context(), "api", nil, func(context.Context) (transport.Connector, error) { return nil, failure })
	require.ErrorIs(t, err, failure)
	want := &fakeSDK{}
	sdk, err := cache.getOrCreate(t.Context(), "api", nil, func(context.Context) (transport.Connector, error) { return want, nil })
	require.NoError(t, err)
	require.Same(t, want, sdk)
}

func TestSDKCacheDiscoveryTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var cache sdkCache
		start := time.Now()
		_, err := cache.getOrCreate(t.Context(), "api", nil, func(ctx context.Context) (transport.Connector, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, endpointDiscoveryTimeout, time.Since(start))
	})
}
