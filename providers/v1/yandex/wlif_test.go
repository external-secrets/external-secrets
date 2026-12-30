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

package yandex_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	certapi "github.com/yandex-cloud/go-genproto/yandex/cloud/certificatemanager/v1"
	"github.com/yandex-cloud/go-genproto/yandex/cloud/endpoint"
	iamapi "github.com/yandex-cloud/go-genproto/yandex/cloud/iam/v1"
	lockapi "github.com/yandex-cloud/go-genproto/yandex/cloud/lockbox/v1"
	"github.com/yandex-cloud/go-sdk/v2/pkg/iamkey"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
	authv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	certutil "k8s.io/client-go/util/cert"
	kclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esmeta "github.com/external-secrets/external-secrets/apis/meta/v1"
	"github.com/external-secrets/external-secrets/providers/v1/yandex/certificatemanager"
	"github.com/external-secrets/external-secrets/providers/v1/yandex/lockbox"
)

type discovery struct {
	endpoint.UnimplementedApiEndpointServiceServer
	address string
	calls   atomic.Int32
}

func (s *discovery) List(ctx context.Context, _ *endpoint.ListApiEndpointsRequest) (*endpoint.ListApiEndpointsResponse, error) {
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 3*time.Second {
		return nil, status.Error(codes.FailedPrecondition, "endpoint discovery without a 3s deadline")
	}
	s.calls.Add(1)
	return &endpoint.ListApiEndpointsResponse{Endpoints: []*endpoint.ApiEndpoint{
		{Id: "iam", Address: s.address},
		{Id: "lockbox-payload", Address: s.address},
		{Id: "certificate-manager-data", Address: s.address},
	}}, nil
}

// connections records the client connection of each request.
type connections struct {
	mu    sync.Mutex
	peers []string
}

func (c *connections) record(ctx context.Context) {
	p, _ := peer.FromContext(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.peers = append(c.peers, p.Addr.String())
}

func (c *connections) distinct() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Compact(slices.Sorted(slices.Values(c.peers)))
}

// lockboxPayload returns a secret with the caller's authorization header next to the password.
type lockboxPayload struct {
	lockapi.UnimplementedPayloadServiceServer
	connections
}

func (s *lockboxPayload) Get(ctx context.Context, _ *lockapi.GetPayloadRequest) (*lockapi.Payload, error) {
	s.record(ctx)
	return &lockapi.Payload{Entries: []*lockapi.Payload_Entry{
		{Key: "password", Value: &lockapi.Payload_Entry_TextValue{TextValue: "test-password"}},
		{Key: "caller", Value: &lockapi.Payload_Entry_TextValue{TextValue: metadata.ValueFromIncomingContext(ctx, "authorization")[0]}},
	}}, nil
}

type certificateContent struct {
	certapi.UnimplementedCertificateContentServiceServer
}

func (certificateContent) Get(context.Context, *certapi.GetCertificateContentRequest) (*certapi.GetCertificateContentResponse, error) {
	return &certapi.GetCertificateContentResponse{CertificateChain: []string{"test-certificate"}}, nil
}

// iamTokens issues a token named after the service account that signed the JWT.
type iamTokens struct {
	iamapi.UnimplementedIamTokenServiceServer
	connections
}

func (s *iamTokens) Create(ctx context.Context, req *iamapi.CreateIamTokenRequest) (*iamapi.CreateIamTokenResponse, error) {
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 5*time.Second {
		return nil, status.Error(codes.FailedPrecondition, "IAM token request without a 5s deadline")
	}
	s.record(ctx)
	var claims struct {
		Issuer string `json:"iss"`
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.Split(req.GetJwt(), ".")[1])
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, err
	}
	return &iamapi.CreateIamTokenResponse{IamToken: "iam-" + claims.Issuer, ExpiresAt: timestamppb.New(time.Now().Add(time.Hour))}, nil
}

func TestProvidersReadWithWorkloadIdentity(t *testing.T) {
	exchange := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/oauth/token" || r.PostFormValue("subject_token") != "test-jwt" {
			http.Error(w, "unexpected token exchange request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"federated","token_type":"Bearer","expires_in":3600}`)
	}))
	// httptest servers share one certificate by default. The exchange needs its own to be trusted separately.
	exchangeCert, exchangeKey, err := certutil.GenerateSelfSignedCertKey("127.0.0.1", nil, nil)
	require.NoError(t, err)
	exchangeKeyPair, err := tls.X509KeyPair(exchangeCert, exchangeKey)
	require.NoError(t, err)
	exchange.TLS = &tls.Config{Certificates: []tls.Certificate{exchangeKeyPair}}
	exchange.StartTLS()
	t.Cleanup(exchange.Close)

	api := startProviderAPI(t)
	addr := api.Listener.Addr().String()
	// The system pool trusts neither test server: caProvider must apply to the API and the token exchange.
	apiCert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw})
	caSecret := &corev1.Secret{
		Name: "api-ca", Namespace: "identity",
		Data: map[string][]byte{"ca.crt": slices.Concat(apiCert, exchangeCert), "api-only.crt": apiCert},
	}
	kube := fake.NewClientBuilder().WithObjects(caSecret).WithInterceptorFuncs(interceptor.Funcs{
		SubResourceCreate: func(_ context.Context, _ kclient.Client, sub string, sa, body kclient.Object, _ ...kclient.SubResourceCreateOption) error {
			require.Equal(t, "token", sub)
			require.Equal(t, "identity", sa.GetNamespace())
			require.Equal(t, "reader", sa.GetName())
			body.(*authv1.TokenRequest).Status.Token = "test-jwt"
			return nil
		},
	}).Build()

	auth := esv1.YandexAuth{
		WorkloadIdentity: &esv1.YandexWorkloadIdentity{
			IAMServiceAccountID:   "cloud-sa",
			ServiceAccountRef:     esmeta.ServiceAccountSelector{Name: "reader", Audiences: []string{"eso"}},
			TokenExchangeEndpoint: exchange.Listener.Addr().String(),
		},
	}
	caProvider := &esv1.YandexCAProvider{Certificate: esmeta.SecretKeySelector{Name: "api-ca", Key: "ca.crt"}}
	lockStore := &esv1.SecretStore{Name: "lockbox", Namespace: "identity"}
	lockStore.Spec.Provider = &esv1.SecretStoreProvider{
		YandexLockbox: &esv1.YandexLockboxProvider{APIEndpoint: addr, CAProvider: caProvider, Auth: auth},
	}

	clusterAuth := auth.DeepCopy()
	clusterAuth.WorkloadIdentity.ServiceAccountRef.Namespace = new("identity")
	clusterCAProvider := caProvider.DeepCopy()
	clusterCAProvider.Certificate.Namespace = new("identity")
	certStore := &esv1.ClusterSecretStore{Name: "certificates"}
	certStore.Spec.Provider = &esv1.SecretStoreProvider{
		YandexCertificateManager: &esv1.YandexCertificateManagerProvider{APIEndpoint: addr, CAProvider: clusterCAProvider, Auth: *clusterAuth},
	}

	for _, tc := range []struct {
		name     string
		provider esv1.Provider
		store    esv1.GenericStore
		ns       string
		property string
		want     string
	}{
		{name: "namespaced Lockbox", provider: lockbox.NewProvider(), store: lockStore, ns: "identity", property: "password", want: "test-password"},
		{name: "cluster Certificate Manager", provider: certificatemanager.NewProvider(), store: certStore, ns: "consumer", property: "chain", want: "test-certificate\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			client, err := tc.provider.NewClient(ctx, tc.store, kube, tc.ns)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, client.Close(context.Background())) })
			data, err := client.GetSecret(ctx, esv1.ExternalSecretDataRemoteRef{Key: "resource", Property: tc.property})
			require.NoError(t, err)
			require.Equal(t, tc.want, string(data))
		})
	}
	t.Run("cached token does not hide a CA that rejects the exchange", func(t *testing.T) {
		provider := lockbox.NewProvider()
		_, err := provider.NewClient(t.Context(), lockStore, kube, "identity")
		require.NoError(t, err)
		untrusting := lockStore.DeepCopy()
		untrusting.Name = "untrusting"
		untrusting.Spec.Provider.YandexLockbox.CAProvider.Certificate.Key = "api-only.crt"
		_, err = provider.NewClient(t.Context(), untrusting, kube, "identity")
		require.ErrorContains(t, err, "certificate signed by unknown authority")
	})
}

func TestWorkloadIdentityRejectsInvalidCAProvider(t *testing.T) {
	for _, tc := range []struct {
		name    string
		caData  []byte
		wantErr string
	}{
		{name: "missing CA Secret", wantErr: `cannot get Kubernetes secret "api-ca" from namespace "identity"`},
		{name: "invalid CA certificate", caData: []byte("not a certificate"), wantErr: "unable to read trusted CA certificates"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &esv1.SecretStore{Name: "lockbox", Namespace: "identity"}
			store.Spec.Provider = &esv1.SecretStoreProvider{YandexLockbox: &esv1.YandexLockboxProvider{
				CAProvider: &esv1.YandexCAProvider{Certificate: esmeta.SecretKeySelector{Name: "api-ca", Key: "ca.crt"}},
				Auth: esv1.YandexAuth{WorkloadIdentity: &esv1.YandexWorkloadIdentity{
					IAMServiceAccountID: "cloud-sa",
					ServiceAccountRef:   esmeta.ServiceAccountSelector{Name: "reader", Audiences: []string{"eso"}},
				}},
			}}
			tokenRequested := false
			builder := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
				SubResourceCreate: func(context.Context, kclient.Client, string, kclient.Object, kclient.Object, ...kclient.SubResourceCreateOption) error {
					tokenRequested = true
					return errors.New("unexpected TokenRequest before resolving the CA")
				},
			})
			if tc.caData != nil {
				builder.WithObjects(&corev1.Secret{
					Name: "api-ca", Namespace: "identity",
					Data: map[string][]byte{"ca.crt": tc.caData},
				})
			}
			_, err := lockbox.NewProvider().NewClient(t.Context(), store, builder.Build(), "identity")
			require.ErrorContains(t, err, tc.wantErr)
			require.False(t, tokenRequested, "invalid CA configuration must fail before issuing credentials")
		})
	}
}

func TestStoresShareConnectionsAndTokens(t *testing.T) {
	api := startProviderAPI(t)
	credentials := &corev1.Secret{
		Name: "credentials", Namespace: "identity",
		Data: map[string][]byte{"ca.crt": pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw})},
	}
	cloudSAs := []string{"cloud-sa-0", "cloud-sa-1", "cloud-sa-2", "cloud-sa-3"}
	for _, cloudSA := range cloudSAs {
		credentials.Data[cloudSA] = authorizedKey(t, cloudSA)
	}
	kube := fake.NewClientBuilder().WithObjects(credentials).Build()
	provider := lockbox.NewProvider()

	const stores = 150
	open := func(i int, cloudSA string) (esv1.SecretsClient, error) {
		store := &esv1.SecretStore{Name: fmt.Sprintf("store-%d", i), Namespace: "identity"}
		store.Spec.Provider = &esv1.SecretStoreProvider{YandexLockbox: &esv1.YandexLockboxProvider{
			APIEndpoint: api.Listener.Addr().String(),
			CAProvider:  &esv1.YandexCAProvider{Certificate: esmeta.SecretKeySelector{Name: "credentials", Key: "ca.crt"}},
			Auth:        esv1.YandexAuth{AuthorizedKey: esmeta.SecretKeySelector{Name: "credentials", Key: cloudSA}},
		}}
		return provider.NewClient(t.Context(), store, kube, "identity")
	}

	// The SecretStore and ExternalSecret controllers open the same stores concurrently after a restart.
	var group sync.WaitGroup
	for i := range stores {
		group.Go(func() {
			client, err := open(i, cloudSAs[i%2])
			if assert.NoError(t, err) {
				assert.NoError(t, client.Close(context.Background()))
			}
		})
	}
	group.Wait()
	for i := range stores {
		cloudSA := cloudSAs[i%len(cloudSAs)]
		client, err := open(i, cloudSA)
		require.NoError(t, err)
		data, err := client.GetSecret(t.Context(), esv1.ExternalSecretDataRemoteRef{Key: "resource", Property: "caller"})
		require.NoError(t, err)
		require.Equal(t, "Bearer iam-"+cloudSA, string(data), "a store must read with its own identity")
		require.NoError(t, client.Close(context.Background()))
	}

	require.EqualValues(t, 1, api.discovery.calls.Load(), "endpoint discovery calls")
	require.Len(t, api.iam.peers, len(cloudSAs), "IAM token requests")
	// The first two requests may race to dial (yandex-cloud/go-sdk#55); later ones must not dial again.
	require.Equal(t, api.iam.peers[2], api.iam.peers[3], "IAM connections")
	require.Len(t, api.lockbox.distinct(), 1, "Lockbox connections")
}

func authorizedKey(t *testing.T, cloudSA string) []byte {
	t.Helper()
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	key, err := json.Marshal(&iamkey.Key{
		Id:         "key",
		Subject:    &iamkey.Key_ServiceAccountId{ServiceAccountId: cloudSA},
		PrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(privateKey)})),
	})
	require.NoError(t, err)
	return key
}

type providerAPI struct {
	*httptest.Server
	discovery *discovery
	iam       *iamTokens
	lockbox   *lockboxPayload
}

func startProviderAPI(t *testing.T) *providerAPI {
	t.Helper()
	server := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if info.FullMethod != "/yandex.cloud.endpoint.ApiEndpointService/List" && info.FullMethod != "/yandex.cloud.iam.v1.IamTokenService/Create" {
			values := metadata.ValueFromIncomingContext(ctx, "authorization")
			if len(values) != 1 || (values[0] != "Bearer federated" && !strings.HasPrefix(values[0], "Bearer iam-")) {
				return nil, status.Error(codes.Unauthenticated, "expected an issued IAM token")
			}
		}
		return handler(ctx, req)
	}))
	api := &providerAPI{Server: httptest.NewUnstartedServer(server), iam: &iamTokens{}, lockbox: &lockboxPayload{}}
	api.EnableHTTP2 = true
	api.discovery = &discovery{address: api.Listener.Addr().String()}
	endpoint.RegisterApiEndpointServiceServer(server, api.discovery)
	lockapi.RegisterPayloadServiceServer(server, api.lockbox)
	certapi.RegisterCertificateContentServiceServer(server, certificateContent{})
	iamapi.RegisterIamTokenServiceServer(server, api.iam)
	api.StartTLS()
	t.Cleanup(api.Close)
	t.Cleanup(server.Stop)

	return api
}
