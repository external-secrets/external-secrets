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

package iamtokencreator

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"

	ycsdk "github.com/yandex-cloud/go-sdk"
)

// TLSConfig returns the TLS configuration for Yandex Cloud API connections.
func TLSConfig(caCertificate []byte) (*tls.Config, error) {
	config := &tls.Config{MinVersion: tls.VersionTLS12}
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

func newSDKToken(ctx context.Context, apiEndpoint string, caCertificate []byte, credentials ycsdk.Credentials) (*Token, error) {
	config, err := TLSConfig(caCertificate)
	if err != nil {
		return nil, err
	}

	sdk, err := ycsdk.Build(ctx, ycsdk.Config{
		Credentials: credentials,
		Endpoint:    apiEndpoint,
		TLSConfig:   config,
	})
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = sdk.Shutdown(ctx)
	}()

	iamToken, err := sdk.CreateIAMToken(ctx)
	if err != nil {
		return nil, err
	}

	return &Token{Token: iamToken.IamToken, ExpiresAt: iamToken.ExpiresAt.AsTime()}, nil
}
