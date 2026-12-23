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
	"github.com/yandex-cloud/go-sdk/v2/pkg/authentication"
	"github.com/yandex-cloud/go-sdk/v2/pkg/endpoints"
	"github.com/yandex-cloud/go-sdk/v2/pkg/iamkey"
	"github.com/yandex-cloud/go-sdk/v2/pkg/options"
	dynamicendpoints "github.com/yandex-cloud/go-sdk/v2/services/endpoints"
	iamsdk "github.com/yandex-cloud/go-sdk/v2/services/iam/v1"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	grpccreds "google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/external-secrets/external-secrets/providers/v1/yandex/common/iamtokencreator"
)

const (
	endpointDiscoveryTimeout = 3 * time.Second
	iamTokenTimeout          = 5 * time.Second
)

// Credentials selects how the SDK authenticates. With neither field set, the instance service account is used.
type Credentials struct {
	AuthorizedKey    *iamkey.Key
	WorkloadIdentity *iamtokencreator.WorkloadIdentity
}

// NewSDK creates a Yandex.Cloud SDK instance bound to the given API endpoint and credentials.
// The caller owns the SDK and must eventually call Shutdown on it.
func NewSDK(ctx context.Context, apiEndpoint string, creds Credentials, caCertificate []byte) (*ycsdk.SDK, error) {
	tlsConf, err := tlsConfig(caCertificate)
	if err != nil {
		return nil, err
	}

	var sdkCreds credentials.Credentials
	switch {
	case creds.WorkloadIdentity != nil:
		sdkCreds = creds.WorkloadIdentity
	case creds.AuthorizedKey != nil:
		sdkCreds, err = credentials.ServiceAccountKey(creds.AuthorizedKey)
		if err != nil {
			return nil, err
		}
	default:
		sdkCreds = credentials.InstanceServiceAccount()
	}

	resolver, err := newEndpointsResolver(ctx, apiEndpoint, tlsConf)
	if err != nil {
		return nil, err
	}

	// The SDK's default authenticator dials a new IAM connection for every token and never closes it.
	// Request tokens over the SDK's own pool instead, which Shutdown closes.
	iamConn := &sdkConnector{}
	auth := timeoutAuthenticator{authentication.NewAuthenticator(zap.NewNop(), sdkCreds, iamsdk.NewIamTokenClient(iamConn))}
	sdk, err := ycsdk.Build(ctx,
		options.WithCredentials(sdkCreds),
		options.WithAuthenticator(auth),
		options.WithTLSConfig(tlsConf),
		options.WithEndpointsResolver(resolver),
		options.WithKeepalive(keepalive.ClientParameters{
			Time:                time.Second * 30,
			Timeout:             time.Second * 10,
			PermitWithoutStream: false,
		}),
		options.WithCustomDialOptions(grpc.WithUserAgent("external-secrets")),
	)
	if err != nil {
		return nil, err
	}
	iamConn.sdk = sdk
	// Validate the credentials up front so a bad key fails store validation.
	if _, err := sdk.CreateIAMToken(ctx); err != nil {
		_ = sdk.Shutdown(ctx)
		return nil, fmt.Errorf("failed to create IAM token: %w", err)
	}
	return sdk, nil
}

// sdkConnector hands the authenticator the pool of the SDK it is built into.
type sdkConnector struct {
	sdk *ycsdk.SDK
}

func (c *sdkConnector) GetConnection(ctx context.Context, method protoreflect.FullName, opts ...grpc.CallOption) (grpc.ClientConnInterface, error) {
	return c.sdk.GetConnection(ctx, method, opts...)
}

// timeoutAuthenticator bounds each IAM token request. The SDK refreshes a token
// with the context of the call that needs it, which has no deadline of its own.
type timeoutAuthenticator struct {
	authentication.Authenticator
}

func (a timeoutAuthenticator) CreateIAMToken(ctx context.Context) (authentication.IamToken, error) {
	ctx, cancel := context.WithTimeout(ctx, iamTokenTimeout)
	defer cancel()
	return a.Authenticator.CreateIAMToken(ctx)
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

	ctx, cancel := context.WithTimeout(ctx, endpointDiscoveryTimeout)
	defer cancel()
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
