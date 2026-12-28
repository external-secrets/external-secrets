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
	"crypto/x509"
	"errors"
	"fmt"
	"time"

	endpointpb "github.com/yandex-cloud/go-genproto/yandex/cloud/endpoint"
	ycsdk "github.com/yandex-cloud/go-sdk/v2"
	"github.com/yandex-cloud/go-sdk/v2/credentials"
	"github.com/yandex-cloud/go-sdk/v2/pkg/endpoints"
	"github.com/yandex-cloud/go-sdk/v2/pkg/options"
	"github.com/yandex-cloud/go-sdk/v2/pkg/transport"
	dynamicendpoints "github.com/yandex-cloud/go-sdk/v2/services/endpoints"
	"google.golang.org/grpc"
	grpccreds "google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// NewSDK connects to the given API endpoint. The SDK resolves service endpoints and pools connections,
// but does not authenticate: stores with different identities share it, so each call brings its own IAM token.
func NewSDK(ctx context.Context, apiEndpoint string, tlsConf *tls.Config) (transport.Connector, error) {
	resolver, err := newEndpointsResolver(ctx, apiEndpoint, tlsConf)
	if err != nil {
		return nil, err
	}
	return ycsdk.Build(ctx,
		options.WithCredentials(credentials.NoAuthentication()),
		options.WithTLSConfig(tlsConf),
		options.WithEndpointsResolver(resolver),
		options.WithKeepalive(keepalive.ClientParameters{
			Time:                time.Second * 30,
			Timeout:             time.Second * 10,
			PermitWithoutStream: false,
		}),
		options.WithCustomDialOptions(grpc.WithUserAgent("external-secrets")),
	)
}

func tlsConfig(caCertificate []byte) (*tls.Config, error) {
	config := &tls.Config{}
	if caCertificate != nil {
		caCertPool := x509.NewCertPool()
		ok := caCertPool.AppendCertsFromPEM(caCertificate)
		if !ok {
			return nil, errors.New("unable to read trusted CA certificates")
		}
		config.RootCAs = caCertPool
	}
	return config, nil
}

// staticEndpointsResolver maps gRPC service name prefixes to fixed endpoints, all dialed
// with the same transport credentials. The SDK's default resolver dials every endpoint
// with system-root TLS, which would bypass a custom CA bundle configured on the store.
type staticEndpointsResolver struct {
	prefixToEndpoint map[protoreflect.FullName]*endpoints.Endpoint
}

func newEndpointsResolver(ctx context.Context, apiEndpoint string, tlsConf *tls.Config) (endpoints.EndpointsResolver, error) {
	// The SDK applies its default discovery endpoint only to its own resolver.
	if apiEndpoint == "" {
		apiEndpoint = options.DefaultOptions().DiscoveryEndpoint
	}
	tlsOpt := grpc.WithTransportCredentials(grpccreds.NewTLS(tlsConf))

	conn, err := grpc.NewClient(passthrough(apiEndpoint), tlsOpt)
	if err != nil {
		return nil, fmt.Errorf("unable to connect to %q: %w", apiEndpoint, err)
	}
	defer func() { _ = conn.Close() }()

	resp, err := endpointpb.NewApiEndpointServiceClient(conn).List(ctx, &endpointpb.ListApiEndpointsRequest{})
	if err != nil {
		return nil, fmt.Errorf("unable to list API endpoints of %q: %w", apiEndpoint, err)
	}

	idToAddr := make(map[string]string, len(resp.Endpoints))
	for _, ep := range resp.Endpoints {
		idToAddr[ep.Id] = ep.Address
	}

	prefixToEndpoint := make(map[protoreflect.FullName]*endpoints.Endpoint, len(dynamicendpoints.DynamicEndpoints)+1)
	for prefix, id := range dynamicendpoints.DynamicEndpoints {
		if addr, ok := idToAddr[id]; ok {
			prefixToEndpoint[prefix] = &endpoints.Endpoint{Addr: passthrough(addr), DialOptions: []grpc.DialOption{tlsOpt}}
		}
	}
	prefixToEndpoint["yandex.cloud.endpoint"] = &endpoints.Endpoint{Addr: passthrough(apiEndpoint), DialOptions: []grpc.DialOption{tlsOpt}}

	return &staticEndpointsResolver{prefixToEndpoint}, nil
}

// passthrough makes grpc-go hand the address to net.Dial, whose happy eyeballs pick a working
// address family of the dual-stack Yandex Cloud API. With the default dns resolver, an IPv4-only
// cluster reports the IPv6 "network is unreachable" instead of the real error, such as a TLS failure.
func passthrough(addr string) string {
	return "passthrough:///" + addr
}

func (r *staticEndpointsResolver) Endpoint(_ context.Context, method protoreflect.FullName, _ ...grpc.CallOption) (*endpoints.Endpoint, error) {
	for name := method; name != ""; name = name.Parent() {
		if ep, ok := r.prefixToEndpoint[name]; ok {
			return ep, nil
		}
	}
	return nil, fmt.Errorf("no API endpoint for service %q", method)
}

// PerRPCCredentials implements the grpc.PerRPCCredentials interface for IAM token authentication.
type PerRPCCredentials struct {
	IamToken string
}

// GetRequestMetadata returns the request metadata to be used in gRPC requests.
func (t PerRPCCredentials) GetRequestMetadata(_ context.Context, _ ...string) (map[string]string, error) {
	return map[string]string{"Authorization": "Bearer " + t.IamToken}, nil
}

// RequireTransportSecurity indicates whether the credentials require transport security.
func (PerRPCCredentials) RequireTransportSecurity() bool {
	return true
}
