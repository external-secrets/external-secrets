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

package jsonwebkey

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/lestrrat-go/jwx/v2/jwa"
	"github.com/lestrrat-go/jwx/v2/jwk"
	"github.com/lestrrat-go/jwx/v2/jws"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
)

var privateMembers = []string{"d", "p", "q", "dp", "dq", "qi"}

func generate(t *testing.T, spec string) map[string][]byte {
	t.Helper()
	result, state, err := (&Generator{}).Generate(context.Background(), &apiextensions.JSON{Raw: []byte(spec)}, nil, "default")
	require.NoError(t, err)
	assert.Nil(t, state)
	return result
}

func toMap(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal(data, &m))
	return m
}

func thumbprint(t *testing.T, key jwk.Key) string {
	t.Helper()
	tp, err := key.Thumbprint(crypto.SHA256)
	require.NoError(t, err)
	return base64.RawURLEncoding.EncodeToString(tp)
}

func TestGenerate(t *testing.T) {
	tests := []struct {
		name    string
		spec    string
		alg     string
		kty     string
		crv     string
		rsaBits int
	}{
		{name: "empty spec defaults to ES256", spec: `{"spec":{}}`, alg: "ES256", kty: "EC", crv: "P-256"},
		{name: "ES256", spec: `{"spec":{"alg":"ES256"}}`, alg: "ES256", kty: "EC", crv: "P-256"},
		{name: "ES384", spec: `{"spec":{"alg":"ES384"}}`, alg: "ES384", kty: "EC", crv: "P-384"},
		{name: "ES512", spec: `{"spec":{"alg":"ES512"}}`, alg: "ES512", kty: "EC", crv: "P-521"},
		{name: "RS256 default key size", spec: `{"spec":{"alg":"RS256"}}`, alg: "RS256", kty: "RSA", rsaBits: 3072},
		{name: "RS384 key size 2048", spec: `{"spec":{"alg":"RS384","keySize":2048}}`, alg: "RS384", kty: "RSA", rsaBits: 2048},
		{name: "RS512 key size 4096", spec: `{"spec":{"alg":"RS512","keySize":4096}}`, alg: "RS512", kty: "RSA", rsaBits: 4096},
		{name: "PS256", spec: `{"spec":{"alg":"PS256"}}`, alg: "PS256", kty: "RSA", rsaBits: 3072},
		{name: "PS384 key size 2048", spec: `{"spec":{"alg":"PS384","keySize":2048}}`, alg: "PS384", kty: "RSA", rsaBits: 2048},
		{name: "PS512 key size 3072", spec: `{"spec":{"alg":"PS512","keySize":3072}}`, alg: "PS512", kty: "RSA", rsaBits: 3072},
		{name: "EdDSA", spec: `{"spec":{"alg":"EdDSA"}}`, alg: "EdDSA", kty: "OKP", crv: "Ed25519"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := generate(t, tt.spec)
			require.Len(t, result, 3)

			private, public := toMap(t, result["jwk"]), toMap(t, result["publicJwk"])
			for _, m := range []map[string]any{private, public} {
				assert.Equal(t, tt.kty, m["kty"])
				assert.Equal(t, tt.alg, m["alg"])
				assert.Equal(t, "sig", m["use"])
				assert.Equal(t, string(result["kid"]), m["kid"])
				if tt.crv != "" {
					assert.Equal(t, tt.crv, m["crv"])
				}
			}
			assert.Contains(t, private, "d")
			for _, member := range privateMembers {
				assert.NotContains(t, public, member)
			}

			privateKey, err := jwk.ParseKey(result["jwk"])
			require.NoError(t, err)
			publicKey, err := jwk.ParseKey(result["publicJwk"])
			require.NoError(t, err)
			assert.True(t, privateKey.(jwk.AsymmetricKey).IsPrivate())
			assert.False(t, publicKey.(jwk.AsymmetricKey).IsPrivate())
			assert.Equal(t, thumbprint(t, publicKey), string(result["kid"]))

			payload := []byte("payload")
			signed, err := jws.Sign(payload, jws.WithKey(jwa.SignatureAlgorithm(tt.alg), privateKey))
			require.NoError(t, err)
			verified, err := jws.Verify(signed, jws.WithKey(jwa.SignatureAlgorithm(tt.alg), publicKey))
			require.NoError(t, err)
			assert.Equal(t, payload, verified)

			// Same conversion as the jwkPrivateKeyPem and jwkPublicKeyPem template functions.
			var rawPrivate, rawPublic any
			require.NoError(t, privateKey.Raw(&rawPrivate))
			require.NoError(t, publicKey.Raw(&rawPublic))
			_, err = x509.MarshalPKCS8PrivateKey(rawPrivate)
			assert.NoError(t, err)
			_, err = x509.MarshalPKIXPublicKey(rawPublic)
			assert.NoError(t, err)

			if tt.rsaBits != 0 {
				rsaKey, ok := rawPrivate.(*rsa.PrivateKey)
				require.True(t, ok)
				assert.Equal(t, tt.rsaBits, rsaKey.N.BitLen())
			}
		})
	}
}

func TestGenerateCustomKid(t *testing.T) {
	result := generate(t, `{"spec":{"kid":"my-key","use":"sig"}}`)

	assert.Equal(t, "my-key", string(result["kid"]))
	assert.Equal(t, "my-key", toMap(t, result["jwk"])["kid"])
	assert.Equal(t, "my-key", toMap(t, result["publicJwk"])["kid"])
}

func TestGenerateNewKeyEachRun(t *testing.T) {
	first := generate(t, `{"spec":{}}`)
	second := generate(t, `{"spec":{}}`)

	assert.NotEqual(t, first["jwk"], second["jwk"])
	assert.NotEqual(t, first["kid"], second["kid"])
}

func TestGenerateInvalidSpec(t *testing.T) {
	tests := []struct {
		name        string
		jsonSpec    *apiextensions.JSON
		expectedErr string
	}{
		{name: "nil spec", jsonSpec: nil, expectedErr: errNoSpec},
		{name: "malformed JSON", jsonSpec: &apiextensions.JSON{Raw: []byte(`{"spec":`)}, expectedErr: "unable to parse spec"},
		{name: "unknown alg", jsonSpec: &apiextensions.JSON{Raw: []byte(`{"spec":{"alg":"HS256"}}`)}, expectedErr: `unsupported alg "HS256"`},
		{name: "keySize with ES256", jsonSpec: &apiextensions.JSON{Raw: []byte(`{"spec":{"alg":"ES256","keySize":2048}}`)}, expectedErr: "keySize is only allowed"},
		{name: "keySize with default alg", jsonSpec: &apiextensions.JSON{Raw: []byte(`{"spec":{"keySize":2048}}`)}, expectedErr: "keySize is only allowed"},
		{name: "keySize with EdDSA", jsonSpec: &apiextensions.JSON{Raw: []byte(`{"spec":{"alg":"EdDSA","keySize":2048}}`)}, expectedErr: "keySize is only allowed"},
		{name: "keySize 1024", jsonSpec: &apiextensions.JSON{Raw: []byte(`{"spec":{"alg":"RS256","keySize":1024}}`)}, expectedErr: "unsupported keySize 1024"},
		{name: "use enc", jsonSpec: &apiextensions.JSON{Raw: []byte(`{"spec":{"use":"enc"}}`)}, expectedErr: `unsupported use "enc"`},
		{name: "kid too long", jsonSpec: &apiextensions.JSON{Raw: []byte(`{"spec":{"kid":"` + strings.Repeat("a", 101) + `"}}`)}, expectedErr: "kid is longer than 100 characters"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, state, err := (&Generator{}).Generate(context.Background(), tt.jsonSpec, nil, "default")

			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.expectedErr)
			assert.Nil(t, result)
			assert.Nil(t, state)
		})
	}
}

func TestCleanup(t *testing.T) {
	assert.NoError(t, (&Generator{}).Cleanup(context.Background(), nil, nil, nil, "default"))
}

func TestKind(t *testing.T) {
	assert.Equal(t, "JSONWebKey", Kind())
}
