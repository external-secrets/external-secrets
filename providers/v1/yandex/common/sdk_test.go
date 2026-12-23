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
	"testing"

	tassert "github.com/stretchr/testify/assert"
	"github.com/yandex-cloud/go-sdk/v2/pkg/endpoints"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func TestStaticEndpointsResolver(t *testing.T) {
	lockboxEP := &endpoints.Endpoint{Addr: "lockbox"}
	certEP := &endpoints.Endpoint{Addr: "certmanager-data"}
	iamEP := &endpoints.Endpoint{Addr: "iam"}
	resolver := &staticEndpointsResolver{map[protoreflect.FullName]*endpoints.Endpoint{
		"yandex.cloud.lockbox.v1":                                      lockboxEP,
		"yandex.cloud.certificatemanager.v1.CertificateContentService": certEP,
		"yandex.cloud.iam.v1.IamTokenService":                          iamEP,
	}}

	for method, want := range map[protoreflect.FullName]*endpoints.Endpoint{
		"yandex.cloud.lockbox.v1.PayloadService.Get":                       lockboxEP,
		"yandex.cloud.certificatemanager.v1.CertificateContentService.Get": certEP,
		"yandex.cloud.iam.v1.IamTokenService.Create":                       iamEP,
	} {
		got, err := resolver.Endpoint(context.Background(), method)
		tassert.NoError(t, err, method)
		tassert.Same(t, want, got, method)
	}

	_, err := resolver.Endpoint(context.Background(), "yandex.cloud.unknown.v1.Service.Get")
	tassert.Error(t, err)
}

func TestNewEndpointsResolverDefaultsAPIEndpoint(t *testing.T) {
	// A canceled context fails the discovery call before any dial; the error names the endpoint used.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := newEndpointsResolver(ctx, "", &tls.Config{})
	tassert.ErrorContains(t, err, `"api.cloud.yandex.net:443"`)
}
