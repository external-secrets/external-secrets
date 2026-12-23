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
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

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
}

func (s discovery) List(ctx context.Context, _ *endpoint.ListApiEndpointsRequest) (*endpoint.ListApiEndpointsResponse, error) {
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 3*time.Second {
		return nil, status.Error(codes.FailedPrecondition, "endpoint discovery without a 3s deadline")
	}
	return &endpoint.ListApiEndpointsResponse{Endpoints: []*endpoint.ApiEndpoint{
		{Id: "iam", Address: s.address},
		{Id: "lockbox-payload", Address: s.address},
		{Id: "certificate-manager-data", Address: s.address},
	}}, nil
}

func (s discovery) Get(context.Context, *endpoint.GetApiEndpointRequest) (*endpoint.ApiEndpoint, error) {
	return &endpoint.ApiEndpoint{Address: s.address}, nil
}

type lockboxPayload struct {
	lockapi.UnimplementedPayloadServiceServer
}

func (lockboxPayload) Get(context.Context, *lockapi.GetPayloadRequest) (*lockapi.Payload, error) {
	entry := &lockapi.Payload_Entry{
		Key:   "password",
		Value: &lockapi.Payload_Entry_TextValue{TextValue: "test-password"},
	}
	return &lockapi.Payload{Entries: []*lockapi.Payload_Entry{entry}}, nil
}

type certificateContent struct {
	certapi.UnimplementedCertificateContentServiceServer
}

func (certificateContent) Get(context.Context, *certapi.GetCertificateContentRequest) (*certapi.GetCertificateContentResponse, error) {
	return &certapi.GetCertificateContentResponse{CertificateChain: []string{"test-certificate"}}, nil
}

// iamTokens issues the token the fake API accepts and records the connection of each request.
type iamTokens struct {
	iamapi.UnimplementedIamTokenServiceServer
	mu    sync.Mutex
	peers []string
}

func (s *iamTokens) Create(ctx context.Context, _ *iamapi.CreateIamTokenRequest) (*iamapi.CreateIamTokenResponse, error) {
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 5*time.Second {
		return nil, status.Error(codes.FailedPrecondition, "IAM token request without a 5s deadline")
	}
	p, _ := peer.FromContext(ctx)
	s.mu.Lock()
	s.peers = append(s.peers, p.Addr.String())
	s.mu.Unlock()
	return &iamapi.CreateIamTokenResponse{IamToken: "federated", ExpiresAt: timestamppb.New(time.Now().Add(time.Hour))}, nil
}

func TestProvidersReadWithWorkloadIdentity(t *testing.T) {
	exchange := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/oauth/token" || r.PostFormValue("subject_token") != "test-jwt" {
			http.Error(w, "unexpected token exchange request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"federated","token_type":"Bearer","expires_in":3600}`)
	}))
	t.Cleanup(exchange.Close)

	api, _ := startProviderAPI(t)
	addr := api.Listener.Addr().String()
	// The system pool trusts neither test server: caProvider must apply to the API and the token exchange.
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw})
	cert = append(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: exchange.Certificate().Raw})...)
	caSecret := &corev1.Secret{
		Name: "api-ca", Namespace: "identity",
		Data: map[string][]byte{"ca.crt": cert},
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

func TestAuthorizedKeyTokensReusePooledConnection(t *testing.T) {
	api, iam := startProviderAPI(t)
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	key, err := json.Marshal(&iamkey.Key{
		Id:         "key",
		Subject:    &iamkey.Key_ServiceAccountId{ServiceAccountId: "cloud-sa"},
		PrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(privateKey)})),
	})
	require.NoError(t, err)
	kube := fake.NewClientBuilder().WithObjects(&corev1.Secret{
		Name: "credentials", Namespace: "identity",
		Data: map[string][]byte{
			"key":    key,
			"ca.crt": pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw}),
		},
	}).Build()
	store := &esv1.SecretStore{Name: "authorized-key", Namespace: "identity"}
	store.Spec.Provider = &esv1.SecretStoreProvider{YandexLockbox: &esv1.YandexLockboxProvider{
		APIEndpoint: api.Listener.Addr().String(),
		CAProvider:  &esv1.YandexCAProvider{Certificate: esmeta.SecretKeySelector{Name: "credentials", Key: "ca.crt"}},
		Auth:        esv1.YandexAuth{AuthorizedKey: esmeta.SecretKeySelector{Name: "credentials", Key: "key"}},
	}}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	client, err := lockbox.NewProvider().NewClient(ctx, store, kube, "identity")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, client.Close(context.Background())) })
	data, err := client.GetSecret(ctx, esv1.ExternalSecretDataRemoteRef{Key: "resource", Property: "password"})
	require.NoError(t, err)
	require.Equal(t, "test-password", string(data))

	// Store validation and the first read each request a token. Both must use the SDK's pooled
	// IAM connection, which Shutdown closes, instead of dialing a connection per token.
	iam.mu.Lock()
	defer iam.mu.Unlock()
	require.Len(t, iam.peers, 2)
	require.Equal(t, iam.peers[0], iam.peers[1])
}

func startProviderAPI(t *testing.T) (*httptest.Server, *iamTokens) {
	t.Helper()
	server := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if info.FullMethod != "/yandex.cloud.endpoint.ApiEndpointService/List" && info.FullMethod != "/yandex.cloud.iam.v1.IamTokenService/Create" {
			values := metadata.ValueFromIncomingContext(ctx, "authorization")
			if len(values) != 1 || values[0] != "Bearer federated" {
				return nil, status.Error(codes.Unauthenticated, "expected federated IAM token")
			}
		}
		return handler(ctx, req)
	}))
	api := httptest.NewUnstartedServer(server)
	api.EnableHTTP2 = true
	addr := api.Listener.Addr().String()
	endpoint.RegisterApiEndpointServiceServer(server, discovery{address: addr})
	lockapi.RegisterPayloadServiceServer(server, lockboxPayload{})
	certapi.RegisterCertificateContentServiceServer(server, certificateContent{})
	iam := &iamTokens{}
	iamapi.RegisterIamTokenServiceServer(server, iam)
	api.StartTLS()
	t.Cleanup(api.Close)
	t.Cleanup(server.Stop)

	return api, iam
}
