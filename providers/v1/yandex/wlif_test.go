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
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	certapi "github.com/yandex-cloud/go-genproto/yandex/cloud/certificatemanager/v1"
	"github.com/yandex-cloud/go-genproto/yandex/cloud/endpoint"
	lockapi "github.com/yandex-cloud/go-genproto/yandex/cloud/lockbox/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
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

func (s discovery) List(context.Context, *endpoint.ListApiEndpointsRequest) (*endpoint.ListApiEndpointsResponse, error) {
	return &endpoint.ListApiEndpointsResponse{Endpoints: []*endpoint.ApiEndpoint{{Id: "endpoint", Address: s.address}}}, nil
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

func TestProvidersReadWithWorkloadIdentity(t *testing.T) {
	exchange := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/stand/oauth/token" || r.PostFormValue("subject_token") != "test-jwt" {
			http.Error(w, "unexpected token exchange request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"federated","token_type":"Bearer","expires_in":3600}`)
	}))
	t.Cleanup(exchange.Close)
	t.Setenv("YANDEX_TOKEN_EXCHANGE_ENDPOINT", exchange.URL+"/stand/oauth/token")
	t.Setenv("YANDEX_TOKEN_EXCHANGE_SERVER_NAME", "")
	originalTransport := http.DefaultTransport
	http.DefaultTransport = exchange.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = originalTransport })

	api := startProviderAPI(t)
	addr := api.Listener.Addr().String()
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw})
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
		WorkloadIdentity: &esv1.YandexWorkloadIdentityAuth{
			YandexCloudServiceAccountID: "cloud-sa",
			ServiceAccountRef:           esmeta.ServiceAccountSelector{Name: "reader", Audiences: []string{"eso"}},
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
				Auth: esv1.YandexAuth{WorkloadIdentity: &esv1.YandexWorkloadIdentityAuth{
					YandexCloudServiceAccountID: "cloud-sa",
					ServiceAccountRef:           esmeta.ServiceAccountSelector{Name: "reader", Audiences: []string{"eso"}},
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

func startProviderAPI(t *testing.T) *httptest.Server {
	t.Helper()
	server := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if info.FullMethod != "/yandex.cloud.endpoint.ApiEndpointService/List" {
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
	api.StartTLS()
	t.Cleanup(api.Close)
	t.Cleanup(server.Stop)

	return api
}
